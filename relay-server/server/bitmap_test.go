package server

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestBitmapSetAndCount(t *testing.T) {
	b := NewBitmap(130)
	if b.Count() != 0 {
		t.Fatal("new bitmap should be empty")
	}
	if !b.Set(0) || !b.Set(63) || !b.Set(64) || !b.Set(129) {
		t.Fatal("expected new bits")
	}
	if b.Set(64) {
		t.Fatal("duplicate Set should return false")
	}
	if b.Count() != 4 {
		t.Fatalf("count = %d, want 4", b.Count())
	}
	if !b.Has(64) || b.Has(65) {
		t.Fatal("Has mismatch")
	}
	if b.Set(130) {
		t.Fatal("out of range Set should fail")
	}
}

func TestBitmapSetRange(t *testing.T) {
	b := NewBitmap(130)
	if added := b.SetRange(99); added != 100 {
		t.Fatalf("added = %d, want 100", added)
	}
	if b.Count() != 100 {
		t.Fatalf("count = %d, want 100", b.Count())
	}
	if added := b.SetRange(99); added != 0 {
		t.Fatalf("duplicate range added %d", added)
	}
	if added := b.SetRange(1000); added != 30 {
		t.Fatalf("clamped range added %d, want 30", added)
	}
	if b.Count() != 130 {
		t.Fatalf("count = %d, want 130", b.Count())
	}
}

func TestBitmapRoundTrip(t *testing.T) {
	b := NewBitmap(200)
	b.Set(1)
	b.Set(64)
	b.Set(199)
	enc := b.Base64()
	got, err := BitmapFromBase64(enc, 200)
	if err != nil {
		t.Fatal(err)
	}
	if got.Count() != 3 || !got.Has(1) || !got.Has(64) || !got.Has(199) {
		t.Fatal("round trip mismatch")
	}
	if _, err := BitmapFromBase64(enc, 100); err == nil {
		t.Fatal("expected size mismatch error")
	}
	if _, err := base64.StdEncoding.DecodeString(enc); err != nil {
		t.Fatal(err)
	}
}

func TestBitmapMissing(t *testing.T) {
	b := NewBitmap(10)
	b.SetRange(4)
	miss := b.MissingChunks()
	if len(miss) != 5 || miss[0] != 5 || miss[4] != 9 {
		t.Fatalf("unexpected missing %v", miss)
	}
}

func TestBitmapMarshalStable(t *testing.T) {
	b := NewBitmap(65)
	b.Set(0)
	first := b.MarshalBinary()
	second := b.MarshalBinary()
	if !bytes.Equal(first, second) {
		t.Fatal("marshal not deterministic")
	}
}
