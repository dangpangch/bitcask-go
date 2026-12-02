package bitcask

import "github.com/dangpangch/bitcask-go/keydir"

// The in-memory keydir lives in the keydir package. These aliases keep the
// engine's public API stable and give callers one import.

// Index maps keys to their newest on-disk location: the in-memory keydir.
// Implementations must be safe for concurrent use; see keydir.Index for the
// full contract.
type Index = keydir.Index

// IndexEntry describes where the newest value of a key lives on disk.
type IndexEntry = keydir.Entry

// ShardedIndex is the default Index: a hash table split into independent
// shards, each guarded by its own RWMutex.
type ShardedIndex = keydir.ShardedIndex

// DefaultShardCount is the shard count used by NewShardedIndex when the caller
// does not pick one.
const DefaultShardCount = keydir.DefaultShardCount

// SortedIndex is implemented by ordered indexes (ART, B-tree); their Range
// visits keys in ascending order.
type SortedIndex = keydir.SortedIndex

// NewShardedIndex returns a sharded hash-map index.
func NewShardedIndex(shards int) *keydir.ShardedIndex { return keydir.NewShardedIndex(shards) }

// NewART returns an adaptive radix tree index. It iterates keys in ascending
// order.
func NewART() *keydir.ART { return keydir.NewART() }

// NewBTree returns a B-tree index. It iterates keys in ascending order.
func NewBTree() *keydir.BTree { return keydir.NewBTree() }
