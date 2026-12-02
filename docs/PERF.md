# 性能测试报告

测试日期 2026-12-02，代码版本 `a18308c`（keydir 使用开源 ART/B-tree 之后）。所有数字均为本机实测，**只代表数量级**，结论见 §7。

## 1. 环境

| 项 | 值 |
|---|---|
| CPU | 12th Gen Intel i7-1260P（8 线程） |
| 内存 | 7 GB |
| 内核/文件系统 | Linux ext4（`/dev/sdd`）；`/tmp` 为 tmpfs |
| Go | go1.27.4 linux/amd64 |
| 依赖 | 全部来自 `vendor/`（`-mod=vendor`） |
| 数据目录 A（吞吐/延迟） | `/tmp`（tmpfs，内存盘） |
| 数据目录 B（持久化成本） | 工作区磁盘（ext4） |

测量工具：

| 工具 | 位置 | 用途 |
|---|---|---|
| Go benchmarks | `go test -bench` | 引擎与索引的微基准（§3、§4） |
| `cmd/perf-latency` | 本仓库 | 端到端吞吐与 p50/p99/p999 延迟（§5） |
| `cmd/perf-disk` | 本仓库 | 真实磁盘 fsync、批量提交、重开成本（§6） |

## 2. 复现命令

```bash
# 引擎微基准（tmpfs 或任意目录；每次运行约 40s）
go test -run '^$' -bench . -benchtime=1s -count=3 ./...

# keydir 三种实现
go test -run '^$' -bench BenchmarkIndex -benchtime=1s -count=3 ./keydir/

# 端到端延迟（默认 200k key × 512 B、8 线程；可调 -keys/-ops/-value/-goroutines）
go run ./cmd/perf-latency -dir /tmp

# 持久化成本：务必指向真实文件系统
go run ./cmd/perf-disk -dir /mnt/nvme/scratch
```

探针参数：

| 探针 | 参数 | 默认 |
|---|---|---|
| `perf-latency` | `-dir` 父目录 / `-keys` / `-value` / `-ops` / `-goroutines` | 临时目录 / 200000 / 512 / 200000 / 8 |
| `perf-disk` | `-dir` 父目录 / `-keys` / `-sync-ops` / `-value` | 临时目录 / 20000 / 3000 / 256 |

两个探针都会在 `-dir` 下创建临时子目录并在退出时删除；`perf-latency` 的 `Merge` 数字只有在数据量超过 `DataFileSize`（32 MiB）产生轮转后才有意义。

## 3. 引擎微基准（tmpfs，`-count=3`，中位数）

| 基准 | 结果 | 折算吞吐 | 分配 |
|---|---|---|---|
| `BenchmarkPut`（128 B value） | 843 ns/op | 1.19 M puts/s | 400 B，4 allocs |
| `BenchmarkGet`（128 B value） | 409 ns/op | 2.45 M gets/s | 152 B，2 allocs |
| `BenchmarkGetRandom`（1 万 key 工作集） | 671 ns/op | 1.49 M ops/s | 152 B，2 allocs |
| `BenchmarkGetParallel`（8 线程） | 686 ns/op | 1.46 M ops/s | 152 B，2 allocs |
| `BenchmarkMixedReadWrite`（80/20） | 922 ns/op | 1.08 M ops/s | 86 B，2 allocs |
| `BenchmarkBatchPut`（100 条/批） | 150 µs/批 | 0.67 M keys/s（1.5 µs/key） | 819 allocs/批 |
| `BenchmarkMergeAndReopen` | 15.0 ms/op | — | 21 MB/op |

## 4. keydir 索引（10 万 key，`-count=3`，中位数）

| 实现 | Get | Set | Range（10 万 key） |
|---|---|---|---|
| 分片哈希（默认） | **184 ns** | 225 ns | 1.09 ms（10.9 ns/key，无序） |
| ART（plar/go-adaptive-radix-tree） | 637 ns | **177 ns** | 6.13 ms（61 ns/key，升序） |
| BTree（google/btree） | 986 ns | 586 ns | 3.27 ms（33 ns/key，升序） |

索引层数据只用于选型：引擎的 `Get` 还包含一次 `pread` 与值拷贝，索引差异会被 I/O 摊薄（见 §5 最后一节）。

## 5. 端到端（tmpfs，200k key × 512 B value）

| 操作 | 结果 |
|---|---|
| 填充 | 350 ms（1.75 µs/put，571k puts/s，磁盘 103 MB） |
| 随机 Get | p50 **1.59 µs** / p90 2.11 µs / p99 3.32 µs / p999 21.8 µs / max 385 µs；549k ops/s |
| 随机覆盖 Put | p50 1.47 µs / p90 2.27 µs / p99 13.1 µs / p999 51 µs / max 262 µs；499k ops/s |
| 覆盖后磁盘 | 206 MB = **2.0x** live（未 merge） |
| 迭代器全量扫描（含读 value） | 1.44 µs/key（697k keys/s） |
| Merge | 623 ms，206 → 109 MB（**0.53x**） |
| 重开（hint 加速） | 110 ms / 20 万 key（**550 ns/key**） |
| 8 线程 80/20 混合 | 1.04 M ops/s |
| `SyncWrites=true` | p50 1.32 µs（**tmpfs 上无意义**，见 §6） |

引擎换 keydir 实现（10 万 key × 64 B value，put/get 各 10 万次）：

| keydir | Put | Get |
|---|---|---|
| 分片哈希 | 1332 ns | 908 ns |
| ART | 1362 ns | 775 ns |
| BTree | 1875 ns | 1001 ns |

差异主要在 `Put`（索引写入成本）；`Get` 的差别落在噪声区间内，因为一次 `pread` 就有约 1 µs。

## 6. 真实磁盘（ext4）：持久化成本

| 操作 | 延迟 | 吞吐 |
|---|---|---|
| Put，`SyncWrites=false` | mean 1559 ns，p50 1.0 µs，p99 7.8 µs，p999 71 µs | 620k puts/s |
| Get 随机 | mean 1166 ns，p50 1.0 µs，p99 2.7 µs，p999 27 µs | 810k gets/s |
| **Put，`SyncWrites=true`（每条 fsync）** | **mean 1.67 ms，p50 1.57 ms，p99 2.87 ms，p999 4.13 ms** | **598 puts/s** |
| Batch 100 条 + `SyncWrites=true`（每批一次 fsync） | 2.20 ms/批 | 45.5k keys/s |
| 重开 2 万 key（无 hint，全量扫描） | 10 ms | — |

**结论**：单条 `fsync` 约 **1.5 ms**（该盘的 fsync 延迟），批量提交把每 key 成本从 1.57 ms 降到 22 µs，约 **71 倍**；tmpfs 上测到的 1.3 µs 完全不代表持久化成本。

## 7. 分析

1. **读路径接近下限**：Get = 一次哈希查表 + 一次 `pread` + 一次值拷贝；2 次分配（主要是返回值副本）。tmpfs 上 p50 1.59 µs，其中 syscall 占大头。
2. **默认写路径不做 fsync**，百万级 ops/s；持久化成本完全由 fsync 决定，应优先用 `WriteBatch`（每批一次 fsync）。
3. **尾延迟**：p999 在 20–70 µs，max 达 385 µs，来源是 GC 与调度抖动，不影响 p50/p99。
4. **索引选型**：点查/单条写用默认分片哈希；需要有序遍历时换 ART/B-tree，代价是 Get 3.5×/5.4×。
5. **merge**：tmpfs 上 623 ms 处理 206 MB（约 330 MB/s 重写），峰值磁盘约为合并前的 1.35 倍；真实磁盘会更慢。
6. **启动**：hint 让 20 万 key 的重开降到 110 ms（550 ns/key），成本主要是 keydir 构建，不是 I/O（详见 [MEMORY_DISK.md](MEMORY_DISK.md) §3.3）。

## 8. 已知瓶颈与后续

| 瓶颈 | 证据 | 下一步 |
|---|---|---|
| `fdCache.mu` 全局锁 | 多核读在 4 线程见顶（约 2.1 M ops/s），profile 中 `fdCache.acquire` 占 26% | 分片 fd 缓存（每分片独立 LRU） |
| Get 每次 2 次分配 | `BenchmarkGet` 152 B/2 allocs | 提供只读零拷贝视图 API |
| Put 每次 4 次分配 | `BenchmarkPut` 400 B/4 allocs | 编码缓冲 `sync.Pool`、Batch 预分配 |
| 单条 fsync 仅 598/s | §6 | 已有 Batch；可再加组提交（group commit） |
| keydir 构建 | 重开 550 ns/key | 预分配 map / 并行构建 |

## 9. 测量说明与局限

- 数据目录在 **tmpfs** 时所有 I/O 都是内存操作，`fsync` 几乎免费；只有 §6 的数字可以用于持久化决策。
- 这是共享机器，**同机跨轮次波动可达 ±30%**（§3/§4 已用 `-count=3` 取中位数；§5/§6 为单轮采样）。跨轮次比较绝对值不可靠，比较同一轮内的相对比例更可靠。
- 百分位测量在每轮操作外包了 `time.Now()`，引入约 30–40 ns/op 的固定开销，对 p50 有轻微高估。
- 各节 value 大小不同：§3 为 128 B，§5 为 512 B，§5 索引对比为 64 B，§6 为 256 B。
- 缓存状态（页缓存、CPU 频率、GC 时机）会影响结果；报告未做 CPU 频率锁定。
