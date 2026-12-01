package bitcask

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
)

const (
	// recordHeaderSize is the fixed size of a data file record header:
	// crc(4) + type(1) + timestamp(4) + keySize(4) + valueSize(4).
	recordHeaderSize = 17
	// hintHeaderSize is the fixed size of a hint record header:
	// crc(4) + timestamp(4) + keySize(4) + valueSize(4) + valuePos(8).
	hintHeaderSize = 24
)

type recordType uint8

const (
	recordTypeNormal recordType = 0
	recordTypeDelete recordType = 1
)

type recordHeader struct {
	crc       uint32
	typ       recordType
	timestamp uint32
	keySize   uint32
	valueSize uint32
}

func (h recordHeader) bodySize() int64 {
	return int64(h.keySize) + int64(h.valueSize)
}

// encodeRecord serializes one complete data file record. The CRC covers every
// byte after the crc field itself.
func encodeRecord(typ recordType, key, value []byte, ts uint32) ([]byte, error) {
	if len(key) == 0 {
		return nil, ErrKeyIsEmpty
	}
	if typ != recordTypeNormal && typ != recordTypeDelete {
		return nil, fmt.Errorf("%w: unknown record type %d", ErrCorrupted, typ)
	}
	if uint64(len(key)) > math.MaxUint32 || uint64(len(value)) > math.MaxUint32 {
		return nil, ErrRecordTooLarge
	}

	buf := make([]byte, recordHeaderSize+len(key)+len(value))
	buf[4] = byte(typ)
	binary.LittleEndian.PutUint32(buf[5:], ts)
	binary.LittleEndian.PutUint32(buf[9:], uint32(len(key)))
	binary.LittleEndian.PutUint32(buf[13:], uint32(len(value)))
	copy(buf[recordHeaderSize:], key)
	copy(buf[recordHeaderSize+len(key):], value)
	binary.LittleEndian.PutUint32(buf[0:], crc32.ChecksumIEEE(buf[4:]))
	return buf, nil
}

func decodeRecordHeader(buf []byte) (recordHeader, error) {
	if len(buf) < recordHeaderSize {
		return recordHeader{}, fmt.Errorf("%w: short record header", ErrCorrupted)
	}
	h := recordHeader{
		crc:       binary.LittleEndian.Uint32(buf[0:]),
		typ:       recordType(buf[4]),
		timestamp: binary.LittleEndian.Uint32(buf[5:]),
		keySize:   binary.LittleEndian.Uint32(buf[9:]),
		valueSize: binary.LittleEndian.Uint32(buf[13:]),
	}
	if h.typ != recordTypeNormal && h.typ != recordTypeDelete {
		return recordHeader{}, fmt.Errorf("%w: unknown record type %d", ErrCorrupted, h.typ)
	}
	if h.keySize == 0 {
		return recordHeader{}, fmt.Errorf("%w: empty key in record", ErrCorrupted)
	}
	return h, nil
}

// verifyRecordCRC reports whether body (key followed by value) matches the
// header's checksum.
func verifyRecordCRC(h recordHeader, body []byte) bool {
	if int64(len(body)) != h.bodySize() {
		return false
	}
	var prefix [13]byte
	prefix[0] = byte(h.typ)
	binary.LittleEndian.PutUint32(prefix[1:], h.timestamp)
	binary.LittleEndian.PutUint32(prefix[5:], h.keySize)
	binary.LittleEndian.PutUint32(prefix[9:], h.valueSize)

	c := crc32.NewIEEE()
	_, _ = c.Write(prefix[:])
	_, _ = c.Write(body)
	return c.Sum32() == h.crc
}

type hintHeader struct {
	crc       uint32
	timestamp uint32
	keySize   uint32
	valueSize uint32
	valuePos  int64
}

// encodeHintRecord serializes one complete hint file record.
func encodeHintRecord(ts uint32, valueSize uint32, valuePos int64, key []byte) []byte {
	buf := make([]byte, hintHeaderSize+len(key))
	binary.LittleEndian.PutUint32(buf[4:], ts)
	binary.LittleEndian.PutUint32(buf[8:], uint32(len(key)))
	binary.LittleEndian.PutUint32(buf[12:], valueSize)
	binary.LittleEndian.PutUint64(buf[16:], uint64(valuePos))
	copy(buf[hintHeaderSize:], key)
	binary.LittleEndian.PutUint32(buf[0:], crc32.ChecksumIEEE(buf[4:]))
	return buf
}

func decodeHintHeader(buf []byte) (hintHeader, error) {
	if len(buf) < hintHeaderSize {
		return hintHeader{}, fmt.Errorf("%w: short hint header", ErrCorrupted)
	}
	h := hintHeader{
		crc:       binary.LittleEndian.Uint32(buf[0:]),
		timestamp: binary.LittleEndian.Uint32(buf[4:]),
		keySize:   binary.LittleEndian.Uint32(buf[8:]),
		valueSize: binary.LittleEndian.Uint32(buf[12:]),
		valuePos:  int64(binary.LittleEndian.Uint64(buf[16:])),
	}
	if h.keySize == 0 {
		return hintHeader{}, fmt.Errorf("%w: empty key in hint record", ErrCorrupted)
	}
	if h.valuePos < 0 {
		return hintHeader{}, fmt.Errorf("%w: negative value position", ErrCorrupted)
	}
	return h, nil
}

func verifyHintCRC(h hintHeader, key []byte) bool {
	if int64(h.keySize) != int64(len(key)) {
		return false
	}
	var prefix [20]byte
	binary.LittleEndian.PutUint32(prefix[0:], h.timestamp)
	binary.LittleEndian.PutUint32(prefix[4:], h.keySize)
	binary.LittleEndian.PutUint32(prefix[8:], h.valueSize)
	binary.LittleEndian.PutUint64(prefix[12:], uint64(h.valuePos))

	c := crc32.NewIEEE()
	_, _ = c.Write(prefix[:])
	_, _ = c.Write(key)
	return c.Sum32() == h.crc
}
