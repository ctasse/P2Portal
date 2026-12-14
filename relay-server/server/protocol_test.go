package server

import (
	"encoding/binary"
	"errors"
	"testing"
)

func TestParseDataFrame(t *testing.T) {
	id := testTransferID(t)
	payload := []byte("hello world")
	h := FrameHeader{TransferID: id, ChunkIndex: 3, TotalChunks: 10, CRC32: 0xdeadbeef}
	frame := EncodeDataFrame(h, payload)

	got, err := ParseDataFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if got.TransferID != id || got.ChunkIndex != 3 || got.TotalChunks != 10 ||
		got.PayloadLen != uint32(len(payload)) || got.CRC32 != 0xdeadbeef {
		t.Fatalf("header mismatch: %+v", got)
	}
	if string(frame[DataHeaderSize:]) != string(payload) {
		t.Fatal("payload mismatch")
	}
}

func TestParseDataFrameErrors(t *testing.T) {
	id := testTransferID(t)
	valid := EncodeDataFrame(FrameHeader{TransferID: id, TotalChunks: 10}, []byte("x"))

	tests := []struct {
		name  string
		frame []byte
		want  error
	}{
		{"short", valid[:10], ErrFrameTooShort},
		{"version", func() []byte { b := append([]byte(nil), valid...); b[0] = 1; return b }(), ErrFrameVersion},
		{"type", func() []byte { b := append([]byte(nil), valid...); b[1] = 9; return b }(), ErrFrameType},
		{"length", func() []byte { b := append([]byte(nil), valid...); return b[:len(b)-1] }(), ErrFrameLength},
		{"index", func() []byte {
			b := append([]byte(nil), valid...)
			binary.BigEndian.PutUint32(b[20:24], 10)
			return b
		}(), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseDataFrame(tc.frame)
			if tc.want == nil {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestUUIDRoundTrip(t *testing.T) {
	const s = "11111111-2222-3333-4444-555555555555"
	id, err := ParseUUID(s)
	if err != nil {
		t.Fatal(err)
	}
	if got := UUIDString(id); got != s {
		t.Fatalf("got %s want %s", got, s)
	}
	if _, err := ParseUUID("not-a-uuid"); err == nil {
		t.Fatal("expected error")
	}
	id2, err := ParseUUID("11111111222233334444555555555555")
	if err != nil || id2 != id {
		t.Fatal("compact UUID should parse")
	}
}

func FuzzParseDataFrame(f *testing.F) {
	id, _ := ParseUUID("11111111-2222-3333-4444-555555555555")
	f.Add(EncodeDataFrame(FrameHeader{TransferID: id, TotalChunks: 4}, []byte("abc")))
	f.Add([]byte{})
	f.Add(make([]byte, DataHeaderSize))
	f.Fuzz(func(t *testing.T, data []byte) {
		h, err := ParseDataFrame(data)
		if err != nil {
			return
		}
		if h.PayloadLen != uint32(len(data)-DataHeaderSize) {
			t.Fatal("parser returned inconsistent payload length")
		}
		if h.TotalChunks > 0 && h.ChunkIndex >= h.TotalChunks {
			t.Fatal("parser accepted out-of-range chunk index")
		}
	})
}
