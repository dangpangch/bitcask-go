package keydir

import (
	"bytes"
	"sync"

	"github.com/google/btree"
)

// btreeDegree is the B-tree degree: each node holds up to 2*degree items and
// at least degree of them (except the root).
const btreeDegree = 16

// BTree is an ordered keydir backed by github.com/google/btree. Range visits
// keys in ascending order.
type BTree struct {
	mu sync.RWMutex
	t  *btree.BTreeG[btreeItem]
}

var _ SortedIndex = (*BTree)(nil)

type btreeItem struct {
	// key is owned by the tree; lookups pass a borrowed slice.
	key   []byte
	entry Entry
}

// NewBTree returns an empty B-tree index.
func NewBTree() *BTree {
	return &BTree{
		t: btree.NewG[btreeItem](btreeDegree, func(a, b btreeItem) bool {
			return bytes.Compare(a.key, b.key) < 0
		}),
	}
}

// Get returns the entry for key, if present.
func (t *BTree) Get(key []byte) (Entry, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	item, ok := t.t.Get(btreeItem{key: key})
	if !ok {
		return Entry{}, false
	}
	return item.entry, true
}

// Set stores entry as the newest location of key. Overwrites reuse the stored
// key slice; new keys are copied because the caller may reuse its buffer.
func (t *BTree) Set(key []byte, entry Entry) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if old, ok := t.t.Get(btreeItem{key: key}); ok {
		old.entry = entry
		t.t.ReplaceOrInsert(old)
		return
	}
	t.t.ReplaceOrInsert(btreeItem{key: append([]byte(nil), key...), entry: entry})
}

// Delete removes key from the index. It is a no-op when absent.
func (t *BTree) Delete(key []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.t.Delete(btreeItem{key: key})
}

// Range visits every entry in ascending key order until fn returns false.
func (t *BTree) Range(fn func(key string, entry Entry) bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	t.t.Ascend(func(item btreeItem) bool {
		return fn(string(item.key), item.entry)
	})
}

// Len returns the number of indexed keys.
func (t *BTree) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.t.Len()
}

// Sorted reports that Range yields keys in ascending order.
func (t *BTree) Sorted() bool { return true }
