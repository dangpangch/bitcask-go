package bitcask

import (
	"hash/maphash"
	"sync"
)

// DefaultShardCount is the number of shards used by NewShardedIndex when the
// caller does not pick a count.
const DefaultShardCount = 16

// IndexEntry describes where the newest value of a key lives on disk.
//
// Entries are opaque position handles owned by the database; callers that
// implement Index must store and return them unchanged.
type IndexEntry struct {
	// FileID is the data file holding the record.
	FileID uint32
	// ValueSize is the length of the value in bytes.
	ValueSize uint32
	// ValuePos is the offset of the value inside the data file.
	ValuePos int64
	// Timestamp is the record timestamp (Unix seconds).
	Timestamp uint32
}

// Index maps keys to their newest on-disk location: the in-memory keydir.
//
// Implementations must be safe for concurrent use and satisfy these rules:
//
//   - Get, Set and Delete may be called concurrently from different goroutines;
//   - Range observes one atomic snapshot of the entire index: it excludes
//     concurrent Set/Delete for its duration, and must not deadlock with
//     concurrent point operations;
//   - the callback passed to Range must not call back into the Index.
//
// Keys are passed as []byte on the hot path so callers do not pay for a
// string conversion on every lookup; implementations must not retain the
// slice after the call. Range hands out strings, which the implementation
// owns for the duration of the callback.
type Index interface {
	// Get returns the entry for key, if present.
	Get(key []byte) (IndexEntry, bool)
	// Set stores entry as the newest location of key. The key is copied.
	Set(key []byte, entry IndexEntry)
	// Delete removes key from the index. It is a no-op when absent.
	// The key slice is only read during the call.
	Delete(key []byte)
	// Range visits every entry until fn returns false.
	Range(fn func(key string, entry IndexEntry) bool)
	// Len returns the number of indexed keys.
	Len() int
}

type indexShard struct {
	mu sync.RWMutex
	m  map[string]IndexEntry
}

// ShardedIndex is the default Index: a hash table split into independent
// shards, each guarded by its own RWMutex. Point reads and writes only contend
// within one shard, while Range freezes all shards for a consistent snapshot.
type ShardedIndex struct {
	seed   maphash.Seed
	shards []indexShard
	mask   uint64
}

// NewShardedIndex returns a ShardedIndex with the requested shard count rounded
// up to a power of two. A count <= 0 selects DefaultShardCount.
func NewShardedIndex(shards int) *ShardedIndex {
	if shards <= 0 {
		shards = DefaultShardCount
	}
	n := 1
	for n < shards {
		n <<= 1
	}
	if n > 1<<10 {
		n = 1 << 10
	}

	ix := &ShardedIndex{
		seed:   maphash.MakeSeed(),
		shards: make([]indexShard, n),
		mask:   uint64(n - 1),
	}
	for i := range ix.shards {
		ix.shards[i].m = make(map[string]IndexEntry)
	}
	return ix
}

func (ix *ShardedIndex) shardFor(key []byte) *indexShard {
	return &ix.shards[maphash.Bytes(ix.seed, key)&ix.mask]
}

// Get returns the entry for key, if present.
func (ix *ShardedIndex) Get(key []byte) (IndexEntry, bool) {
	s := ix.shardFor(key)
	s.mu.RLock()
	e, ok := s.m[string(key)]
	s.mu.RUnlock()
	return e, ok
}

// Set stores entry as the newest location of key.
func (ix *ShardedIndex) Set(key []byte, entry IndexEntry) {
	s := ix.shardFor(key)
	s.mu.Lock()
	s.m[string(key)] = entry
	s.mu.Unlock()
}

// Delete removes key from the index. It is a no-op when absent.
func (ix *ShardedIndex) Delete(key []byte) {
	s := ix.shardFor(key)
	s.mu.Lock()
	delete(s.m, string(key))
	s.mu.Unlock()
}

// Range visits every entry in arbitrary order until fn returns false. All
// shards are read-locked while fn runs, so the snapshot is atomic and writers
// wait for the callback to finish.
func (ix *ShardedIndex) Range(fn func(key string, entry IndexEntry) bool) {
	for i := range ix.shards {
		ix.shards[i].mu.RLock()
	}
	defer func() {
		for i := len(ix.shards) - 1; i >= 0; i-- {
			ix.shards[i].mu.RUnlock()
		}
	}()

	for i := range ix.shards {
		for key, entry := range ix.shards[i].m {
			if !fn(key, entry) {
				return
			}
		}
	}
}

// Len returns the number of indexed keys.
func (ix *ShardedIndex) Len() int {
	n := 0
	for i := range ix.shards {
		ix.shards[i].mu.RLock()
		n += len(ix.shards[i].m)
		ix.shards[i].mu.RUnlock()
	}
	return n
}
