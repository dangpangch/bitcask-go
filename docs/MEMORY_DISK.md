# 内存与磁盘设计

本文只讲「数据放在哪、占多少、何时移动」，与 [DESIGN.md](DESIGN.md)（不变量、恢复、merge 状态机）互补。所有数字均为当前 HEAD 在本机实测，脚注标明环境。

## 0. 一图总览

```
写 (Put/Delete/Batch)
  caller key/value
      │  encodeRecord: 17B header + key + value，CRC-32 覆盖全记录
      ▼
  active.data ── 一次 pwrite 追加（默认不 fsync）
      │
      └──► keydir[string(key)] = indexEntry{fileID, valueSize, valuePos, timestamp}
                （内存，写入成功后才更新）

读 (Get)
  caller key
      │  map 查 keydir → {fileID, valuePos, valueSize}
      ▼
  fdCache 取该 fileID 句柄 ── 一次 pread(valuePos, valueSize) ──► 返回副本
      （只读 value，不读 header、不校验 CRC）

维护 (Merge)
  不可变 *.data ── 按 keydir 校验 live ──► merge/<id>.data + <id>.hint ──► rename 覆盖
```

磁盘是唯一事实来源，内存 keydir 是它的投影：**任何时刻都可以丢掉 keydir 并从磁盘完整重建**（这就是崩溃恢复做的事）。

## 1. 内存设计

### 1.1 常驻内存结构

| 结构 | 位置 | 规模 | 说明 |
|---|---|---|---|
| `keydir` | `keydir/` | 每 key 一条 | `Index` 接口，三种实现；默认 `ShardedIndex`（16 分片），唯一随数据量增长的结构 |
| `IndexEntry` | `index.go` | 24 B/条 | 见 1.2 |
| key 字节 | Go 堆 | `sizeClass(keyLen)`/条 | `Set` 内部复制，与调用方缓冲解耦 |
| 分片 map 桶 | Go 运行时 | ≈ 52 B/key | 每个分片一个 `map[string]IndexEntry`，见 1.3 |
| `fdCache` | `fd_cache.go` | ≤ `FdCacheSize` 条 | 只读文件句柄 + 引用计数 + LRU |
| `active` | `db.go` | 1 个 `*os.File` | 活动文件写句柄，常驻 |
| `lockFile` | `db.go` | 1 个 `*os.File` | `LOCK` 的 flock 句柄 |
| 迭代器快照 | `iterator.go` | 每 key ≈ 40 B + key | 仅在迭代器存活期间 |

### 1.2 IndexEntry：24 字节

```go
type IndexEntry struct {
    FileID    uint32 // 4
    ValueSize uint32 // 4
    ValuePos  int64  // 8  value 在文件内的偏移
    Timestamp uint32 // 4
}
```

字段合计 20 B，因 `int64` 要求 8 字节对齐，结构体被填充到 **24 B**（`unsafe.Sizeof` 实测）。

`valuePos` 直接指向 value 起点（`offset + 17 + keyLen`），所以 `Get` 无需再读记录头：**一次 pread 只取 value 本身**。

### 1.3 Go map 的隐藏成本

每个分片是一个 `map[string]IndexEntry`，桶（bucket）容纳 8 个槽位：

```
tophash 8 B + 8×(string 16 B + IndexEntry 24 B) + overflow 指针 8 B = 336 B / 8 槽
```

Go 在负载因子 6.5 时扩容，因此每槽摊销 **≈ 52 B**（336 / 6.5，桶填充率越高越接近 42 B）。字符串 key 还需：string header **16 B** + 堆上的 key 字节（按 size class 向上取整，12 B → 16 B）。

**分片不改变每 key 占用**：16 个分片只是把同一个哈希表切成 16 份，每 key 仍是「entry + 桶摊销 + string header + key 字节」；多出的只有 16 个 map header（约 1 KB）。分片带来的是**锁争用降低**（点操作只锁一个分片）和**扩容停顿变短**（每次只重哈希 1/16 的数据），实测每 key 内存 116.6 B（分片前）→ 116.6 B（分片后）。

### 1.4 实测：每 key 内存

| key 长度 | 实测 | 构成（近似） |
|---|---|---|
| 12 B | **116.6 B/key** | 24（entry）+ 52（桶）+ 16（header）+ 16（key 取整）+ ~9（其他） |
| 32 B | **132.7 B/key** | 24 + 52 + 16 + 32 + ~9 |
| 预分配 1M 条 | **116.7 B/key** | 同上，预分配不改变稳态占用 |

经验公式（误差 < 5%）：

```
每 key 内存 ≈ 101 B + sizeClass(keyLen)
sizeClass: 8→8, 9..16→16, 17..24→24, 25..32→32, 33..48→48, 49..64→64 ...
```

容量换算：

| key 数 | key 16 B | key 32 B | key 64 B |
|---|---|---|---|
| 1 M | 117 MiB | 133 MiB | 165 MiB |
| 10 M | 1.14 GiB | 1.30 GiB | 1.61 GiB |
| 100 M | 11.4 GiB | 13.0 GiB | 16.1 GiB |

**key 数量上限由 RAM 决定**，这是 Bitcask 的固有约束（论文明确接受）；value 大小不影响内存。

### 1.5 fd 缓存

每个缓存项约 150 B（`cachedFile` + `list.Element` + `os.File`）+ 1 个内核 fd（数百字节）。默认 128 项 ⇒ **< 100 KB**，可忽略；它换来的是 `Get` 不重复 `open/close`。

- 引用的句柄不会被淘汰；`discard` 时若仍有引用，则推迟到最后一个 `release` 再关闭。
- merge 安装阶段在写锁内 `discard` 被替换的 fileID，避免旧偏移被继续读取。

### 1.6 写路径临时内存

| 阶段 | 分配 |
|---|---|
| `encodeRecord` | 1 次，`17 + keyLen + valueLen` 字节；`Put` 返回即回收 |
| `pendingIndex` 切片 | `Put` 为 1 条；`Batch` 为 n 条（每条 24 B + key 指针） |
| `Batch.Commit` | 1 个整批 buffer，大小 = 批内记录总长；批越大瞬时占用越大 |
| `string(key)` 转换 | 1 次 keyLen 副本，写入 keydir 后长期持有 |

因此 `Put(1 KiB value)` 的瞬时堆开销约为 1 KiB + 少量固定开销；`BenchmarkPut` 实测 4 allocs / 384 B。

### 1.7 读路径临时内存

- `Get`：一次 `valueSize` 分配（返回值副本）。实测 2 allocs / 152 B（128 B value + 固定开销）。
- `Value()`（迭代器）同 `Get`。
- `NewIterator`：快照 `[]string` + `[]indexEntry`，
  每 key ≈ 16（string header）+ sizeClass(keyLen) + 24（entry）≈ **56 B @12 B key**，外加排序临时内存。10 万 key 约 5.6 MB。

### 1.8 生命周期特性（重要）

1. **删除不缩容**：Go 的 `map` 删除元素后不释放桶。删除大量 key 后内存高水位保持，直到重启重建。这是选择内置 map 的直接代价。
2. **覆盖写不增长**：`keydir[key]` 原地替换，内存不变。
3. **重启后内存 = 现有 key 数**：磁盘上的垃圾记录（被覆盖/删除）不占内存。
4. **预分配能提速 1.7 倍**：1M 条插入，预分配 271 ns/insert，不预分配 462 ns/insert。当前 `recover()` 仍不传容量提示，16 个分片各自增量扩容；这是可优化点（见 §6）。
5. **分片扩容互不影响**：某个分片触发重哈希时只停顿该分片的写入（约 1/16 的数据量），不会像单一大 map 那样出现一次长停顿。

## 2. 磁盘设计

### 2.1 目录树

```
<dir>/
  LOCK                     # flock 锁文件，0 字节，常驻
  000000000.data           # 数据文件，fileID 升序，9 位零填充
  000000001.data
  000000001.hint           # 可选，仅 merge 产出
  merge/                   # 仅 merge 期间存在
    000000001.data         # staging 副本（与主目录同 fileID）
    000000001.hint
    MERGE_FINISHED         # 提交标记（空文件）
```

fileID 单调递增且不复用；活动文件永远是 fileID 最大的那个。

### 2.2 数据文件记录

| 偏移 | 字段 | 类型 | 字节 |
|---|---|---|---|
| 0 | crc | uint32 | 4 |
| 4 | type | uint8 | 1（0 normal / 1 delete） |
| 5 | timestamp | uint32 | 4 |
| 9 | keySize | uint32 | 4 |
| 13 | valueSize | uint32 | 4 |
| 17 | key | bytes | keySize |
| 17+ks | value | bytes | valueSize |

- 固定头 **17 B**，CRC-32 IEEE 覆盖 `type..value`（不含 crc 自身）。
- **记录之间无任何对齐填充**，首尾相接；第 n 条记录的偏移 = 前 n-1 条长度之和。
- 一条记录 = **一次 `pwrite`**，这是原子性单位；失败或短写立即 `Truncate` 回滚。
- `valuePos = 记录偏移 + 17 + keySize`，写入时即算好存入 keydir。

磁盘字节账（精确）：

```
recordBytes = 17 + keyLen + valueLen
```

| key | value | 每记录 | 头部+key 占比 |
|---|---|---|---|
| 12 | 128 | 157 B | 18% |
| 12 | 1024 | 1053 B | 3% |
| 16 | 8 | 41 B | 80% |
| 32 | 0 | 49 B | 100% |
| 64 | 128 | 209 B | 39% |

小 value + 长 key 时头部开销显著；这是论文格式的固有比例，不是实现浪费。

### 2.3 为什么不做页对齐

追加写 + 页缓存天然批处理：约 26 条 157 B 记录共享一个 4 KiB 页，`pwrite` 只脏化涉及页，`fsync` 一次刷掉整页。若按页对齐记录，会引入最多 4 KiB 的填充浪费，换来零收益（本实现不用 mmap，也不需要原地更新）。

### 2.4 hint 文件

| 偏移 | 字段 | 类型 | 字节 |
|---|---|---|---|
| 0 | crc | uint32 | 4（覆盖其后全部字节） |
| 4 | timestamp | uint32 | 4 |
| 8 | keySize | uint32 | 4 |
| 12 | valueSize | uint32 | 4 |
| 16 | valuePos | int64 | 8 |
| 24 | key | bytes | keySize |

```
hintBytes = 24 + keyLen          # 实测 12 B key → 36 B/key
```

hint 只由 merge 生成，且只描述 data 文件里的 live 记录；它不存 value，因此体积只是 live 数据的一小部分（12 B key + 256 B value 时约 13%；value 越小占比越高，128 B value 时约 23%）。

启动时逐条校验 CRC、`keySize > 0`、`valuePos >= 17 + keySize`、`valuePos + valueSize <= 数据文件大小`；**任一失败整文件回退为数据扫描**（不会因 hint 损坏而丢数据或启动失败）。

### 2.5 文件数与轮转

```
数据文件数 ≈ ceil(累计写入字节 / DataFileSize)      （活动文件可能超出阈值）
```

轮转条件：`writeOffset > 0 && writeOffset + 记录长度 > DataFileSize`。单条记录大于阈值时，先轮转再整条写入，因此**活动文件可以超过 `DataFileSize`**，但不会把记录拆到两个文件。

实测（`DataFileSize = 256 KiB`，12 B key + 128 B value）：10 万条 = 15.7 MB = 60 个文件，平均 262 KB/文件。

文件数的影响：
- 启动时要 `open/stat` 每个文件，文件过多时系统调用开销盖过扫描收益（§3.3 实测）。
- merge 以文件为单位，文件过小 → 每个文件都可能被反复重写。

### 2.6 空间放大（实测）

三个来源，都会在 merge 前累积：

| 场景 | 磁盘占用 | 放大率 |
|---|---|---|
| 3 轮覆盖写，10 万 key | 47.1 MB / live 15.7 MB | **3.00x**（每轮一份） |
| 再删除 50% key | 48.6 MB / 剩余 live 7.85 MB | **6.18x** |
| merge 之后 | 57.0 MB / live 57.0 MB | **1.00x** + hint 36 B/key |

- **覆盖写**：旧记录立即变垃圾，但磁盘空间只有 merge 才回收。
- **删除**：墓碑记录本身占空间（17 + keyLen），且旧 value 仍是垃圾。
- **无自动 merge**：`Merge()` 需显式调用；不调用则磁盘按写入历史线性增长。

### 2.7 merge 的磁盘行为

1. **只处理不可变文件**（fileID < 活动文件 ID）。活动文件不重写。
2. staging 副本写入 `merge/<id>.data`，与主目录原文件**同时存在**。
3. 因此峰值磁盘 ≈ `合并前数据 + 不可变文件中 live 部分`；实测 **1.35x**（171 MB → 231.6 MB 峰值）。
4. 输出为 live 记录原样拷贝（无重新编码、CRC 不变），所以 merge 后数据字节 = live 字节（1.00x）。
5. 每个输入文件都产出 data + hint（可能为空），安装时按 fileID 升序 rename 覆盖。
6. 活动文件里的垃圾不会因本次 merge 消失，要等下次轮转 + merge；这是"活动文件不参与"的直接后果。

磁盘余量建议：**至少预留「当前数据量的 1.4 倍」空闲空间**才能安全执行 merge。

### 2.8 写放大与持久化点

| 动作 | 落盘行为 |
|---|---|
| `Put`/`Delete`（`SyncWrites=false`） | 1 次 `pwrite`，仅进页缓存；崩溃由 OS 保证已返回数据不丢 |
| `Put`/`Delete`（`SyncWrites=true`） | 1 次 `pwrite` + 1 次 `fsync` |
| 记录轮转 | 旧文件 `fsync` + 新建文件 + 目录 `fsync` |
| `Merge` | staging 每文件 `Sync` + 目录 `fsync` + marker `fsync` + rename 后目录 `fsync` |
| `Close` | 活动文件 `fsync` |

写放大：**每条记录只写一次**，没有 WAL、没有双写、没有原地更新；代价是垃圾记录需要 merge 回收。页缓存层面的放大取决于记录是否跨页（平均每条 157 B 会触及 1 个页，与邻近记录共享）。

### 2.9 崩溃后的磁盘状态

| 崩溃点 | 磁盘残留 | 下次 Open |
|---|---|---|
| 记录写到一半 | 活动文件尾有半条记录 | 截断到最后完整记录，前缀保留 |
| 轮转中途（新文件已建、目录未 fsync） | 可能多一个空的更大 ID 文件 | 视为活动文件，正常加载 |
| merge staging 中 | `merge/` 无 marker | 删除 `merge/`，旧数据无影响 |
| merge marker 后、安装前 | 完整 staging + marker | 完成 rename 后加载 |
| 安装中途 | 部分文件已替换 + marker | 幂等完成剩余 rename |
| 安装完成、清理前 | `merge/` 残留无 marker | 删除残留目录 |

### 2.10 与论文的差异

| 项 | 论文 | 本实现 | 原因 |
|---|---|---|---|
| 数据文件上限 | 2 GB | 256 MiB 可配 | 论文受 32 位偏移限制；此处 `int64` 偏移，上限仅为可运维性选择 |
| 删除表示 | 特殊 value 值 | 记录头 1 字节 `type` | 空 value 是合法数据，哨兵值会冲突 |
| hint 校验 | 未规定 | CRC + 越界校验，失败回退扫描 | 早发现损坏，且绝不因 hint 丢数据 |
| merge 崩溃语义 | 未规定 | staging 目录 + 提交标记，可幂等完成 | 安装期断电不产生半合并状态 |
| 偏移类型 | 32 位 | `int64` | 支持 >2 GB 文件与更大 value |
| 启动重建 | 全量扫描或 hint | 同上，另加 hint 完整性回退 | 兼容性与安全性 |

## 3. 内存与磁盘的耦合

### 3.1 一个 key 的时间线

```
Put(k,v)        磁盘: 追加 157 B      内存: keydir[k] → (file 0, pos 100)
Put(k,v')       磁盘: 再追加 157 B    内存: keydir[k] → (file 0, pos 257)   ← 旧记录变垃圾
轮转            磁盘: 新建 file 1     内存: 不变
Delete(k)       磁盘: 追加墓碑 29 B   内存: 删除 keydir[k]
Merge           磁盘: 重写 live 部分  内存: 更新被替换文件的偏移
Close           磁盘: fsync           内存: 释放 keydir
重开            磁盘: 扫描/hint       内存: 重建 keydir（等价于崩溃前）
```

### 3.2 一致性边界

1. **磁盘先写、内存后改**：`pwrite`（以及 `SyncWrites` 时的 `fsync`）成功后才更新 keydir；失败时 keydir 不变，活动文件回滚。
2. **内存可随时丢弃**：keydir 不含磁盘上没有的信息，重建结果确定（后写覆盖）。
3. **读不加锁磁盘**：`Get` 持读锁查 keydir 拿偏移，release 前完成 `pread`；merge 安装持写锁，因此旧偏移不会在读取中途失效。

### 3.3 启动成本模型与实测归因

```
T_open ≈ Σ文件 (open + stat)
       + max(hintBytes, 需扫描的 dataBytes) / 带宽
       + keys × insertCost
```

实测（tmpfs，故带宽项偏低、CPU 项占主导）：

| 数据集 | 带 hint | 全量扫描 | 加速比 | ns/key |
|---|---|---|---|---|
| 20 万 key，54 MB，41 文件 | 77.9 ms | 94.7 ms | 1.2x | 390 |
| 50 万 key，137 MB，34 文件 | 218 ms | 274 ms | 1.3x | 436 |
| 50 万 key，137 MB，3 文件 | 234 ms | 309 ms | 1.3x | 468 |
| 100 万 key，271 MB，9 文件 | 511 ms | 649 ms | 1.3x | 511 |

**为什么不是论文暗示的「数量级」加速**：hint 省掉的是 data 扫描，但省不掉 keydir 构建。实测 1M 条 map 插入本身就要 271 ns/insert（预分配）～462 ns（增量扩容），即 271–466 ms——这已经是启动时间的主要部分。hint 的价值随 value 变大、文件变少而增加（扫描字节数下降，而插入次数不变）。

文件数的影响比预期小：同是 50 万 key，34 文件 vs 3 文件只差 16 ms（约 0.5 ms/文件，来自 `stat`/`open`/`close` 与每文件 bufio 缓冲）。**真正的瓶颈是每 key 的固定 CPU 成本，不是每文件成本**——这也解释了为什么把 `DataFileSize` 调大并不能显著加快启动。

## 4. 实测汇总（本机）

环境：12th Gen Intel i7-1260P，Linux amd64，Go 1.27.4，数据目录在 `/tmp`（**tmpfs 内存盘**，fsync 开销被严重低估）。

| 指标 | 数值 |
|---|---|
| `IndexEntry` 大小 | 24 B |
| keydir 内存 | 116.6 B/key（key 12 B，分片前后一致）；132.7 B/key（key 32 B） |
| 1M key 的 keydir | 111 MiB（分片哈希） |
| 每 key 内存（50 万 key，12 B key） | 哈希 116.5 B；ART 125.3 B；B-tree 123.7 B（开源库封装） |
| 索引点查（10 万 key，5 次中位数） | 哈希 113 ns（0 alloc）；ART 434 ns；B-tree 677 ns |
| 索引写入（同上） | 哈希 168 ns（1 alloc）；ART 205 ns（2 allocs）；B-tree 701 ns |
| 有序全量遍历（10 万 key，中位数） | ART 6.1 ms；B-tree 2.5 ms；哈希 1.2 ms 但需额外排序 |
| map 插入成本 | 62 ns@200k 预分配；271 ns@1M 预分配；462 ns@1M 增量 |
| 每记录磁盘 | 17 + keyLen + valueLen（157 B @ 12+128） |
| 每 hint 记录 | 24 + keyLen（36 B @ 12 B key） |
| 覆盖 3 轮放大 | 3.00x |
| 删除 50% 后放大 | 6.18x |
| merge 峰值 | 1.35x 合并前数据 |
| merge 后 | 1.00x live + hint |
| 启动（100 万 key，271 MB） | 511–562 ms（hint）/ 603–678 ms（扫描），分片前后一致 |
| 混合读写 80/20，8 线程 | **1.11 M → 1.51 M ops/s（+36%）** |
| 纯读扩展（1/4/8 线程） | 1.85 / 2.10 / 1.82 M ops/s（受 fd 缓存全局锁限制） |
| 纯写（1/8 线程） | 1.41 / 1.22 M ops/s（追加日志本就单写者） |
| 启动（50 万 key，137 MB） | 218 ms / 274 ms（34 文件）；234 ms / 309 ms（3 文件） |
| 每文件启动开销 | 约 0.5 ms |

## 5. 容量规划

```
RAM  ≈ keys × (101 + sizeClass(keyLen)) + 100 KB（fd 缓存）
DISK ≈ liveBytes × churnFactor        churnFactor ≥ 1，直到 merge
         覆盖写 n 轮 → ≈ n
         删除比例 d → ≈ 1/(1-d)（墓碑另计）
MERGE 峰值 ≈ DISK × 1.35
```

示例（key 16 B、value 256 B、10 M live key、每 key 平均重写 2 次）：

| 项 | 计算 | 结果 |
|---|---|---|
| 内存 | 10M × (101+16) | ≈ 1.1 GiB |
| live 数据 | 10M × (17+16+256) | ≈ 2.7 GiB |
| 磁盘（2 轮） | 2.7 × 2 | ≈ 5.4 GiB |
| merge 峰值 | 5.4 × 1.35 | ≈ 7.3 GiB |
| hint 体积 | 10M × (24+16) | ≈ 380 MiB |

选型建议：
- `DataFileSize` 越大 → 文件越少、启动越快、merge 粒度越粗（单次 merge 时间与峰值越长）。默认 256 MiB 适合大多数场景；写入量小的库可降到 8–32 MiB 以便更早回收。
- `FdCacheSize` 只需覆盖「随机读触及的文件数」，默认 128 对 100 个文件以内完全够用。
- key 数量逼近 RAM 上限时，优先换更省内存的索引（§6），而不是加机器。

## 6. 已知开销与优化路径

| 开销 | 实测依据 | 优化方向 | 状态 |
|---|---|---|---|
| 单一大 map 的锁争用 | 写者持独占锁时读者全部阻塞；混合 8 线程仅 1.11 M ops/s | 分片 keydir + 结构性锁拆分（`db.mu` 共享 + `writeMu` 串行追加） | **已完成，+36%** |
| fd 缓存全局锁 | 读扩展在 4 线程见顶（2.10 M），profile 中 `fdCache.acquire` 占 26%，`lockSlow`+`procyield` 显著 | 分片 fd 缓存（每分片独立 LRU） | 待办，当前多核读的真实瓶颈 |
| map 桶 + string header 约 68 B/key | 116.6 B/key 中约 68 B 非业务数据 | key arena（单个 `[]byte` + 偏移）；`NewART()` 实测 125.3 B/key，并不更省 | arena 待办；ART 的价值是有序遍历 |
| `IndexEntry` 24 B（填充 4 B） | `unsafe.Sizeof` | 位域打包成 16 B（fileID 24 bit + valuePos 40 bit） | 同上，属实现内部优化 |
| 增量扩容 | 462 vs 271 ns/insert @1M | 按 hint 条数预分配；分片后每次只扩容 1/16 | 待办 |
| 启动仍逐 key 插入 | 542–562 ms/1M（分片前后一致），keydir 占大头 | 并行构建（分片后合并）或按 hint 预分配 | 待办；ART/B-tree 不改变插入次数 |
| 迭代器快照 56 B/key | §1.7 | 复用 `Index.Range` 的键序（有序索引可免排序） | 依赖有序索引 |
| `Batch` 单 buffer | 批越大瞬时占用越高 | 分段写入 + 批头 CRC | 待办 |
| 每 key 至少 1 次分配（key 副本） | 116.6 B/key 含 key 堆块 | arena 内联 key | 属实现内部优化 |

以上均为**记录在案的权衡**，不是缺陷：当前实现优先保证正确性、可读性与零依赖，且已达到论文描述的数量级。

## 7. 速查表

```
每 key 内存      ≈ 101 B + sizeClass(keyLen)
每记录磁盘      = 17 + keyLen + valueLen
每 hint 记录    = 24 + keyLen
数据文件数      ≈ ceil(累计写入 / DataFileSize)，活动文件可超阈值
覆盖 n 轮放大   ≈ n
删除 d 后放大   ≈ 1/(1-d) + 墓碑
merge 峰值      ≈ 1.35 × 合并前
merge 后        = 1.00 × live（活动文件中的垃圾保留到下次）
启动            ≈ 文件数 × 0.5 ms + 读字节/带宽 + keys × 插入成本（62–462 ns/key）
```
