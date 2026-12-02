package bitcask

import "fmt"

const (
	// DefaultDataFileSize is the default maximum size of a single data file.
	DefaultDataFileSize int64 = 256 * 1024 * 1024
	// DefaultFdCacheSize is the default number of data file handles kept open for reads.
	DefaultFdCacheSize = 128
)

// Options configures a DB instance.
type Options struct {
	// DirPath is the directory holding the database files. It is required.
	DirPath string
	// DataFileSize is the threshold at which the active data file is rotated.
	// Records larger than this still fit in a fresh data file.
	DataFileSize int64
	// SyncWrites fsyncs the active data file before a write becomes visible.
	SyncWrites bool
	// FdCacheSize bounds the number of data file handles kept open for reads.
	FdCacheSize int
	// Index supplies the keydir implementation. When nil, Open uses a
	// ShardedIndex with DefaultShardCount shards. A supplied Index is owned by
	// the DB: do not share one instance between concurrently open databases.
	Index Index
}

// DefaultOptions returns Options with all defaults filled in except DirPath.
func DefaultOptions() Options {
	return Options{
		DataFileSize: DefaultDataFileSize,
		SyncWrites:   false,
		FdCacheSize:  DefaultFdCacheSize,
	}
}

func (o Options) normalize() (Options, error) {
	if o.DirPath == "" {
		return o, ErrDirPathEmpty
	}
	if o.DataFileSize == 0 {
		o.DataFileSize = DefaultDataFileSize
	}
	if o.DataFileSize < 0 {
		return o, fmt.Errorf("%w: DataFileSize must be positive", ErrOptionsInvalid)
	}
	if o.FdCacheSize == 0 {
		o.FdCacheSize = DefaultFdCacheSize
	}
	if o.FdCacheSize < 0 {
		return o, fmt.Errorf("%w: FdCacheSize must be positive", ErrOptionsInvalid)
	}
	return o, nil
}
