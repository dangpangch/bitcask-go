package keydir

import (
	"fmt"
	"testing"
)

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
		ix.Set([]byte(fmt.Sprintf("key-%04d", i)), Entry{FileID: uint32(i)})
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
