package keydir

import "sync"

// B-tree sizing: every node except the root holds between btreeMinKeys and
// btreeMaxKeys keys, i.e. this is a B-tree of minimum degree 16.
const (
	btreeMaxKeys = 2*16 - 1
	btreeMinKeys = 16 - 1
)

// BTree is an ordered keydir backed by a B-tree. Lookups binary-search each
// node; Range visits keys in ascending order.
type BTree struct {
	mu   sync.RWMutex
	root *btreeNode
	size int
}

// NewBTree returns an empty B-tree index.
func NewBTree() *BTree { return &BTree{} }

type btreeNode struct {
	keys   []string
	values []Entry
	kids   []*btreeNode // nil on leaves, otherwise len(keys)+1
}

// Get returns the entry for key, if present.
func (t *BTree) Get(key []byte) (Entry, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	n := t.root
	for n != nil {
		i := n.searchBytes(key)
		if i < len(n.keys) && keyEquals(key, n.keys[i]) {
			return n.values[i], true
		}
		if n.kids == nil {
			return Entry{}, false
		}
		n = n.kids[i]
	}
	return Entry{}, false
}

// Set stores entry as the newest location of key.
func (t *BTree) Set(key []byte, entry Entry) {
	s := string(key)
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.root == nil {
		t.root = &btreeNode{}
	}
	if len(t.root.keys) >= btreeMaxKeys {
		old := t.root
		t.root = &btreeNode{kids: []*btreeNode{old}}
		t.splitChild(t.root, 0)
	}
	if !t.insertNonFull(t.root, s, entry) {
		t.size++
	}
}

// Delete removes key from the index. It is a no-op when absent.
func (t *BTree) Delete(key []byte) {
	s := string(key)
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.root == nil || !t.delete(t.root, s) {
		return
	}
	t.size--
	if len(t.root.keys) == 0 {
		if t.root.kids != nil {
			t.root = t.root.kids[0]
		} else {
			t.root = nil
		}
	}
}

// Range visits every entry in ascending key order until fn returns false.
func (t *BTree) Range(fn func(key string, entry Entry) bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.root != nil {
		t.root.walk(fn)
	}
}

// Sorted reports that Range yields keys in ascending order.
func (t *BTree) Sorted() bool { return true }

// Len returns the number of indexed keys.
func (t *BTree) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.size
}

func (n *btreeNode) walk(fn func(string, Entry) bool) bool {
	for i := range n.keys {
		if n.kids != nil && !n.kids[i].walk(fn) {
			return false
		}
		if !fn(n.keys[i], n.values[i]) {
			return false
		}
	}
	if n.kids != nil {
		return n.kids[len(n.keys)].walk(fn)
	}
	return true
}

func (n *btreeNode) searchString(key string) int {
	lo, hi := 0, len(n.keys)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if n.keys[mid] < key {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func (n *btreeNode) searchBytes(key []byte) int {
	lo, hi := 0, len(n.keys)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if compareBytesString(key, n.keys[mid]) > 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func compareBytesString(b []byte, s string) int {
	n := len(b)
	if len(s) < n {
		n = len(s)
	}
	for i := 0; i < n; i++ {
		if b[i] != s[i] {
			if b[i] < s[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(b) < len(s):
		return -1
	case len(b) > len(s):
		return 1
	default:
		return 0
	}
}

// splitChild moves the median of the full child at idx up into n and splits the
// remainder into two half-full children.
func (t *BTree) splitChild(n *btreeNode, idx int) {
	full := n.kids[idx]
	mid := btreeMinKeys
	medianKey, medianVal := full.keys[mid], full.values[mid]

	right := &btreeNode{
		keys:   append([]string(nil), full.keys[mid+1:]...),
		values: append([]Entry(nil), full.values[mid+1:]...),
	}
	full.keys = full.keys[:mid]
	full.values = full.values[:mid]
	if full.kids != nil {
		right.kids = append([]*btreeNode(nil), full.kids[mid+1:]...)
		full.kids = full.kids[:mid+1]
	}

	n.keys = append(n.keys, "")
	copy(n.keys[idx+1:], n.keys[idx:])
	n.keys[idx] = medianKey
	n.values = append(n.values, Entry{})
	copy(n.values[idx+1:], n.values[idx:])
	n.values[idx] = medianVal

	n.kids = append(n.kids, nil)
	copy(n.kids[idx+2:], n.kids[idx+1:])
	n.kids[idx+1] = right
}

func (t *BTree) insertNonFull(n *btreeNode, key string, entry Entry) bool {
	i := n.searchString(key)
	if i < len(n.keys) && n.keys[i] == key {
		n.values[i] = entry
		return true
	}
	if n.kids == nil {
		n.keys = append(n.keys, "")
		copy(n.keys[i+1:], n.keys[i:])
		n.keys[i] = key
		n.values = append(n.values, Entry{})
		copy(n.values[i+1:], n.values[i:])
		n.values[i] = entry
		return false
	}
	if len(n.kids[i].keys) >= btreeMaxKeys {
		t.splitChild(n, i)
		// The median moved up: the key may now live in this node.
		if key == n.keys[i] {
			n.values[i] = entry
			return true
		}
		if key > n.keys[i] {
			i++
		}
	}
	return t.insertNonFull(n.kids[i], key, entry)
}

func (t *BTree) delete(n *btreeNode, key string) bool {
	i := n.searchString(key)
	if i < len(n.keys) && n.keys[i] == key {
		if n.kids == nil {
			n.removeKey(i)
			return true
		}
		// Replace the entry with its in-order predecessor, which lives in a
		// leaf, then delete that key from the subtree.
		pk, pv := t.maxEntry(n.kids[i])
		n.keys[i], n.values[i] = pk, pv
		t.delete(n.kids[i], pk)
		t.fixChild(n, i)
		return true
	}
	if n.kids == nil {
		return false
	}
	if !t.delete(n.kids[i], key) {
		return false
	}
	t.fixChild(n, i)
	return true
}

func (t *BTree) maxEntry(n *btreeNode) (string, Entry) {
	for n.kids != nil {
		n = n.kids[len(n.kids)-1]
	}
	last := len(n.keys) - 1
	return n.keys[last], n.values[last]
}

// fixChild restores the minimum-key invariant of n.kids[idx] by borrowing from
// a sibling or merging with one.
func (t *BTree) fixChild(n *btreeNode, idx int) {
	if len(n.kids[idx].keys) >= btreeMinKeys {
		return
	}
	if idx > 0 && len(n.kids[idx-1].keys) > btreeMinKeys {
		t.borrowLeft(n, idx)
		return
	}
	if idx+1 < len(n.kids) && len(n.kids[idx+1].keys) > btreeMinKeys {
		t.borrowRight(n, idx)
		return
	}
	if idx > 0 {
		t.merge(n, idx-1)
	} else {
		t.merge(n, idx)
	}
}

func (t *BTree) borrowLeft(n *btreeNode, idx int) {
	child, left := n.kids[idx], n.kids[idx-1]

	child.keys = append(child.keys, "")
	copy(child.keys[1:], child.keys)
	child.keys[0] = n.keys[idx-1]
	child.values = append(child.values, Entry{})
	copy(child.values[1:], child.values)
	child.values[0] = n.values[idx-1]

	last := len(left.keys) - 1
	n.keys[idx-1] = left.keys[last]
	n.values[idx-1] = left.values[last]
	left.keys = left.keys[:last]
	left.values = left.values[:last]

	if child.kids != nil {
		child.kids = append(child.kids, nil)
		copy(child.kids[1:], child.kids)
		child.kids[0] = left.kids[len(left.kids)-1]
		left.kids = left.kids[:len(left.kids)-1]
	}
}

func (t *BTree) borrowRight(n *btreeNode, idx int) {
	child, right := n.kids[idx], n.kids[idx+1]

	child.keys = append(child.keys, n.keys[idx])
	child.values = append(child.values, n.values[idx])
	n.keys[idx] = right.keys[0]
	n.values[idx] = right.values[0]
	right.keys = right.keys[1:]
	right.values = right.values[1:]

	if child.kids != nil {
		child.kids = append(child.kids, right.kids[0])
		right.kids = right.kids[1:]
	}
}

func (t *BTree) merge(n *btreeNode, idx int) {
	left, right := n.kids[idx], n.kids[idx+1]

	left.keys = append(left.keys, n.keys[idx])
	left.keys = append(left.keys, right.keys...)
	left.values = append(left.values, n.values[idx])
	left.values = append(left.values, right.values...)
	if left.kids != nil {
		left.kids = append(left.kids, right.kids...)
	}
	n.removeKey(idx)
}

func (n *btreeNode) removeKey(i int) {
	n.keys = append(n.keys[:i], n.keys[i+1:]...)
	n.values = append(n.values[:i], n.values[i+1:]...)
	if n.kids != nil {
		n.kids = append(n.kids[:i+1], n.kids[i+2:]...)
	}
}
