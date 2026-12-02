package keydir

import (
	"sync"

	art "github.com/plar/go-adaptive-radix-tree"
)

// ART is an ordered keydir backed by the adaptive radix tree from
// github.com/plar/go-adaptive-radix-tree. Range visits keys in ascending
// order.
type ART struct {
	mu sync.RWMutex
	t  art.Tree
}

var _ SortedIndex = (*ART)(nil)

// NewART returns an empty adaptive radix tree index.
func NewART() *ART {
	return &ART{t: art.New()}
}

// Get returns the entry for key, if present.
func (t *ART) Get(key []byte) (Entry, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	v, ok := t.t.Search(art.Key(key))
	if !ok {
		return Entry{}, false
	}
	e, ok := v.(Entry)
	return e, ok
}

// Set stores entry as the newest location of key. The key is copied because
// the caller may reuse its buffer.
func (t *ART) Set(key []byte, entry Entry) {
	owned := art.Key(append([]byte(nil), key...))

	t.mu.Lock()
	defer t.mu.Unlock()
	t.t.Insert(owned, entry)
}

// Delete removes key from the index. It is a no-op when absent.
func (t *ART) Delete(key []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.t.Delete(art.Key(key))
}

// Range visits every entry in ascending key order until fn returns false.
func (t *ART) Range(fn func(key string, entry Entry) bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	t.t.ForEach(func(node art.Node) bool {
		return fn(string(node.Key()), node.Value().(Entry))
	}, art.TraverseLeaf)
}

// Len returns the number of indexed keys.
func (t *ART) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.t.Size()
}

// Sorted reports that Range yields keys in ascending order.
func (t *ART) Sorted() bool { return true }
