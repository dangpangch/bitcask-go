# bitcask-go

基于论文 [Bitcask: A Log-Structured Hash Table for Fast Key/Value Data](https://riak.com/assets/bitcask-intro.pdf)（Basho，2010）从零实现的 Go 存储引擎。

- 仅追加写数据文件 + 内存 keydir 索引
- CRC-32 校验、hint 文件、torn-tail 崩溃恢复
- 崩溃安全的 merge（`merge/` 暂存目录 + `MERGE_FINISHED` 提交标记）
- flock 单写者、可配置 fsync、fd 引用计数缓存
- WriteBatch（进程内原子）、升序 Iterator、基准测试
- keydir 可选实现：分片哈希（默认）、ART（[plar/go-adaptive-radix-tree](https://github.com/plar/go-adaptive-radix-tree)）、B-tree（[google/btree](https://github.com/google/btree)），见 `keydir/` 包
- 依赖经 `vendor/` 固化，构建无需网络

文档：[README.md](README.md) · [docs/DESIGN.md](docs/DESIGN.md)（协议与不变量） · [docs/MEMORY_DISK.md](docs/MEMORY_DISK.md)（内存/磁盘布局与容量规划） · [docs/PERF.md](docs/PERF.md)（性能测试报告）

## 快速开始

```go
package main

import (
	"fmt"

	bitcask "github.com/dangpangch/bitcask-go"
)

func main() {
	db, err := bitcask.Open(bitcask.Options{DirPath: "/tmp/bitcask-demo"})
	if err != nil {
		panic(err)
	}
	defer db.Close()

	if err := db.Put([]byte("hello"), []byte("bitcask")); err != nil {
		panic(err)
	}
	value, err := db.Get([]byte("hello"))
	if err != nil {
		panic(err)
	}
	fmt.Println(string(value)) // bitcask

	if err := db.Merge(); err != nil {
		panic(err)
	}
}
```

## 论文机制映射

| 论文概念 | 本实现 |
|---|---|
| 仅追加数据文件（append-only data file） | `datafile.go`：单次 `pwrite` 追加，只读句柄走 `fd_cache.go` |
| keydir（内存哈希表） | `keydir/` 包的 `Index` 接口 + 三种实现：`ShardedIndex`（默认，16 分片 map）、`ART`、`BTree`；条目为 `IndexEntry{FileID, ValueSize, ValuePos, Timestamp}` |
| 记录 CRC 校验 | `record.go`：CRC-32 IEEE，覆盖 type/timestamp/keySize/valueSize/key/value |
| 删除墓碑 | `type=1` 的 delete 记录，value 为空 |
| hint 文件 | `hint.go`：merge 时生成，启动时优先加载，损坏则回退扫描 |
| merge / 压实 | `merge.go`：stage → install 两阶段，崩溃可恢复 |
| 目录锁（单写者） | `fio.go` + `file_lock_unix.go`：`flock(LOCK_EX|LOCK_NB)` |
| fsync 策略 | `Options.SyncWrites`；轮转与 Close 必然 fsync |
| 数据文件轮转 | 达到 `Options.DataFileSize` 时 fsync 旧文件并新建 `maxFileID+1` |

## API

```go
func Open(options Options) (*DB, error)
func DefaultOptions() Options

func (db *DB) Get(key []byte) ([]byte, error)   // 返回副本
func (db *DB) Put(key, value []byte) error      // key 非空，value 可为空
func (db *DB) Delete(key []byte) error          // 键不存在返回 ErrKeyNotFound，不写墓碑
func (db *DB) Sync() error
func (db *DB) Merge() error
func (db *DB) NewWriteBatch() *WriteBatch
func (db *DB) NewIterator() Iterator
func (db *DB) Close() error                     // 幂等
```

### WriteBatch

```go
batch := db.NewWriteBatch()
batch.Put([]byte("a"), []byte("1"))
batch.Delete([]byte("b"))
batch.Commit()
```

批内写入一次落盘，读者要么看到整批、要么看不到。**崩溃原子性不保证**：单次 `pwrite` 撕裂时，恢复可能保留批的前缀（论文的原子单位是单条记录）。

### Iterator

```go
it := db.NewIterator()
defer it.Close()
for it.Rewind(); it.Valid(); it.Next() {
	key := it.Key()
	value, err := it.Value()
	// ...
}
```

迭代器在创建时对 keydir 做一次原子快照，并持有数据库共享锁直到 `Close`。遍历期间 `Put`/`Delete` 可以继续执行（不会影响快照中的值），但 merge 的安装阶段和 `Close` 会等待迭代器关闭；请先关闭迭代器再关闭 DB。使用 `ART`/`BTree` 时快照本身已有序，迭代器不再排序。

## Options

| 字段 | 默认值 | 说明 |
|---|---|---|
| `DirPath` | 必填 | 数据库目录 |
| `DataFileSize` | 256 MiB | 数据文件轮转阈值；超大记录允许独占新文件 |
| `SyncWrites` | `false` | 每次写入先 fsync 再更新 keydir |
| `FdCacheSize` | 128 | 只读数据文件句柄缓存上限 |
| `Index` | `nil` | keydir 实现；`nil` 时使用 `NewShardedIndex(16)`，可选 `NewART()` / `NewBTree()` |

`Options{}` 零值可用（`DataFileSize`/`FdCacheSize` 为 0 时取默认值），`DirPath` 为空返回 `ErrDirPathEmpty`，负数配置返回 `ErrOptionsInvalid`。

### keydir 索引

`Index` 是 keydir 的唯一抽象（`keydir/` 包），上层 `Get/Put/Delete/Batch/Merge/Iterator` 与具体实现无关。仓库自带三种实现：

| 实现 | 结构 | 每 key 内存 | Get | Set | Range（10 万 key） |
|---|---|---|---|---|---|
| `ShardedIndex`（默认） | 16 分片哈希 map | 116.5 B | **113 ns** | 168 ns | 无序，1.2 ms |
| `ART` | [plar/go-adaptive-radix-tree](https://github.com/plar/go-adaptive-radix-tree) | 125.3 B | 434 ns | 205 ns (2 allocs) | 升序，6.1 ms |
| `BTree` | [google/btree](https://github.com/google/btree)（度 16） | 123.7 B | 677 ns | 701 ns | 升序，2.5 ms |

数据来自 `go test -bench BenchmarkIndex`（10 万 key，单线程，5 次采样中位数，仅索引，不含磁盘 I/O）+ 50 万 key 的内存实测；同机波动可达 ±30%。分片哈希点查最快且零分配；ART/B-tree 的代价是 `[]byte`→`string` 转换（Range 每 key 一次分配）和接口装箱（ART 的 value 是 `interface{}`），换来有序遍历——迭代器检测到 `SortedIndex` 后跳过排序。多核混合负载下分片哈希仍最优（见 [docs/MEMORY_DISK.md](docs/MEMORY_DISK.md)）。

```go
db, err := bitcask.Open(bitcask.Options{DirPath: "/tmp/db", Index: bitcask.NewART()})
```

任何满足下面契约的实现都可以通过 `Options.Index` 接入（例如跳表），无需改动引擎。

```go
type Index interface {
    Get(key []byte) (IndexEntry, bool)   // 热路径，不得持有 key
    Set(key []byte, entry IndexEntry)    // 必须复制 key
    Delete(key []byte)
    Range(fn func(key string, entry IndexEntry) bool)
    Len() int
}
```

契约：

- `Get/Set/Delete` 可并发调用；实现必须自带同步（`ShardedIndex` 每分片一个 `RWMutex`）。
- `Range` 必须提供**原子快照**：回调期间排除并发 `Set/Delete`，且不得与点操作互相死锁；回调拿到的是实现持有的 key，禁止在回调内再次调用该 `Index`。
- 若 `Range` 按键升序输出，额外实现 `Sorted() bool`（`SortedIndex`），迭代器会跳过排序。
- `Get` 传入的 `[]byte` 只在调用期间有效，实现不得保留引用；`Set` 必须复制 key，因为调用方会复用缓冲区。

```go
db, err := bitcask.Open(bitcask.Options{
    DirPath: "/tmp/db",
    Index:   bitcask.NewShardedIndex(64), // 也可用 NewART() / NewBTree()
})
```

## 磁盘格式（小端）

### 数据文件记录

| 偏移 | 字段 | 类型 | 字节 | 说明 |
|---|---|---|---|---|
| 0 | crc | uint32 | 4 | CRC-32 IEEE，覆盖其后全部字节 |
| 4 | type | uint8 | 1 | 0 = normal，1 = delete |
| 5 | timestamp | uint32 | 4 | Unix 秒，仅记录 |
| 9 | keySize | uint32 | 4 | > 0 |
| 13 | valueSize | uint32 | 4 | 可为 0 |
| 17 | key | bytes | keySize | |
| 17+ks | value | bytes | valueSize | delete 记录为空 |

### hint 文件记录

| 偏移 | 字段 | 类型 | 字节 |
|---|---|---|---|
| 0 | crc | uint32 | 4，覆盖其后全部字节 |
| 4 | timestamp | uint32 | 4 |
| 8 | keySize | uint32 | 4 |
| 12 | valueSize | uint32 | 4 |
| 16 | valuePos | int64 | 8 |
| 24 | key | bytes | keySize |

hint 由 merge 生成；加载时校验 CRC、key 非空、`valuePos >= 17+keySize`、`valuePos+valueSize <= 数据文件大小`，任一失败整文件回退为数据扫描。

### 目录布局

```
<dir>/
  LOCK                 # flock 锁文件
  000000000.data       # 9 位零填充 fileID
  000000000.hint       # 可选，merge 产物
  merge/               # 仅 merge 期间存在
    000000000.data
    000000000.hint
    MERGE_FINISHED     # 提交标记
```

## 启动与恢复

1. `flock` 获取目录锁，失败返回 `ErrDBLocked`。
2. 处理 merge 残留：有 `MERGE_FINISHED` 则幂等完成安装，否则删除未提交的 `merge/`。
3. 按 fileID 升序重建 keydir：非活动文件优先用合法 hint，否则扫描；活动文件总是扫描。
4. 非活动文件损坏返回 `ErrCorrupted`；活动文件尾部损坏（torn tail）截断到最后一条完整记录，保留前缀。
5. 活动文件以 `O_RDWR` 打开并定位写入点。

## Merge

`db.Merge()` 是显式、阻塞的维护操作，只压实**活动文件之外**的数据文件：

1. **stage**：逐文件扫描，按 keydir 校验只复制 live 记录到 `merge/<id>.data`，同步写入 `<id>.hint`；全部 fsync 后写 `MERGE_FINISHED`。
2. **install**：按 fileID 升序 rename 覆盖主目录同名文件，更新 keydir 中的位置并丢弃旧 fd，删除暂存目录。
3. **启动恢复**：存在占位标记则幂等完成剩余 rename，之后才加载 keydir——部分安装状态不会被服务。

merge 输出沿用原 fileID，`(fileID, offset)` 排序规则在替换前后不变；活动文件 ID 最大且不参与合并，并发写入不受影响。

## 并发与一致性

- 单进程单写者（flock 保证）；同一目录二次 `Open` 返回 `ErrDBLocked`。
- 读并发、写串行（`sync.RWMutex`）。
- `Get` 返回值副本；`Put` 返回后调用方可复用传入缓冲区。
- keydir 常驻内存，容量受 RAM 限制（论文固有约束）。
- 默认 `SyncWrites=false` 时，进程崩溃不丢已返回数据，但机器掉电可能丢失最近未 fsync 的写入；轮转与 `Close` 强制 fsync。

## 基准测试

环境：Linux amd64，12th Gen Intel(R) Core(TM) i7-1260P，Go 1.27.4。

```bash
go test -run '^$' -bench . -benchtime=1s
```

| 基准 | 结果 | 说明 |
|---|---|---|
| `BenchmarkPut` | 778 ns/op，384 B/op，4 allocs | 13B key、128B value，不 fsync |
| `BenchmarkGet` | 400 ns/op，152 B/op，2 allocs | 单 key，fd 缓存命中 |
| `BenchmarkGetRandom` | 593 ns/op，152 B/op，2 allocs | 1 万 key 随机读 |
| `BenchmarkBatchPut` | 106 µs/op，819 allocs | 每批 100 条写，约 1.06 µs/key |
| `BenchmarkMergeAndReopen` | 10.0 ms/op，20.3 MB/op | 5000 key ×3 轮覆盖后 merge + 重开 |

数字随机器与文件系统变化，仅作数量级参考。`Get` 的分配主要来自返回值副本；`MergeAndReopen` 包含一次全量重写与重开扫描。

## 限制与非目标

- 不支持多进程并发写；Windows 仅提供 stub（`Open` 返回 `ErrUnsupportedPlatform`）。
- 无 TTL、压缩、加密、反向迭代、MVCC/事务隔离、网络服务层。
- 迭代器持有共享锁，merge 安装与 `Close` 会等待其关闭；点写不再被阻塞。
- Batch 只有进程内原子性，崩溃时不保证整批原子。
- 无自动 merge 调度，需要显式调用 `Merge()`。
- 记录大于 `DataFileSize` 时允许写入（独占新文件，文件会超过阈值）。

## 项目结构

```
db.go                  DB 生命周期、恢复、读写、轮转
options.go             Options 与默认值
record.go              数据记录 / hint 记录编解码与 CRC
datafile.go            数据文件追加写
fd_cache.go            带引用计数的只读 fd 缓存
hint.go                hint 读写与回退
merge.go               merge stage/install/启动恢复
batch.go               WriteBatch
iterator.go            Iterator
keydir/keydir.go       Entry、Index、SortedIndex 契约
keydir/hash.go         分片哈希实现（默认）
keydir/art.go          ART 封装（plar/go-adaptive-radix-tree）
keydir/btree.go        B-tree 封装（google/btree）
vendor/                固化的第三方依赖
fio.go                 文件名、目录 fsync、fileID 解析
file_lock_unix.go      flock（unix）
file_lock_other.go     非 unix stub
*_test.go              单元、恢复、merge、并发测试与基准
cmd/perf-latency/      端到端吞吐与延迟分位探针
cmd/perf-disk/         真实磁盘 fsync 成本探针
docs/DESIGN.md         设计说明：不变量、恢复、merge 状态机、决策记录
docs/MEMORY_DISK.md    内存/磁盘布局、实测占用、容量规划、优化路径
docs/PERF.md           性能测试报告（环境、结果、复现命令）
```

## 第三方依赖

| 模块 | 版本 | 用途 | 许可证 |
|---|---|---|---|
| [github.com/google/btree](https://github.com/google/btree) | v1.1.3 | `keydir.BTree`（泛型 B-tree） | Apache-2.0 |
| [github.com/plar/go-adaptive-radix-tree](https://github.com/plar/go-adaptive-radix-tree) | v1.0.7 | `keydir.ART`（自适应基数树） | MIT |

依赖通过 `go mod vendor` 固化在 `vendor/`，`go build`/`go test` 不需要网络或模块缓存。升级方式：

```bash
go get github.com/google/btree@latest github.com/plar/go-adaptive-radix-tree@latest
go mod tidy && go mod vendor
```

两个库都不是并发安全的，`keydir` 的封装用各自的 `sync.RWMutex` 串行化，`Range` 期间持有读锁以提供原子快照。

## 参考

- [Bitcask: A Log-Structured Hash Table for Fast Key/Value Data](https://riak.com/assets/bitcask-intro.pdf)
- [jsherer/bitcask](https://github.com/jsherer/bitcask)：记录与 hint 布局的交叉参考
