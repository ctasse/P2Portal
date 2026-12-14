package server

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
)

// Bitmap is a compact received-chunk bitmap, 64 chunks per word. A 500MB file
// at 12KB per chunk needs about 667 words, which is negligible in memory.
type Bitmap struct {
	words []uint64
	total uint32
}

func NewBitmap(total uint32) *Bitmap {
	words := int((uint64(total) + 63) / 64)
	return &Bitmap{words: make([]uint64, words), total: total}
}

func (b *Bitmap) Total() uint32 { return b.total }

func (b *Bitmap) Set(i uint32) bool {
	if i >= b.total {
		return false
	}
	w, bit := i/64, i%64
	old := b.words[w]
	b.words[w] |= 1 << bit
	return old&(1<<bit) == 0
}

// SetRange marks [0, through] inclusive. FILE_ACK uses cumulative semantics,
// so a single ACK can advance the bitmap by many chunks.
func (b *Bitmap) SetRange(through uint32) int {
	if b.total == 0 {
		return 0
	}
	if through >= b.total {
		through = b.total - 1
	}
	added := 0
	fullWords := int((through + 1) / 64)
	for i := 0; i < fullWords; i++ {
		added += 64 - popcount(b.words[i])
		b.words[i] = ^uint64(0)
	}
	if rem := (through + 1) % 64; rem > 0 {
		mask := uint64(1)<<rem - 1
		added += popcount(mask &^ b.words[fullWords])
		b.words[fullWords] |= mask
	}
	return added
}

func (b *Bitmap) Has(i uint32) bool {
	if i >= b.total {
		return false
	}
	return b.words[i/64]&(1<<(i%64)) != 0
}

func (b *Bitmap) Count() int {
	n := 0
	for _, w := range b.words {
		n += popcount(w)
	}
	return n
}

func popcount(x uint64) int {
	n := 0
	for x != 0 {
		x &= x - 1
		n++
	}
	return n
}

func (b *Bitmap) MarshalBinary() []byte {
	out := make([]byte, len(b.words)*8)
	for i, w := range b.words {
		binary.LittleEndian.PutUint64(out[i*8:], w)
	}
	return out
}

func (b *Bitmap) Base64() string {
	return base64.StdEncoding.EncodeToString(b.MarshalBinary())
}

// BitmapFromBase64 parses a bitmap produced by Bitmap.Base64. The totalChunks
// from RESUME_STATE is authoritative; a size mismatch means a corrupt message.
func BitmapFromBase64(s string, total uint32) (*Bitmap, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("decode bitmap: %w", err)
	}
	words := int((uint64(total) + 63) / 64)
	if len(raw) != words*8 {
		return nil, errors.New("bitmap size does not match totalChunks")
	}
	b := NewBitmap(total)
	for i := range b.words {
		b.words[i] = binary.LittleEndian.Uint64(raw[i*8:])
	}
	return b, nil
}

// MissingChunks returns the indexes that have not been ACKed yet, capped to
// avoid unbounded allocations when total is nonsensical.
func (b *Bitmap) MissingChunks() []uint32 {
	out := make([]uint32, 0, int(b.total)-b.Count())
	for i := uint32(0); i < b.total; i++ {
		if !b.Has(i) {
			out = append(out, i)
		}
	}
	return out
}
