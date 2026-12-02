// Package keydir holds the in-memory index of a bitcask database: a mapping
// from every live key to the newest on-disk location of its value.
//
// Three implementations are provided. They all satisfy Index and can be
// swapped through Options.Index:
//
//   - ShardedIndex: a sharded hash map, the default. Constant-time lookups,
//     lowest per-key overhead, unordered iteration.
//   - ART: an adaptive radix tree. Ordered iteration, prefix-friendly, higher
//     per-key overhead.
//   - BTree: a B-tree. Ordered iteration and binary search per node.
package keydir

// DefaultShardCount is the number of shards used by NewShardedIndex when the
// caller does not pick a count.
const DefaultShardCount = 16

// Entry describes where the newest value of a key lives on disk.
//
// Entries are opaque position handles owned by the database; implementations
// must store and return them unchanged.
type Entry struct {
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
	Get(key []byte) (Entry, bool)
	// Set stores entry as the newest location of key. The key is copied.
	Set(key []byte, entry Entry)
	// Delete removes key from the index. It is a no-op when absent.
	// The key slice is only read during the call.
	Delete(key []byte)
	// Range visits every entry until fn returns false. The order is
	// implementation defined; the ordered implementations visit keys in
	// ascending order.
	Range(fn func(key string, entry Entry) bool)
	// Len returns the number of indexed keys.
	Len() int
}

// SortedIndex is implemented by indexes whose Range visits keys in ascending
// order. The engine uses it to skip sorting the iterator snapshot.
type SortedIndex interface {
	Index
	// Sorted reports whether Range yields keys in ascending order.
	Sorted() bool
}

// keyEquals reports whether key and s hold the same bytes without converting
// key to a string (which would allocate on the read path).
func keyEquals(key []byte, s string) bool {
	if len(key) != len(s) {
		return false
	}
	for i := 0; i < len(key); i++ {
		if key[i] != s[i] {
			return false
		}
	}
	return true
}

// commonPrefixLen returns the length of the longest common prefix of a and b.
func commonPrefixLen(a, b string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}
