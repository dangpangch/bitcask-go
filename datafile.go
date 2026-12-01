package bitcask

import (
	"io"
	"os"
)

// dataFile is an append-only data file. Only the active data file is opened
// for writing; immutable files are opened for reads through fdCache.
type dataFile struct {
	id          uint32
	path        string
	file        *os.File
	writeOffset int64
}

func openDataFile(dir string, id uint32) (*dataFile, error) {
	path := dataFilePath(dir, id)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &dataFile{id: id, path: path, file: f, writeOffset: fi.Size()}, nil
}

// write appends buf at the current write offset with a single pwrite. On a
// short or failed write the file is truncated back so that the next append
// starts on a record boundary.
func (df *dataFile) write(buf []byte) error {
	if len(buf) == 0 {
		return nil
	}
	n, err := df.file.WriteAt(buf, df.writeOffset)
	if err != nil {
		_ = df.file.Truncate(df.writeOffset)
		return err
	}
	if n != len(buf) {
		_ = df.file.Truncate(df.writeOffset)
		return io.ErrShortWrite
	}
	df.writeOffset += int64(n)
	return nil
}

func (df *dataFile) sync() error {
	return df.file.Sync()
}

func (df *dataFile) close() error {
	return df.file.Close()
}
