package keydir

import (
	"hash/maphash"
	"sync"
)

type hashShard struct {
	mu sync.RWMutex
	m  map[string]Entry
}

// ShardedIndex is the default Index: a hash table split into independent
// shards, each guarded by its own RWMutex. Point reads and writes only contend
// within one shard, while Range freezes all shards for a consistent snapshot.
type ShardedIndex struct {
	seed   maphash.Seed
	shards []hashShard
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
		shards: make([]hashShard, n),
		mask:   uint64(n - 1),
	}
	for i := range ix.shards {
		ix.shards[i].m = make(map[string]Entry)
	}
	return ix
}

func (ix *ShardedIndex) shardFor(key []byte) *hashShard {
	return &ix.shards[maphash.Bytes(ix.seed, key)&ix.mask]
}

// Get returns the entry for key, if present.
func (ix *ShardedIndex) Get(key []byte) (Entry, bool) {
	s := ix.shardFor(key)
	s.mu.RLock()
	e, ok := s.m[string(key)]
	s.mu.RUnlock()
	return e, ok
}

// Set stores entry as the newest location of key.
func (ix *ShardedIndex) Set(key []byte, entry Entry) {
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
func (ix *ShardedIndex) Range(fn func(key string, entry Entry) bool) {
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
