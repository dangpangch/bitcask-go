package bitcask

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	lockFileName   = "LOCK"
	dataFileSuffix = ".data"
	hintFileSuffix = ".hint"
	fileIDDigits   = 9
)

func dataFileName(id uint32) string {
	return fmt.Sprintf("%0*d%s", fileIDDigits, id, dataFileSuffix)
}

func hintFileName(id uint32) string {
	return fmt.Sprintf("%0*d%s", fileIDDigits, id, hintFileSuffix)
}

// parseFileID parses "<9 digits><suffix>" into a file id.
func parseFileID(name, suffix string) (uint32, bool) {
	if !strings.HasSuffix(name, suffix) {
		return 0, false
	}
	num := strings.TrimSuffix(name, suffix)
	if len(num) != fileIDDigits {
		return 0, false
	}
	for i := 0; i < len(num); i++ {
		if num[i] < '0' || num[i] > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseUint(num, 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(id), true
}

// syncDir fsyncs a directory so that created, renamed or removed entries are
// durable.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// fileIDsFromDir returns the ids of all data files in dir in ascending order.
func fileIDsFromDir(dir string) ([]uint32, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	ids := make([]uint32, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		id, ok := parseFileID(e.Name(), dataFileSuffix)
		if !ok {
			continue
		}
		ids = append(ids, id)
	}
	sortUint32(ids)
	return ids, nil
}

func sortUint32(ids []uint32) {
	// Insertion sort keeps the helper dependency-free; file counts are small.
	for i := 1; i < len(ids); i++ {
		v := ids[i]
		j := i - 1
		for j >= 0 && ids[j] > v {
			ids[j+1] = ids[j]
			j--
		}
		ids[j+1] = v
	}
}

func dataFilePath(dir string, id uint32) string {
	return filepath.Join(dir, dataFileName(id))
}

func hintFilePath(dir string, id uint32) string {
	return filepath.Join(dir, hintFileName(id))
}
