package keydir

import (
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"testing"
	"time"
)

type indexFactory struct {
	name string
	new  func() Index
}

func factories() []indexFactory {
	return []indexFactory{
		{name: "sharded", new: func() Index { return NewShardedIndex(8) }},
		{name: "ART", new: func() Index { return NewART() }},
		{name: "BTree", new: func() Index { return NewBTree() }},
	}
}

func entry(fileID uint32, pos int64) Entry {
	return Entry{FileID: fileID, ValueSize: 3, ValuePos: pos, Timestamp: 1}
}

func TestIndexBasicOps(t *testing.T) {
	for _, f := range factories() {
		t.Run(f.name, func(t *testing.T) {
			ix := f.new()
			if ix.Len() != 0 {
				t.Fatalf("empty Len = %d", ix.Len())
			}
			if _, ok := ix.Get([]byte("missing")); ok {
				t.Fatal("Get on empty index should miss")
			}

			ix.Set([]byte("alpha"), entry(7, 42))
			got, ok := ix.Get([]byte("alpha"))
			if !ok || got != entry(7, 42) {
				t.Fatalf("Get = %+v, %v", got, ok)
			}
			if ix.Len() != 1 {
				t.Fatalf("Len = %d, want 1", ix.Len())
			}

			ix.Set([]byte("alpha"), entry(8, 100))
			if got, _ := ix.Get([]byte("alpha")); got.FileID != 8 || got.ValuePos != 100 {
				t.Fatalf("overwrite = %+v", got)
			}
			if ix.Len() != 1 {
				t.Fatalf("Len after overwrite = %d, want 1", ix.Len())
			}

			ix.Delete([]byte("alpha"))
			if _, ok := ix.Get([]byte("alpha")); ok {
				t.Fatal("deleted key still present")
			}
			ix.Delete([]byte("alpha")) // no-op
			ix.Delete([]byte("never")) // no-op
			if ix.Len() != 0 {
				t.Fatalf("Len after delete = %d", ix.Len())
			}
		})
	}
}

func TestIndexSetCopiesKey(t *testing.T) {
	for _, f := range factories() {
		t.Run(f.name, func(t *testing.T) {
			ix := f.new()
			buf := []byte("mutable-key")
			ix.Set(buf, entry(1, 1))
			copy(buf, []byte("XXXXXXX-key"))

			if _, ok := ix.Get([]byte("mutable-key")); !ok {
				t.Fatal("index aliased the caller's key buffer")
			}
			ix.Range(func(key string, _ Entry) bool {
				if key != "mutable-key" {
					t.Fatalf("Range key = %q", key)
				}
				return false
			})
		})
	}
}

func TestIndexRangeExcludesWriters(t *testing.T) {
	for _, f := range factories() {
		t.Run(f.name, func(t *testing.T) {
			ix := f.new()
			ix.Set([]byte("a"), entry(1, 1))

			entered := make(chan struct{})
			release := make(chan struct{})
			rangeDone := make(chan struct{})
			go func() {
				defer close(rangeDone)
				ix.Range(func(string, Entry) bool {
					close(entered)
					<-release
					return false
				})
			}()

			<-entered
			setDone := make(chan struct{})
			go func() {
				defer close(setDone)
				ix.Set([]byte("b"), entry(2, 2))
			}()

			select {
			case <-setDone:
				t.Fatal("Set completed while Range held the snapshot")
			case <-time.After(100 * time.Millisecond):
			}

			close(release)
			<-rangeDone
			select {
			case <-setDone:
			case <-time.After(2 * time.Second):
				t.Fatal("Set did not complete after Range released the snapshot")
			}
		})
	}
}

func TestIndexConcurrentAccess(t *testing.T) {
	for _, f := range factories() {
		t.Run(f.name, func(t *testing.T) {
			ix := f.new()
			const goroutines = 8
			const iters = 300

			var wg sync.WaitGroup
			for g := 0; g < goroutines; g++ {
				wg.Add(1)
				go func(g int) {
					defer wg.Done()
					key := []byte(fmt.Sprintf("key-%d", g))
					for i := 0; i < iters; i++ {
						ix.Set(key, entry(uint32(i), int64(i)))
						if _, ok := ix.Get(key); !ok {
							t.Errorf("Get(%q) missed after Set", key)
							return
						}
						if i%3 == 0 {
							ix.Delete(key)
						}
						if i%25 == 0 {
							ix.Range(func(string, Entry) bool { return true })
						}
					}
				}(g)
			}
			wg.Wait()
		})
	}
}

// randomKeys produces keys that exercise shared prefixes, long keys and
// non-prefix branches.
func randomKeys(rng *rand.Rand, n int) []string {
	keys := make([]string, 0, n)
	for len(keys) < n {
		switch rng.Intn(3) {
		case 0:
			keys = append(keys, fmt.Sprintf("user:%06d:profile", rng.Intn(100000)))
		case 1:
			keys = append(keys, fmt.Sprintf("k%d", rng.Intn(50)))
		default:
			b := make([]byte, 1+rng.Intn(20))
			for i := range b {
				b[i] = byte('a' + rng.Intn(6))
			}
			keys = append(keys, string(b))
		}
	}
	return keys
}

func TestIndexRandomizedAgainstMap(t *testing.T) {
	for _, f := range factories() {
		t.Run(f.name, func(t *testing.T) {
			ix := f.new()
			ref := make(map[string]Entry)
			rng := rand.New(rand.NewSource(7))
			keys := randomKeys(rng, 300)

			for i := 0; i < 8000; i++ {
				k := keys[rng.Intn(len(keys))]
				if rng.Intn(100) < 45 {
					ix.Delete([]byte(k))
					delete(ref, k)
				} else {
					e := entry(uint32(rng.Intn(1000)), int64(rng.Intn(1<<20)))
					ix.Set([]byte(k), e)
					ref[k] = e
				}

				if ix.Len() != len(ref) {
					t.Fatalf("step %d: Len = %d, want %d (key %q)", i, ix.Len(), len(ref), k)
				}
			}

			for k, want := range ref {
				got, ok := ix.Get([]byte(k))
				if !ok || got != want {
					t.Fatalf("Get(%q) = %+v, %v; want %+v", k, got, ok, want)
				}
			}
			for _, k := range keys {
				_, inRef := ref[k]
				_, inIx := ix.Get([]byte(k))
				if inRef != inIx {
					t.Fatalf("presence mismatch for %q: ref=%v index=%v", k, inRef, inIx)
				}
			}

			seen := make(map[string]Entry, len(ref))
			ix.Range(func(key string, e Entry) bool {
				seen[key] = e
				return true
			})
			if len(seen) != len(ref) {
				t.Fatalf("Range visited %d keys, want %d", len(seen), len(ref))
			}
			for k, want := range ref {
				if got, ok := seen[k]; !ok || got != want {
					t.Fatalf("Range entry for %q = %+v, %v; want %+v", k, got, ok, want)
				}
			}
		})
	}
}

func TestIndexRangeOrder(t *testing.T) {
	ordered := map[string]bool{"ART": true, "BTree": true}
	for _, f := range factories() {
		t.Run(f.name, func(t *testing.T) {
			ix := f.new()
			rng := rand.New(rand.NewSource(11))
			keys := randomKeys(rng, 200)
			for _, k := range keys {
				ix.Set([]byte(k), entry(1, 1))
			}

			var got []string
			ix.Range(func(key string, _ Entry) bool {
				got = append(got, key)
				return true
			})
			if ordered[f.name] {
				if !sort.StringsAreSorted(got) {
					t.Fatal("Range is not in ascending key order")
				}
				uniq := make(map[string]struct{}, len(keys))
				for _, k := range keys {
					uniq[k] = struct{}{}
				}
				want := make([]string, 0, len(uniq))
				for k := range uniq {
					want = append(want, k)
				}
				sort.Strings(want)
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("Range keys = %v, want %v", got, want)
				}
			}
		})
	}
}

func TestARTDeepPrefixes(t *testing.T) {
	ix := NewART()
	keys := []string{
		"a", "ab", "abc", "abcd", "abce", "abd",
		"b", "ba", "bb",
		"long-shared-prefix-key-a", "long-shared-prefix-key-b",
		"long-shared-prefix-key-a0", "long-shared-prefix-key-a1",
	}
	for i, k := range keys {
		ix.Set([]byte(k), entry(uint32(i), int64(i)))
	}
	for i, k := range keys {
		got, ok := ix.Get([]byte(k))
		if !ok || got.FileID != uint32(i) {
			t.Fatalf("Get(%q) = %+v, %v", k, got, ok)
		}
	}

	// Deleting the interior keys must collapse the tree without losing keys.
	for _, k := range keys {
		ix.Delete([]byte(k))
	}
	if ix.Len() != 0 {
		t.Fatalf("Len after deleting everything = %d", ix.Len())
	}
	if ix.root != nil && artCount(ix.root) != 0 {
		t.Fatalf("tree still holds %d leaves", artCount(ix.root))
	}

	// The tree must stay usable after collapsing to empty.
	ix.Set([]byte("again"), entry(9, 9))
	if got, ok := ix.Get([]byte("again")); !ok || got.FileID != 9 {
		t.Fatalf("Get after re-insert = %+v, %v", got, ok)
	}
}

func TestBTreeInvariants(t *testing.T) {
	ix := NewBTree()
	rng := rand.New(rand.NewSource(3))
	keys := randomKeys(rng, 400)

	for i := 0; i < 6000; i++ {
		k := keys[rng.Intn(len(keys))]
		if rng.Intn(100) < 40 {
			ix.Delete([]byte(k))
		} else {
			ix.Set([]byte(k), entry(uint32(i), int64(i)))
		}
		if !checkBTreeInvariants(ix.root, true) {
			t.Fatalf("invariant broken after step %d (key %q)", i, k)
		}
	}
}

func checkBTreeInvariants(n *btreeNode, root bool) bool {
	if n == nil {
		return true
	}
	if !root {
		if len(n.keys) < btreeMinKeys || len(n.keys) > btreeMaxKeys {
			return false
		}
	}
	if n.kids == nil {
		return true
	}
	if len(n.kids) != len(n.keys)+1 {
		return false
	}
	for i := 1; i < len(n.keys); i++ {
		if n.keys[i-1] >= n.keys[i] {
			return false
		}
	}
	for i := range n.kids {
		if !checkBTreeInvariants(n.kids[i], false) {
			return false
		}
	}
	return true
}
