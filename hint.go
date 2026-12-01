package bitcask

import (
	"bufio"
	"io"
	"os"
)

// hintEntry describes one live record of a data file. Hint files are written
// by merge only, and let startup rebuild the keydir without scanning data.
type hintEntry struct {
	key       []byte
	timestamp uint32
	valueSize uint32
	valuePos  int64
}

// writeHintFile writes and fsyncs all hint entries of one data file.
func writeHintFile(dir string, id uint32, entries []hintEntry) error {
	f, err := os.Create(hintFilePath(dir, id))
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 64*1024)
	for _, e := range entries {
		if _, err := bw.Write(encodeHintRecord(e.timestamp, e.valueSize, e.valuePos, e.key)); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// loadHintFile reads one hint file and validates every entry against dataSize.
// ok is false when the hint is absent, truncated or inconsistent; callers then
// fall back to scanning the data file.
func loadHintFile(dir string, id uint32, dataSize int64) (entries []hintEntry, ok bool) {
	f, err := os.Open(hintFilePath(dir, id))
	if err != nil {
		return nil, false
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, false
	}
	size := fi.Size()

	br := bufio.NewReaderSize(f, 64*1024)
	header := make([]byte, hintHeaderSize)
	var consumed int64

	for consumed < size {
		if size-consumed < hintHeaderSize {
			return nil, false
		}
		if _, err := io.ReadFull(br, header); err != nil {
			return nil, false
		}
		h, err := decodeHintHeader(header)
		if err != nil {
			return nil, false
		}
		keyLen := int64(h.keySize)
		if keyLen > size-consumed-hintHeaderSize {
			return nil, false
		}
		key := make([]byte, keyLen)
		if _, err := io.ReadFull(br, key); err != nil {
			return nil, false
		}
		if !verifyHintCRC(h, key) {
			return nil, false
		}
		if h.valuePos < recordHeaderSize+keyLen {
			return nil, false
		}
		if h.valuePos+int64(h.valueSize) > dataSize {
			return nil, false
		}
		entries = append(entries, hintEntry{
			key:       key,
			timestamp: h.timestamp,
			valueSize: h.valueSize,
			valuePos:  h.valuePos,
		})
		consumed += hintHeaderSize + keyLen
	}
	return entries, true
}

// tryLoadHint applies a valid hint file to the keydir. It returns false when
// the hint is missing or invalid and the data file must be scanned.
func (db *DB) tryLoadHint(id uint32) bool {
	fi, err := os.Stat(dataFilePath(db.opts.DirPath, id))
	if err != nil {
		return false
	}
	entries, ok := loadHintFile(db.opts.DirPath, id, fi.Size())
	if !ok {
		return false
	}
	for _, e := range entries {
		db.keydir[string(e.key)] = indexEntry{
			fileID:    id,
			valueSize: e.valueSize,
			valuePos:  e.valuePos,
			timestamp: e.timestamp,
		}
	}
	return true
}
