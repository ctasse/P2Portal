package server

import (
	"testing"
	"time"
)

func TestIPLimiterTokenBucket(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := NewIPLimiter(0.0001, 1, 8, 5)
	if ok, reason := l.Allow("1.1.1.1", now); !ok {
		t.Fatalf("first request rejected: %s", reason)
	}
	if ok, reason := l.Allow("1.1.1.1", now); ok || reason != "rate" {
		t.Fatalf("second request should be rate limited, got ok=%v reason=%s", ok, reason)
	}
	if ok, _ := l.Allow("2.2.2.2", now); !ok {
		t.Fatal("different IP should have its own bucket")
	}
}

func TestIPLimiterFailureBackoff(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := NewIPLimiter(1000, 1000, 8, 5)
	for i := 0; i < 4; i++ {
		if banned := l.RecordFailure("1.1.1.1", now); banned {
			t.Fatalf("banned too early at %d", i+1)
		}
	}
	if banned := l.RecordFailure("1.1.1.1", now); !banned {
		t.Fatal("want ban on fifth failure")
	}
	if ok, reason := l.Allow("1.1.1.1", now.Add(14*time.Second)); ok || reason != "banned" {
		t.Fatalf("want banned, got ok=%v reason=%s", ok, reason)
	}
	if ok, _ := l.Allow("1.1.1.1", now.Add(16*time.Second)); !ok {
		t.Fatal("ban should expire after 15s")
	}

	// Second ban level doubles to 30s.
	at := now.Add(16 * time.Second)
	l.RecordFailure("1.1.1.1", at)
	for i := 0; i < 4; i++ {
		l.RecordFailure("1.1.1.1", at)
	}
	if ok, _ := l.Allow("1.1.1.1", at.Add(29*time.Second)); ok {
		t.Fatal("second ban should last 30s")
	}
	if ok, _ := l.Allow("1.1.1.1", at.Add(31*time.Second)); !ok {
		t.Fatal("second ban should expire after 30s")
	}
}

func TestIPLimiterConnectionCap(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := NewIPLimiter(1000, 1000, 2, 10)
	if !l.AcquireConn("1.1.1.1", now) || !l.AcquireConn("1.1.1.1", now) {
		t.Fatal("first two connections should succeed")
	}
	if l.AcquireConn("1.1.1.1", now) {
		t.Fatal("third connection should be rejected")
	}
	if l.ConnCount("1.1.1.1") != 2 {
		t.Fatal("conn count mismatch")
	}
	l.ReleaseConn("1.1.1.1")
	if !l.AcquireConn("1.1.1.1", now) {
		t.Fatal("slot should be reusable after release")
	}
}

func TestIPLimiterCleanup(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := NewIPLimiter(1000, 1000, 8, 10)
	l.AcquireConn("1.1.1.1", now)
	l.ReleaseConn("1.1.1.1")
	l.Cleanup(now.Add(11*time.Minute), 10*time.Minute)
	if len(l.entries) != 0 {
		t.Fatal("idle entry should be cleaned")
	}
}
