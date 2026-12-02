package bitcask

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestShardedIndexBasicOps(t *testing.T) {
	ix := NewShardedIndex(4)
	if got := ix.Len(); got != 0 {
		t.Fatalf("empty Len = %d", got)
	}
	if _, ok := ix.Get([]byte("missing")); ok {
		t.Fatal("Get on empty index should miss")
	}

	entry := IndexEntry{FileID: 7, ValueSize: 3, ValuePos: 42, Timestamp: 9}
	ix.Set([]byte("alpha"), entry)
	got, ok := ix.Get([]byte("alpha"))
	if !ok || got != entry {
		t.Fatalf("Get = %+v, %v; want %+v", got, ok, entry)
	}
	if ix.Len() != 1 {
		t.Fatalf("Len = %d, want 1", ix.Len())
	}

	ix.Set([]byte("alpha"), IndexEntry{FileID: 8})
	if got, _ := ix.Get([]byte("alpha")); got.FileID != 8 {
		t.Fatalf("overwrite FileID = %d, want 8", got.FileID)
	}

	ix.Delete([]byte("alpha"))
	if _, ok := ix.Get([]byte("alpha")); ok {
		t.Fatal("deleted key still present")
	}
	ix.Delete([]byte("alpha")) // deleting a missing key is a no-op
	if ix.Len() != 0 {
		t.Fatalf("Len after delete = %d", ix.Len())
	}
}

func TestShardedIndexRoundUpShardCount(t *testing.T) {
	cases := map[int]int{0: DefaultShardCount, -3: DefaultShardCount, 1: 1, 3: 4, 16: 16, 17: 32, 5000: 1 << 10}
	for in, want := range cases {
		ix := NewShardedIndex(in)
		if len(ix.shards) != want {
			t.Errorf("NewShardedIndex(%d) shards = %d, want %d", in, len(ix.shards), want)
		}
	}
}

func TestShardedIndexDistributesKeys(t *testing.T) {
	const shards = 16
	ix := NewShardedIndex(shards)
	for i := 0; i < 1000; i++ {
		ix.Set([]byte(fmt.Sprintf("key-%04d", i)), IndexEntry{FileID: uint32(i)})
	}

	nonEmpty := 0
	for i := range ix.shards {
		ix.shards[i].mu.RLock()
		if len(ix.shards[i].m) > 0 {
			nonEmpty++
		}
		ix.shards[i].mu.RUnlock()
	}
	if nonEmpty != shards {
		t.Fatalf("non-empty shards = %d, want %d (hashing is broken)", nonEmpty, shards)
	}
}

func TestShardedIndexRangeSnapshot(t *testing.T) {
	ix := NewShardedIndex(4)
	ix.Set([]byte("a"), IndexEntry{FileID: 1})
	ix.Set([]byte("b"), IndexEntry{FileID: 2})

	var seen []string
	ix.Range(func(key string, entry IndexEntry) bool {
		seen = append(seen, key)
		return true
	})
	if len(seen) != 2 {
		t.Fatalf("Range visited %d keys, want 2", len(seen))
	}

	// Early exit must stop the walk.
	count := 0
	ix.Range(func(string, IndexEntry) bool {
		count++
		return false
	})
	if count != 1 {
		t.Fatalf("Range visited %d keys after early exit, want 1", count)
	}
}

func TestShardedIndexRangeExcludesWriters(t *testing.T) {
	ix := NewShardedIndex(4)
	ix.Set([]byte("a"), IndexEntry{})

	entered := make(chan struct{})
	release := make(chan struct{})
	rangeDone := make(chan struct{})
	go func() {
		defer close(rangeDone)
		ix.Range(func(string, IndexEntry) bool {
			close(entered)
			<-release
			return false
		})
	}()

	<-entered
	setDone := make(chan struct{})
	go func() {
		defer close(setDone)
		ix.Set([]byte("b"), IndexEntry{})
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
		t.Fatal("Set did not complete after Range released the shards")
	}
	if _, ok := ix.Get([]byte("b")); !ok {
		t.Fatal("Set lost after Range finished")
	}
}

func TestShardedIndexConcurrentAccess(t *testing.T) {
	ix := NewShardedIndex(8)
	const goroutines = 8
	const iters = 500

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			key := fmt.Sprintf("key-%d", g)
			for i := 0; i < iters; i++ {
				ix.Set([]byte(key), IndexEntry{FileID: uint32(i)})
				if _, ok := ix.Get([]byte(key)); !ok {
					t.Errorf("Get(%q) missed after Set", key)
					return
				}
				if i%3 == 0 {
					ix.Delete([]byte(key))
				}
				if i%50 == 0 {
					n := 0
					ix.Range(func(string, IndexEntry) bool {
						n++
						return true
					})
					if n < 0 {
						t.Error("unreachable")
					}
				}
			}
		}(g)
	}
	wg.Wait()
	if got := ix.Len(); got < 0 {
		t.Fatalf("Len = %d", got)
	}
}

func TestShardedIndexSetCopiesKey(t *testing.T) {
	ix := NewShardedIndex(4)
	buf := []byte("mutable-key")
	ix.Set(buf, IndexEntry{FileID: 1})

	copy(buf, []byte("XXXXXXX-key"))
	if _, ok := ix.Get([]byte("mutable-key")); !ok {
		t.Fatal("index aliased the caller's key buffer")
	}
	ix.Range(func(key string, _ IndexEntry) bool {
		if key != "mutable-key" {
			t.Fatalf("Range key = %q, want the original", key)
		}
		return false
	})
}
