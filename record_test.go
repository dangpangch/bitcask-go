package bitcask

import (
	"bytes"
	"errors"
	"testing"
)

func mustEncode(t *testing.T, typ recordType, key, value []byte, ts uint32) []byte {
	t.Helper()
	rec, err := encodeRecord(typ, key, value, ts)
	if err != nil {
		t.Fatalf("encodeRecord: %v", err)
	}
	return rec
}

func TestEncodeDecodeRecord(t *testing.T) {
	key := []byte("hello")
	value := []byte("world")
	rec := mustEncode(t, recordTypeNormal, key, value, 1234)

	if len(rec) != recordHeaderSize+len(key)+len(value) {
		t.Fatalf("record size = %d, want %d", len(rec), recordHeaderSize+len(key)+len(value))
	}

	h, err := decodeRecordHeader(rec)
	if err != nil {
		t.Fatalf("decodeRecordHeader: %v", err)
	}
	if h.typ != recordTypeNormal || h.timestamp != 1234 || h.keySize != uint32(len(key)) || h.valueSize != uint32(len(value)) {
		t.Fatalf("unexpected header: %+v", h)
	}

	body := rec[recordHeaderSize:]
	if !verifyRecordCRC(h, body) {
		t.Fatal("CRC should verify")
	}
	if !bytes.Equal(body[:h.keySize], key) || !bytes.Equal(body[h.keySize:], value) {
		t.Fatal("decoded key/value mismatch")
	}
}

func TestRecordCRCRejectsCorruption(t *testing.T) {
	rec := mustEncode(t, recordTypeNormal, []byte("k"), []byte("value"), 7)
	h, err := decodeRecordHeader(rec)
	if err != nil {
		t.Fatalf("decodeRecordHeader: %v", err)
	}

	rec[len(rec)-1] ^= 0xff
	if verifyRecordCRC(h, rec[recordHeaderSize:]) {
		t.Fatal("CRC should fail after value corruption")
	}
}

func TestRecordHeaderRejectsInvalidFields(t *testing.T) {
	rec := mustEncode(t, recordTypeNormal, []byte("k"), []byte("v"), 1)

	badType := append([]byte(nil), rec...)
	badType[4] = 9
	if _, err := decodeRecordHeader(badType); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("bad type error = %v, want ErrCorrupted", err)
	}

	emptyKey := append([]byte(nil), rec...)
	emptyKey[9], emptyKey[10], emptyKey[11], emptyKey[12] = 0, 0, 0, 0
	if _, err := decodeRecordHeader(emptyKey); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("empty key error = %v, want ErrCorrupted", err)
	}

	if _, err := decodeRecordHeader(rec[:recordHeaderSize-1]); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("short header error = %v, want ErrCorrupted", err)
	}
}

func TestEncodeRecordValidation(t *testing.T) {
	if _, err := encodeRecord(recordTypeNormal, nil, []byte("v"), 0); !errors.Is(err, ErrKeyIsEmpty) {
		t.Fatalf("empty key error = %v, want ErrKeyIsEmpty", err)
	}
	if _, err := encodeRecord(recordType(7), []byte("k"), nil, 0); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("bad type error = %v, want ErrCorrupted", err)
	}
}

func TestRecordDeleteAndEmptyValue(t *testing.T) {
	del := mustEncode(t, recordTypeDelete, []byte("gone"), nil, 9)
	h, err := decodeRecordHeader(del)
	if err != nil {
		t.Fatalf("decodeRecordHeader(delete): %v", err)
	}
	if h.typ != recordTypeDelete || h.valueSize != 0 {
		t.Fatalf("unexpected delete header: %+v", h)
	}
	if !verifyRecordCRC(h, del[recordHeaderSize:]) {
		t.Fatal("delete record CRC should verify")
	}

	empty := mustEncode(t, recordTypeNormal, []byte("k"), []byte{}, 10)
	eh, err := decodeRecordHeader(empty)
	if err != nil {
		t.Fatalf("decodeRecordHeader(empty): %v", err)
	}
	if eh.valueSize != 0 || !verifyRecordCRC(eh, empty[recordHeaderSize:]) {
		t.Fatal("empty value record should round-trip")
	}
}

func TestHintRecordRoundTrip(t *testing.T) {
	key := []byte("hint-key")
	rec := encodeHintRecord(42, 99, 12345, key)
	if len(rec) != hintHeaderSize+len(key) {
		t.Fatalf("hint record size = %d", len(rec))
	}

	h, err := decodeHintHeader(rec)
	if err != nil {
		t.Fatalf("decodeHintHeader: %v", err)
	}
	if h.timestamp != 42 || h.valueSize != 99 || h.valuePos != 12345 || h.keySize != uint32(len(key)) {
		t.Fatalf("unexpected hint header: %+v", h)
	}
	if !verifyHintCRC(h, rec[hintHeaderSize:]) {
		t.Fatal("hint CRC should verify")
	}

	rec[hintHeaderSize] ^= 0xff
	if verifyHintCRC(h, rec[hintHeaderSize:]) {
		t.Fatal("hint CRC should fail after key corruption")
	}
	if _, err := decodeHintHeader(rec[:hintHeaderSize-1]); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("short hint header error = %v, want ErrCorrupted", err)
	}
}

func TestParseFileID(t *testing.T) {
	cases := []struct {
		name string
		suf  string
		id   uint32
		ok   bool
	}{
		{"000000000.data", dataFileSuffix, 0, true},
		{"000000042.data", dataFileSuffix, 42, true},
		{"000000042.hint", hintFileSuffix, 42, true},
		{"42.data", dataFileSuffix, 0, false},
		{"00000000a.data", dataFileSuffix, 0, false},
		{"000000042.dat", dataFileSuffix, 0, false},
		{"000000042.data.bak", dataFileSuffix, 0, false},
		{"LOCK", dataFileSuffix, 0, false},
	}
	for _, c := range cases {
		id, ok := parseFileID(c.name, c.suf)
		if ok != c.ok || (ok && id != c.id) {
			t.Errorf("parseFileID(%q) = (%d, %v), want (%d, %v)", c.name, id, ok, c.id, c.ok)
		}
	}
	if got := dataFileName(7); got != "000000007.data" {
		t.Fatalf("dataFileName(7) = %q", got)
	}
	if got := hintFileName(7); got != "000000007.hint" {
		t.Fatalf("hintFileName(7) = %q", got)
	}
}
