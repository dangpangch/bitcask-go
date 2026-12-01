package bitcask

import "errors"

var (
	// ErrKeyIsEmpty is returned when an empty key is supplied.
	ErrKeyIsEmpty = errors.New("bitcask: key is empty")
	// ErrKeyNotFound is returned when a key does not exist in the database.
	ErrKeyNotFound = errors.New("bitcask: key not found")
	// ErrDBClosed is returned when the database has been closed.
	ErrDBClosed = errors.New("bitcask: database is closed")
	// ErrDBLocked is returned when another process holds the database lock.
	ErrDBLocked = errors.New("bitcask: database directory is locked")
	// ErrDirPathEmpty is returned when Options.DirPath is empty.
	ErrDirPathEmpty = errors.New("bitcask: directory path is empty")
	// ErrOptionsInvalid is returned when the supplied options are invalid.
	ErrOptionsInvalid = errors.New("bitcask: invalid options")
	// ErrCorrupted is returned when on-disk data fails validation.
	ErrCorrupted = errors.New("bitcask: data corrupted")
	// ErrRecordTooLarge is returned when a key or value exceeds the on-disk limits.
	ErrRecordTooLarge = errors.New("bitcask: key or value is too large")
	// ErrInvalidIterator is returned when Key or Value is called on an invalid iterator.
	ErrInvalidIterator = errors.New("bitcask: invalid iterator state")
	// ErrBatchClosed is returned when a committed or closed batch is used again.
	ErrBatchClosed = errors.New("bitcask: write batch is closed")
	// ErrUnsupportedPlatform is returned when file locking is unavailable.
	ErrUnsupportedPlatform = errors.New("bitcask: file locking is not supported on this platform")
)
