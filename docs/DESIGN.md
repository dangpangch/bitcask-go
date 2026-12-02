# 设计说明

## 1. 不变量

实现依赖以下不变量；违反任意一条都意味着 bug：

1. **活动文件以完整记录结尾**：`Put`/`Batch` 的 `pwrite` 失败或短写时立即 `Truncate` 回滚到旧 offset。
2. **keydir 只指向完整记录**：索引更新发生在写入成功（以及 `SyncWrites` 时的 fsync）之后。
3. **全序 `(fileID, 文件内偏移)`**：重放时按 fileID 升序、文件内偏移升序，后写覆盖先写。活动文件 ID 始终最大。
4. **merge 不改变 fileID**：压实输出沿用输入文件的 ID，因此不变量 3 在替换前后一致。
5. **hint 只在完全合法时被信任**：校验失败整文件回退扫描。
6. **部分安装的 merge 永不被服务**：Open 在返回前必然完成或丢弃 `merge/`。
7. **每个目录同一时刻至多一个打开实例**：`flock(LOCK_EX|LOCK_NB)`。

## 2. 文件生命周期

```
新建(0.data) ──写入──> 活动文件 ──轮转──> 不可变文件 ──merge──> 压实后的不可变文件
                                      (fsync + maxID+1)     (同 ID + hint)
```

- **轮转**：当 `writeOffset > 0` 且 `writeOffset+n > DataFileSize` 时触发。步骤：fsync 旧活动文件 → 创建 `maxFileID+1` → fsync 目录 → 切换。轮转无条件 fsync，与 `SyncWrites` 无关。
- **轮转后**：旧文件只读；读取通过 `fdCache` 按需打开（引用计数 + LRU，容量 `FdCacheSize`）。
- **Close**：先取 `mergeMu` 等待 merge 结束，再 fsync 活动文件、关闭活动文件与 fd 缓存、释放 flock。

## 3. 启动恢复

```
Open
 ├─ 参数归一化 + MkdirAll
 ├─ flock(LOCK_EX|LOCK_NB)              → 失败 ErrDBLocked
 ├─ recoverMergeDir()                    → 有标记：完成安装；无标记：删除 staging
 ├─ 扫描 *.data 得到 fileID 升序列表    → 无文件则创建 000000000.data
 ├─ 逐文件重建 keydir
 │    ├─ 非活动文件：合法 hint ? 应用 : 扫描
 │    ├─ 活动文件：总是扫描，损坏尾部截断到最后完整记录
 │    └─ 非活动文件损坏 → ErrCorrupted（不静默丢历史）
 └─ 打开活动文件（O_RDWR），定位写入点
```

扫描/加载过程中对每条记录校验：header 合法性、长度不越过文件尾、CRC；normal 写入 keydir，delete 从 keydir 删除。

## 4. Merge 状态机

`Merge()` 只处理 fileID 小于活动文件 ID 的文件（阶段开始时快照），因此运行期间写入/轮转产生的新文件不会被错误替换。

### 4.1 stage（不持数据库写锁）

1. 清空并重建 `merge/`。
2. 逐文件顺序扫描（同一时刻只开一个源 fd），校验 CRC。
3. 对每条 normal 记录，在读锁内比较 `keydir[key].fileID == id` 且 `valuePos` 与当前记录一致：命中才复制原始记录字节到 `merge/<id>.data`，并同步生成 hint（新 valuePos），记入 `staged[key]`。
4. delete 记录与过期记录不输出；没有 live 记录的文件也产生空 data/hint，避免安装期删除文件。
5. 所有 data/hint `Sync`，fsync `merge/` 目录；写 `MERGE_FINISHED` 并再次 fsync → **提交点**。

### 4.2 install（持数据库写锁，短临界区）

1. 按 fileID 升序 rename `merge/<id>.hint`、`<id>.data` 覆盖主目录同名文件。
2. fsync 主目录。
3. 遍历 keydir：`entry.fileID ∈ 被替换集合` 的条目替换为 `staged[key]`（该 key 必然存在，缺失视为内部错误）。
4. 从 fd 缓存 `discard` 被替换文件（写锁保证引用计数为 0）。
5. 删除 `merge/`（含 marker），fsync 主目录。

### 4.3 崩溃窗口

| 崩溃时机 | 磁盘状态 | 下次 Open 行为 |
|---|---|---|
| stage 中、marker 之前 | 主目录未变，`merge/` 不完整 | 无 marker → 删除 `merge/`，旧数据完好 |
| marker 之后、install 之前 | 完整 staging + marker | 有 marker → 完成 rename，加载 keydir |
| install 中途 | 部分文件已替换 + marker | 有 marker → 幂等完成剩余 rename |
| install 完成、清理中途 | 全部替换；`merge/` 可能残留 | 无 marker → 删除残留目录 |

因为 Open 在加载 keydir 之前完成上述步骤，且 flock 排除并发读者，部分安装状态不会被服务。

### 4.4 并发正确性

- 活动文件 ID 最大且不参与 merge，并发写入只落在活动文件或更新的文件。
- stage 只复制当时 keydir 指向的 live 记录；并发更新/删除只在更新文件中留下新记录，重放时后写覆盖。
- 复制到的旧记录即使已被并发覆盖也只是冗余，仍被更新文件中的记录遮蔽。

## 5. 并发与锁顺序

| 锁 | 保护 | 持有者 |
|---|---|---|
| `mergeMu` | 串行 Merge 与 Close | Merge、Close |
| `db.mu`（RWMutex） | 结构性屏障：`active`、`closed`、文件布局。独占时禁止一切点操作 | install、Batch.Commit、Close 取独占；Get/Put/Delete/Sync/迭代器取共享 |
| `db.writeMu` | 追加日志与轮转（单写者） | Put、Delete、Batch.Commit、Sync |
| `Index` 内部锁 | keydir 读写 | `ShardedIndex` 每分片一个 RWMutex（点操作只触碰一个分片）；`ART`/`BTree` 各一个 RWMutex |
| `fdCache.mu` | 句柄表、LRU、引用计数 | Get、迭代器 `Value`、install |

**固定获取顺序**：`mergeMu → db.mu → writeMu → index 分片 → fdCache.mu`。

- `Get`：`db.mu.RLock` → `index.Get`（单分片 RLock）→ `fdCache.acquire` → `ReadAt` → release。持有共享锁直到 `pread` 返回，所以 install 不会在读取中途替换文件。
- `Put`/`Delete`：`db.mu.RLock` → `writeMu` → 追加写 → `index.Set`。共享锁阻止 install 与自身交错，`writeMu` 保证追加点唯一；**写者不再阻塞读者**。
- `Batch.Commit`：`db.mu.Lock`（独占）→ 追加写 → 批量更新索引。独占保证读者要么看到整批、要么全看不到。
- `NewIterator`：`db.mu.RLock` 并持有到 `Close`；快照由 `index.Range` 提供（原子冻结全部分片）；`Value` 只走 `fdCache`，不重入锁。
- merge stage：不持 `db.mu`，用 `index.Get` 判断 live；并发写入只会产生更新的记录，安装时自然被跳过。
- merge install：`db.mu.Lock` → rename → `index.Range` 收集 → `index.Set` 应用 → `fdCache.discard`。
- `Close`：`mergeMu` → `db.mu.Lock` → `closeLocked`。

为什么区分 `db.mu` 与 `writeMu`：`db.mu` 是正确性屏障（文件替换 vs 读取），只在 install/批量/关闭时需要独占；追加日志本身只需串行化，因此普通写只拿共享锁 + `writeMu`，读与写可以真正并行。代价是迭代器不再阻塞写者——快照一致性由 `index.Range` 保证，旧记录在文件被 merge 之前始终可读。

尚未解决：`fdCache.mu` 仍是全局锁，每次 `Get` 都要 acquire/release，是当前多核读扩展的瓶颈（实测 8 线程读 2.1M ops/s，profile 显示 `fdCache.acquire` 占 26%）。升级路径：分片 fd 缓存或每分片独立 LRU。

## 6. 失败模式

| 场景 | 处理 |
|---|---|
| 空 key | `ErrKeyIsEmpty`，不写盘 |
| 键不存在 | `ErrKeyNotFound`（Delete 不追加墓碑） |
| 关闭后操作 | `ErrDBClosed`；重复 Close 返回 nil |
| 同目录二次 Open | `ErrDBLocked` |
| 写失败/短写 | `Truncate` 回滚活动文件到旧 offset |
| fsync 失败（SyncWrites） | 返回错误，不更新 keydir（记录可能已落盘，重开可见） |
| 活动文件尾部损坏 | 截断到最后完整记录，保留前缀 |
| 非活动文件损坏 | `ErrCorrupted`，拒绝启动 |
| hint 损坏/越界 | 回退为数据扫描 |
| staging 残留无 marker | 启动时删除 |
| install rename 失败 | 返回错误并内部关闭 DB，保留 marker，下次 Open 完成 |
| 记录大于 `DataFileSize` | 允许，独占新文件后超限 |
| 仅活动文件时 Merge | 返回 nil（no-op） |

## 7. 决策记录

| 编号 | 决策 | 理由 |
|---|---|---|
| D1 | 记录头加入 1 字节 `type`，delete 不再使用“特殊 value” | 空 value 是合法数据，哨兵值会冲突；类型字节语义明确 |
| D2 | hint 记录带 CRC 与严格越界校验 | 早期发现损坏并安全回退；论文未规定 hint 校验 |
| D3 | merge 使用 `merge/` 暂存目录 + `MERGE_FINISHED` 标记 | 论文未定义安装期崩溃语义；标记使安装可幂等完成 |
| D4 | 压实输出沿用原 fileID | 保持 `(fileID, offset)` 全序，安装中途也无需额外元数据 |
| D5 | 只合并 fileID 小于活动文件 ID 的文件 | 活动文件可能被并发写入，替换会丢失其 fd 指向的新数据 |
| D6 | fd 引用计数 + LRU；install 时 discard | merge 替换文件后旧偏移失效，必须在写锁内失效句柄 |
| D7 | Batch 进程内原子、崩溃非原子 | 论文原子单位是单条记录；整批 pwrite 已满足进程内一致，升级路径是批头 + CRC |
| D8 | Iterator 持共享锁，快照由 `Index.Range` 冻结 | 保持快照一致性，同时允许遍历期间的点写；pin fd 方案需为全部旧 inode 持有句柄，会放大 fd 占用 |
| D9 | 只有活动文件允许截断尾部 | 非活动文件的损坏意味着真实数据损坏，静默截断会丢历史 |
| D10 | Merge 显式调用、不自动调度 | 论文中 merge 由外部/后台管理；自动策略涉及阈值与 I/O 限速，暂不引入 |
| D11 | keydir 抽象为 `keydir.Index` 接口，默认 `ShardedIndex`（16 分片），另提供 `ART`、`BTree` | 点操作只争用单分片；有序结构可按接口接入，上层不变 |
| D14 | 有序实现额外暴露 `SortedIndex`（`Sorted() bool`） | 迭代器据此跳过 O(n log n) 排序；哈希实现保持无序、不实现该接口 |
| D12 | `db.mu` 只做结构性屏障，追加日志用 `writeMu` 串行 | 让读不被写阻塞；install/批量写仍需独占以保证可见性与文件替换安全 |
| D13 | 接口热路径用 `[]byte` 而非 `string` | 避免每次 `Get` 的 `[]byte→string` 逃逸分配（实测多 1 次 alloc / 16 B）；`Set` 内部复制，`Range` 交出实现自有的 string |
| D15 | ART/BTree 用单个 RWMutex，不再分片 | 有序遍历要求全局序，分片会破坏 Range 的升序语义；单锁换来有序与更低实现复杂度 |
| D16 | ART/B-tree 直接封装成熟开源库（google/btree v1.1.3、plar/go-adaptive-radix-tree v1.0.7），不自研 | 这两个结构删除/重平衡的正确性风险高；成熟库经大量项目验证。代价是接口装箱与 key 转换：点查中位数 113/434/677 ns（哈希/ART/B-tree）、ART 内存 125.3 B/key（自研版为 99.6），换来可维护性 |
| D17 | 依赖用 `go mod vendor` 固化并提交 | 构建与测试不依赖网络或 GOMODCACHE；升级走 `go get` + `go mod tidy && go mod vendor` |

## 8. 未来工作

- 有序索引（ART / B-Tree）配合迭代器，减少全量排序。
- 迭代器快照改为 pin fd，允许遍历期间并发写。
- Batch 崩溃原子性：批头记录条数 + 批 CRC，恢复时丢弃不完整批。
- 后台 merge、节流与自动触发阈值。
- 反向迭代、TTL、压缩、指标与 Prometheus 暴露。

内存占用、磁盘布局、实测数字与容量规划见 [MEMORY_DISK.md](MEMORY_DISK.md)。
