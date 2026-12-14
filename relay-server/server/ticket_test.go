package server

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestTicketLifecycle(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewTicketManager([]byte("secret"), 5*time.Minute)

	ticket, exp, err := m.Issue("123456", "sender", now)
	if err != nil {
		t.Fatal(err)
	}
	if !exp.Equal(now.Add(5 * time.Minute)) {
		t.Fatalf("unexpected expiry %v", exp)
	}
	if err := m.Verify(ticket, "123456", "sender", now); err != nil {
		t.Fatalf("valid ticket rejected: %v", err)
	}
}

func TestTicketReplayRejected(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewTicketManager([]byte("secret"), time.Minute)
	ticket, _, _ := m.Issue("123456", "receiver", now)
	if err := m.Verify(ticket, "123456", "receiver", now); err != nil {
		t.Fatal(err)
	}
	if err := m.Verify(ticket, "123456", "receiver", now); err != ErrTicketUsed {
		t.Fatalf("want ErrTicketUsed, got %v", err)
	}
}

func TestTicketRoomRoleMismatchDoesNotConsume(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewTicketManager([]byte("secret"), time.Minute)
	ticket, _, _ := m.Issue("123456", "sender", now)

	if err := m.Verify(ticket, "654321", "sender", now); err != ErrTicketMismatch {
		t.Fatalf("want mismatch, got %v", err)
	}
	if err := m.Verify(ticket, "123456", "receiver", now); err != ErrTicketMismatch {
		t.Fatalf("want mismatch, got %v", err)
	}
	if err := m.Verify(ticket, "123456", "sender", now); err != nil {
		t.Fatalf("ticket should still be unused: %v", err)
	}
}

func TestTicketExpiryAndTamper(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewTicketManager([]byte("secret"), time.Second)
	ticket, _, _ := m.Issue("123456", "sender", now)

	if err := m.Verify(ticket, "123456", "sender", now.Add(2*time.Second)); err != ErrTicketExpired {
		t.Fatalf("want expired, got %v", err)
	}

	parts := strings.Split(ticket, ".")
	if len(parts) != 2 {
		t.Fatal("bad token shape")
	}
	payload, _ := base64.RawURLEncoding.DecodeString(parts[0])
	payload[len(payload)-2] ^= 0xff
	tampered := base64.RawURLEncoding.EncodeToString(payload) + "." + parts[1]
	if err := m.Verify(tampered, "123456", "sender", now); err != ErrTicketInvalid {
		t.Fatalf("want invalid, got %v", err)
	}
}

func TestTicketWrongSecret(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	a := NewTicketManager([]byte("a"), time.Minute)
	b := NewTicketManager([]byte("b"), time.Minute)
	ticket, _, _ := a.Issue("123456", "sender", now)
	if err := b.Verify(ticket, "123456", "sender", now); err != ErrTicketInvalid {
		t.Fatalf("want invalid, got %v", err)
	}
}

func TestTicketCleanup(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewTicketManager([]byte("secret"), time.Minute)
	ticket, _, _ := m.Issue("123456", "sender", now)
	_ = m.Verify(ticket, "123456", "sender", now)
	if len(m.used) != 1 {
		t.Fatalf("expected 1 used jti, got %d", len(m.used))
	}
	m.Cleanup(now.Add(2 * time.Minute))
	if len(m.used) != 0 {
		t.Fatalf("expected cleanup, got %d", len(m.used))
	}
}
