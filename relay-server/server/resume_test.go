package server

import (
	"strings"
	"testing"
	"time"
)

func newTestResume(t *testing.T) (*ResumeManager, time.Time) {
	t.Helper()
	now := time.Unix(1_700_000_000, 0)
	m := NewResumeManager([]byte("resume-secret"), 10*time.Minute, nil, discardLogger(), NewMetrics())
	m.now = func() time.Time { return now }
	return m, now
}

func TestResumeCreateAndToken(t *testing.T) {
	m, now := newTestResume(t)
	id := UUIDString(testTransferID(t))
	st, err := m.Create("123456", id, "a.bin", "application/octet-stream", 1000, 10, "iphash")
	if err != nil {
		t.Fatal(err)
	}
	if st.Token == "" || st.Total != 10 {
		t.Fatalf("unexpected state %+v", st)
	}
	if err := m.ValidateResumeToken(st.Token, id, "123456"); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	if err := m.ValidateResumeToken(st.Token, id, "654321"); err != ErrResumeRoomMismatch {
		t.Fatalf("want room mismatch, got %v", err)
	}
	if err := m.ValidateResumeToken(st.Token, UUIDString([16]byte{1}), "123456"); err != ErrResumeTokenInvalid {
		t.Fatalf("want transfer mismatch, got %v", err)
	}
	if err := m.ValidateResumeToken(st.Token+"x", id, "123456"); err != ErrResumeTokenInvalid {
		t.Fatalf("want invalid token, got %v", err)
	}

	m.now = func() time.Time { return now.Add(25 * time.Hour) }
	if err := m.ValidateResumeToken(st.Token, id, "123456"); err != ErrResumeTokenInvalid {
		t.Fatalf("want expired token, got %v", err)
	}
}

func TestResumeAckBitmapAndComplete(t *testing.T) {
	m, _ := newTestResume(t)
	id := UUIDString(testTransferID(t))
	if _, err := m.Create("123456", id, "a.bin", "", 50, 5, "iphash"); err != nil {
		t.Fatal(err)
	}
	m.AddBytes(id, 20)
	m.AddBytes(id, 10)

	acked, bytes, complete, ok := m.AckThrough(id, 2)
	if !ok || acked != 3 || bytes != 30 || complete {
		t.Fatalf("unexpected ack result acked=%d bytes=%d complete=%v ok=%v", acked, bytes, complete, ok)
	}
	have, total, _, ok := m.ResumeInfo(id)
	if !ok || total != 5 {
		t.Fatalf("unexpected resume info total=%d ok=%v", total, ok)
	}
	bitmap, err := BitmapFromBase64(have, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !bitmap.Has(0) || !bitmap.Has(2) || bitmap.Has(3) {
		t.Fatal("bitmap does not reflect cumulative ACK")
	}

	m.AddBytes(id, 20)
	acked, bytes, complete, _ = m.AckThrough(id, 99)
	if acked != 5 || bytes != 50 || !complete {
		t.Fatalf("unexpected final ack acked=%d bytes=%d complete=%v", acked, bytes, complete)
	}
	m.Complete(id)
	if m.Count() != 0 {
		t.Fatal("state should be released on completion")
	}
}

func TestResumeValidationAndCleanup(t *testing.T) {
	m, now := newTestResume(t)
	if _, err := m.Create("123456", UUIDString(testTransferID(t)), "a", "", 10, 0, ""); err == nil {
		t.Fatal("expected totalChunks validation error")
	}
	if _, err := m.Create("123456", UUIDString(testTransferID(t)), "a", "", 0, 1, ""); err == nil {
		t.Fatal("expected fileSize validation error")
	}
	if _, err := m.Create("123456", "not-a-uuid", "a", "", 10, 1, ""); err == nil {
		t.Fatal("expected UUID validation error")
	}

	if _, err := m.Create("123456", UUIDString(testTransferID(t)), "a", "", 10, 1, ""); err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return now.Add(11 * time.Minute) }
	if n := m.Cleanup(now.Add(11 * time.Minute)); n != 1 {
		t.Fatalf("cleaned %d states, want 1", n)
	}
	if m.Count() != 0 {
		t.Fatal("state should be expired")
	}
}

func TestResumeTokenForDifferentSecret(t *testing.T) {
	m1, _ := newTestResume(t)
	m2, _ := newTestResume(t)
	m2.secret = []byte("other")
	id := UUIDString(testTransferID(t))
	st, err := m1.Create("123456", id, "a", "", 10, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.ValidateResumeToken(st.Token, id, "123456"); err != ErrResumeTokenInvalid {
		t.Fatalf("foreign token accepted: %v", err)
	}
	if !strings.Contains(st.Token, ".") {
		t.Fatal("token should be payload.signature")
	}
}
