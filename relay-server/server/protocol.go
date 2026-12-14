package server

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

const (
	// ProtocolV1 is the legacy JSON chunk protocol.
	ProtocolV1 = 1
	// ProtocolV2 is the binary chunk protocol.
	ProtocolV2 = 2

	DataHeaderSize = 36
	FrameTypeData  = 0x01
	FlagResend     = 0x01
)

var (
	ErrFrameTooShort = errors.New("data frame shorter than header")
	ErrFrameVersion  = errors.New("unsupported data frame version")
	ErrFrameType     = errors.New("unsupported data frame type")
	ErrFrameLength   = errors.New("payload length does not match frame size")
	ErrInvalidUUID   = errors.New("invalid transfer id")
)

// FrameHeader is the fixed 36-byte header of a protocol v2 data frame.
type FrameHeader struct {
	Version     byte
	Type        byte
	Flags       byte
	Reserved    byte
	TransferID  [16]byte
	ChunkIndex  uint32
	TotalChunks uint32
	PayloadLen  uint32
	CRC32       uint32
}

// ParseDataFrame validates a protocol v2 data frame without touching the
// payload. The relay only needs the header; CRC verification is receiver work.
func ParseDataFrame(b []byte) (FrameHeader, error) {
	var h FrameHeader
	if len(b) < DataHeaderSize {
		return h, ErrFrameTooShort
	}
	h.Version = b[0]
	h.Type = b[1]
	h.Flags = b[2]
	h.Reserved = b[3]
	copy(h.TransferID[:], b[4:20])
	h.ChunkIndex = binary.BigEndian.Uint32(b[20:24])
	h.TotalChunks = binary.BigEndian.Uint32(b[24:28])
	h.PayloadLen = binary.BigEndian.Uint32(b[28:32])
	h.CRC32 = binary.BigEndian.Uint32(b[32:36])

	if h.Version != ProtocolV2 {
		return h, ErrFrameVersion
	}
	if h.Type != FrameTypeData {
		return h, ErrFrameType
	}
	if int64(len(b)-DataHeaderSize) != int64(h.PayloadLen) {
		return h, ErrFrameLength
	}
	if h.TotalChunks > 0 && h.ChunkIndex >= h.TotalChunks {
		return h, fmt.Errorf("chunk index %d out of range %d", h.ChunkIndex, h.TotalChunks)
	}
	return h, nil
}

// EncodeDataFrame builds a protocol v2 data frame. It is used by the server
// test harness and by tooling; the relay normally forwards raw client frames.
func EncodeDataFrame(h FrameHeader, payload []byte) []byte {
	b := make([]byte, DataHeaderSize+len(payload))
	b[0] = ProtocolV2
	b[1] = FrameTypeData
	b[2] = h.Flags
	b[3] = h.Reserved
	copy(b[4:20], h.TransferID[:])
	binary.BigEndian.PutUint32(b[20:24], h.ChunkIndex)
	binary.BigEndian.PutUint32(b[24:28], h.TotalChunks)
	binary.BigEndian.PutUint32(b[28:32], uint32(len(payload)))
	binary.BigEndian.PutUint32(b[32:36], h.CRC32)
	copy(b[36:], payload)
	return b
}

// ParseUUID accepts the canonical 8-4-4-4-12 representation and the compact
// 32-character hex form.
func ParseUUID(s string) ([16]byte, error) {
	var out [16]byte
	switch len(s) {
	case 36:
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return out, ErrInvalidUUID
		}
		s = s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:]
	case 32:
	default:
		return out, ErrInvalidUUID
	}
	if _, err := hex.Decode(out[:], []byte(s)); err != nil {
		return out, ErrInvalidUUID
	}
	return out, nil
}

// UUIDString renders the canonical UUID form.
func UUIDString(id [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
}
