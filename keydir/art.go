package keydir

import (
	"sort"
	"sync"
)

// ART is an adaptive radix tree keydir. Keys are ordered, so Range visits them
// in ascending order; path compression keeps the tree shallow for keys that
// share prefixes.
type ART struct {
	mu   sync.RWMutex
	root artNode
	size int
}

// NewART returns an empty adaptive radix tree index.
func NewART() *ART { return &ART{} }

type artNode interface{}

type artLeaf struct {
	key   string
	value Entry
}

// artInnerBase is shared by every inner node: the compressed path prefix and
// the optional leaf for a key that terminates exactly at this node.
type artInnerBase struct {
	prefix []byte
	term   *artLeaf
}

type artInner interface {
	artNode
	base() *artInnerBase
	child(b byte) artNode
	withChild(b byte, c artNode) artNode
	withoutChild(b byte) artNode
	count() int
}

type artNode4 struct {
	artInnerBase
	keys [4]byte
	kids [4]artNode
	n    int
}

type artNode16 struct {
	artInnerBase
	keys [16]byte
	kids [16]artNode
	n    int
}

type artNode48 struct {
	artInnerBase
	index [256]uint8 // slot+1; 0 means absent
	kids  [48]artNode
	n     int
}

type artNode256 struct {
	artInnerBase
	kids [256]artNode
	n    int
}

func (n *artNode4) base() *artInnerBase   { return &n.artInnerBase }
func (n *artNode16) base() *artInnerBase  { return &n.artInnerBase }
func (n *artNode48) base() *artInnerBase  { return &n.artInnerBase }
func (n *artNode256) base() *artInnerBase { return &n.artInnerBase }

func (n *artNode4) count() int   { return n.n }
func (n *artNode16) count() int  { return n.n }
func (n *artNode48) count() int  { return n.n }
func (n *artNode256) count() int { return n.n }

func (n *artNode4) child(b byte) artNode {
	for i := 0; i < n.n; i++ {
		if n.keys[i] == b {
			return n.kids[i]
		}
	}
	return nil
}

func (n *artNode4) withChild(b byte, c artNode) artNode {
	for i := 0; i < n.n; i++ {
		if n.keys[i] == b {
			n.kids[i] = c
			return n
		}
	}
	if n.n < len(n.keys) {
		n.keys[n.n] = b
		n.kids[n.n] = c
		n.n++
		return n
	}
	grown := &artNode16{artInnerBase: n.artInnerBase, n: n.n}
	for i := 0; i < n.n; i++ {
		grown.keys[i] = n.keys[i]
		grown.kids[i] = n.kids[i]
	}
	return grown.withChild(b, c)
}

func (n *artNode4) withoutChild(b byte) artNode {
	for i := 0; i < n.n; i++ {
		if n.keys[i] != b {
			continue
		}
		copy(n.keys[i:], n.keys[i+1:n.n])
		copy(n.kids[i:], n.kids[i+1:n.n])
		n.n--
		n.keys[n.n] = 0
		n.kids[n.n] = nil
		return n
	}
	return n
}

func (n *artNode16) child(b byte) artNode {
	for i := 0; i < n.n; i++ {
		if n.keys[i] == b {
			return n.kids[i]
		}
	}
	return nil
}

func (n *artNode16) withChild(b byte, c artNode) artNode {
	for i := 0; i < n.n; i++ {
		if n.keys[i] == b {
			n.kids[i] = c
			return n
		}
	}
	if n.n < len(n.keys) {
		n.keys[n.n] = b
		n.kids[n.n] = c
		n.n++
		return n
	}
	grown := &artNode48{artInnerBase: n.artInnerBase}
	for i := 0; i < n.n; i++ {
		grown.index[n.keys[i]] = uint8(i + 1)
		grown.kids[i] = n.kids[i]
	}
	grown.n = n.n
	return grown.withChild(b, c)
}

func (n *artNode16) withoutChild(b byte) artNode {
	for i := 0; i < n.n; i++ {
		if n.keys[i] != b {
			continue
		}
		copy(n.keys[i:], n.keys[i+1:n.n])
		copy(n.kids[i:], n.kids[i+1:n.n])
		n.n--
		n.keys[n.n] = 0
		n.kids[n.n] = nil
		if n.n > 3 {
			return n
		}
		shrunk := &artNode4{artInnerBase: n.artInnerBase, n: n.n}
		for i := 0; i < n.n; i++ {
			shrunk.keys[i] = n.keys[i]
			shrunk.kids[i] = n.kids[i]
		}
		return shrunk
	}
	return n
}

func (n *artNode48) child(b byte) artNode {
	if s := n.index[b]; s != 0 {
		return n.kids[s-1]
	}
	return nil
}

func (n *artNode48) withChild(b byte, c artNode) artNode {
	if s := n.index[b]; s != 0 {
		n.kids[s-1] = c
		return n
	}
	if n.n < len(n.kids) {
		n.kids[n.n] = c
		n.index[b] = uint8(n.n + 1)
		n.n++
		return n
	}
	grown := &artNode256{artInnerBase: n.artInnerBase, n: n.n}
	for i := 0; i < 256; i++ {
		if s := n.index[i]; s != 0 {
			grown.kids[i] = n.kids[s-1]
		}
	}
	return grown.withChild(b, c)
}

func (n *artNode48) withoutChild(b byte) artNode {
	s := n.index[b]
	if s == 0 {
		return n
	}
	n.kids[s-1] = nil
	n.index[b] = 0
	n.n--
	if n.n > 12 {
		return n
	}
	shrunk := &artNode16{artInnerBase: n.artInnerBase, n: n.n}
	slot := 0
	for i := 0; i < 256; i++ {
		if n.index[i] == 0 {
			continue
		}
		shrunk.keys[slot] = byte(i)
		shrunk.kids[slot] = n.kids[n.index[i]-1]
		slot++
	}
	return shrunk
}

func (n *artNode256) child(b byte) artNode { return n.kids[b] }

func (n *artNode256) withChild(b byte, c artNode) artNode {
	if n.kids[b] == nil {
		n.n++
	}
	n.kids[b] = c
	return n
}

func (n *artNode256) withoutChild(b byte) artNode {
	if n.kids[b] == nil {
		return n
	}
	n.kids[b] = nil
	n.n--
	if n.n > 36 {
		return n
	}
	shrunk := &artNode48{artInnerBase: n.artInnerBase, n: n.n}
	slot := 0
	for i := 0; i < 256; i++ {
		if n.kids[i] == nil {
			continue
		}
		shrunk.kids[slot] = n.kids[i]
		shrunk.index[i] = uint8(slot + 1)
		slot++
	}
	return shrunk
}

// Get returns the entry for key, if present.
func (t *ART) Get(key []byte) (Entry, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	n := t.root
	depth := 0
	for {
		switch node := n.(type) {
		case nil:
			return Entry{}, false
		case *artLeaf:
			if keyEquals(key, node.key) {
				return node.value, true
			}
			return Entry{}, false
		default:
			inner := n.(artInner)
			b := inner.base()
			if len(key)-depth < len(b.prefix) || !hasPrefix(key[depth:], b.prefix) {
				return Entry{}, false
			}
			depth += len(b.prefix)
			if depth == len(key) {
				if b.term != nil {
					return b.term.value, true
				}
				return Entry{}, false
			}
			n = inner.child(key[depth])
			depth++
		}
	}
}

// Set stores entry as the newest location of key.
func (t *ART) Set(key []byte, entry Entry) {
	s := string(key)
	t.mu.Lock()
	defer t.mu.Unlock()

	var replaced bool
	t.root, replaced = artInsert(t.root, s, 0, entry)
	if !replaced {
		t.size++
	}
}

// Delete removes key from the index. It is a no-op when absent.
func (t *ART) Delete(key []byte) {
	s := string(key)
	t.mu.Lock()
	defer t.mu.Unlock()

	var deleted bool
	t.root, deleted = artDelete(t.root, s, 0)
	if deleted {
		t.size--
	}
}

// Range visits every entry in ascending key order until fn returns false.
func (t *ART) Range(fn func(key string, entry Entry) bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	artRange(t.root, fn)
}

// Sorted reports that Range yields keys in ascending order.
func (t *ART) Sorted() bool { return true }

// Len returns the number of indexed keys.
func (t *ART) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.size
}

func artInsert(n artNode, key string, depth int, e Entry) (artNode, bool) {
	switch node := n.(type) {
	case nil:
		return &artLeaf{key: key, value: e}, false
	case *artLeaf:
		if node.key == key {
			node.value = e
			return node, true
		}
		at := depth + commonPrefixLen(node.key[depth:], key[depth:])
		inner := &artNode4{}
		inner.prefix = []byte(node.key[depth:at])
		if at == len(node.key) {
			inner.term = node
		} else {
			inner = inner.withChild(node.key[at], node).(*artNode4)
		}
		if at == len(key) {
			inner.term = &artLeaf{key: key, value: e}
		} else {
			inner = inner.withChild(key[at], &artLeaf{key: key, value: e}).(*artNode4)
		}
		return inner, false
	default:
		inner := n.(artInner)
		b := inner.base()
		cp := commonPrefixLenBytes(b.prefix, key[depth:])
		if cp < len(b.prefix) {
			split := &artNode4{}
			split.prefix = append([]byte(nil), b.prefix[:cp]...)
			edge := b.prefix[cp]
			b.prefix = append([]byte(nil), b.prefix[cp+1:]...)
			split = split.withChild(edge, n).(*artNode4)
			at := depth + cp
			if at == len(key) {
				split.term = &artLeaf{key: key, value: e}
			} else {
				split = split.withChild(key[at], &artLeaf{key: key, value: e}).(*artNode4)
			}
			return split, false
		}

		depth += cp
		if depth == len(key) {
			if b.term != nil {
				b.term.value = e
				return n, true
			}
			b.term = &artLeaf{key: key, value: e}
			return n, false
		}
		ch := key[depth]
		if c := inner.child(ch); c != nil {
			nc, replaced := artInsert(c, key, depth+1, e)
			return inner.withChild(ch, nc), replaced
		}
		return inner.withChild(ch, &artLeaf{key: key, value: e}), false
	}
}

func artDelete(n artNode, key string, depth int) (artNode, bool) {
	switch n.(type) {
	case nil:
		return nil, false
	case *artLeaf:
		leaf := n.(*artLeaf)
		if leaf.key == key {
			return nil, true
		}
		return leaf, false
	default:
		inner := n.(artInner)
		b := inner.base()
		if !hasPrefixString(key[depth:], b.prefix) {
			return n, false
		}
		depth += len(b.prefix)
		if depth == len(key) {
			if b.term == nil || b.term.key != key {
				return n, false
			}
			b.term = nil
			return artPrune(inner), true
		}
		ch := key[depth]
		c := inner.child(ch)
		if c == nil {
			return n, false
		}
		nc, ok := artDelete(c, key, depth+1)
		if !ok {
			return n, false
		}
		if nc == nil {
			return artPrune(inner.withoutChild(ch)), true
		}
		return artPrune(inner.withChild(ch, nc)), true
	}
}

// artPrune drops an inner node that no longer carries a key or children, and
// merges a single remaining child into its parent edge.
func artPrune(n artNode) artNode {
	inner, ok := n.(artInner)
	if !ok {
		return n
	}
	b := inner.base()
	if b.term != nil {
		return n
	}
	switch inner.count() {
	case 0:
		return nil
	case 1:
	default:
		return n
	}

	edge, child := artSingleChild(inner)
	if _, ok := child.(*artLeaf); ok {
		return child
	}
	childInner := child.(artInner)
	merged := make([]byte, 0, len(b.prefix)+1+len(childInner.base().prefix))
	merged = append(merged, b.prefix...)
	merged = append(merged, edge)
	merged = append(merged, childInner.base().prefix...)
	childInner.base().prefix = merged
	return child
}

func artSingleChild(n artInner) (byte, artNode) {
	switch node := n.(type) {
	case *artNode4:
		return node.keys[0], node.kids[0]
	case *artNode16:
		return node.keys[0], node.kids[0]
	case *artNode48:
		for i := 0; i < 256; i++ {
			if node.index[i] != 0 {
				return byte(i), node.kids[node.index[i]-1]
			}
		}
	case *artNode256:
		for i := 0; i < 256; i++ {
			if node.kids[i] != nil {
				return byte(i), node.kids[i]
			}
		}
	}
	return 0, nil
}

func artCount(n artNode) int {
	switch n.(type) {
	case nil:
		return 0
	case *artLeaf:
		return 1
	default:
		inner := n.(artInner)
		total := inner.count()
		if inner.base().term != nil {
			total++
		}
		forEachArtChild(inner, func(_ byte, c artNode) bool {
			total += artCount(c)
			return true
		})
		return total
	}
}

func artRange(n artNode, fn func(string, Entry) bool) bool {
	switch n.(type) {
	case nil:
		return true
	case *artLeaf:
		leaf := n.(*artLeaf)
		return fn(leaf.key, leaf.value)
	default:
		inner := n.(artInner)
		if b := inner.base(); b.term != nil {
			if !fn(b.term.key, b.term.value) {
				return false
			}
		}
		var ok = true
		forEachArtChild(inner, func(_ byte, c artNode) bool {
			ok = artRange(c, fn)
			return ok
		})
		return ok
	}
}

// forEachArtChild visits children in ascending byte order.
func forEachArtChild(n artInner, fn func(byte, artNode) bool) bool {
	switch node := n.(type) {
	case *artNode4:
		type pair struct {
			b byte
			c artNode
		}
		pairs := make([]pair, 0, node.n)
		for i := 0; i < node.n; i++ {
			pairs = append(pairs, pair{node.keys[i], node.kids[i]})
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i].b < pairs[j].b })
		for _, p := range pairs {
			if !fn(p.b, p.c) {
				return false
			}
		}
		return true
	case *artNode16:
		type pair struct {
			b byte
			c artNode
		}
		pairs := make([]pair, 0, node.n)
		for i := 0; i < node.n; i++ {
			pairs = append(pairs, pair{node.keys[i], node.kids[i]})
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i].b < pairs[j].b })
		for _, p := range pairs {
			if !fn(p.b, p.c) {
				return false
			}
		}
		return true
	case *artNode48:
		for i := 0; i < 256; i++ {
			if node.index[i] == 0 {
				continue
			}
			if !fn(byte(i), node.kids[node.index[i]-1]) {
				return false
			}
		}
		return true
	case *artNode256:
		for i := 0; i < 256; i++ {
			if node.kids[i] == nil {
				continue
			}
			if !fn(byte(i), node.kids[i]) {
				return false
			}
		}
		return true
	}
	return true
}

func hasPrefix(key, prefix []byte) bool {
	if len(key) < len(prefix) {
		return false
	}
	for i := range prefix {
		if key[i] != prefix[i] {
			return false
		}
	}
	return true
}

func hasPrefixString(key string, prefix []byte) bool {
	if len(key) < len(prefix) {
		return false
	}
	for i := range prefix {
		if key[i] != prefix[i] {
			return false
		}
	}
	return true
}

func commonPrefixLenBytes(prefix []byte, s string) int {
	n := len(prefix)
	if len(s) < n {
		n = len(s)
	}
	i := 0
	for i < n && prefix[i] == s[i] {
		i++
	}
	return i
}
