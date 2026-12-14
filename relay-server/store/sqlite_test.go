package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T) *SQLiteStore {
	t.Helper()
	s, err := OpenSQLite(t.TempDir() + "/relay.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSQLiteListEmptyReturnsEmptySlice(t *testing.T) {
	s := testStore(t)
	res, err := s.ListTransfers(context.Background(), ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Items == nil || len(res.Items) != 0 {
		t.Fatalf("empty list items = %#v, want non-nil empty slice", res.Items)
	}
	body, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"items":[]`) {
		t.Fatalf("json = %s, want items:[]", body)
	}
}

func TestSQLiteTransferLifecycle(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now()
	t1 := Transfer{
		ID: "11111111-2222-3333-4444-555555555555", RoomCode: "123456",
		FileName: "a.bin", FileSize: 1000, TotalChunks: 10,
		Transport: "relay", Status: "active", StartedAt: now.UnixMilli(),
		SenderIPHash: "hash",
	}
	if err := s.CreateTransfer(ctx, t1); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateProgress(ctx, t1.ID, 400, 4); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTransfer(ctx, t1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BytesRelayed != 400 || got.ChunksAcked != 4 || got.Status != "active" {
		t.Fatalf("unexpected record %+v", got)
	}
	if err := s.FinishTransfer(ctx, t1.ID, "complete", "", "", now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetTransfer(ctx, t1.ID)
	if got.Status != "complete" || got.FinishedAt == nil {
		t.Fatalf("unexpected finished record %+v", got)
	}

	sum, err := s.Summary(ctx, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if sum.Count != 1 || sum.Completed != 1 || sum.BytesTotal != 400 {
		t.Fatalf("unexpected summary %+v", sum)
	}
	if sum.P50DurationMs < 1900 || sum.P95DurationMs < 1900 {
		t.Fatalf("duration percentile missing: %+v", sum)
	}
}

func TestSQLiteListPagination(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now()
	for i := 0; i < 3; i++ {
		err := s.CreateTransfer(ctx, Transfer{
			ID:          string(rune('a'+i)) + "0000000-0000-0000-0000-000000000000",
			RoomCode:    "123456",
			FileName:    "f",
			FileSize:    10,
			TotalChunks: 1,
			Transport:   "relay",
			Status:      "complete",
			StartedAt:   now.Add(time.Duration(i) * time.Second).UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.ListTransfers(ctx, ListFilter{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("unexpected first page %+v", first)
	}
	second, err := s.ListTransfers(ctx, ListFilter{Limit: 1, Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 1 {
		t.Fatalf("unexpected second page %+v", second)
	}
	if second.Items[0].ID == first.Items[0].ID {
		t.Fatal("pagination repeated an item")
	}
	third, err := s.ListTransfers(ctx, ListFilter{Limit: 1, Cursor: second.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(third.Items) != 1 || third.NextCursor != "" {
		t.Fatalf("unexpected third page %+v", third)
	}
}

func TestSQLiteSummaryFailureReasons(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now()
	for i, status := range []string{"failed", "failed", "aborted"} {
		errMsg := "boom"
		if status == "aborted" {
			errMsg = "expired"
		}
		started := now.Add(time.Duration(i) * time.Second)
		if err := s.CreateTransfer(ctx, Transfer{
			ID:       string(rune('a'+i)) + "0000000-0000-0000-0000-000000000000",
			RoomCode: "123456", FileName: "f", FileSize: 10, TotalChunks: 1,
			Transport: "relay", Status: "active", StartedAt: started.UnixMilli(),
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.FinishTransfer(ctx, string(rune('a'+i))+"0000000-0000-0000-0000-000000000000", status, errMsg, "", started.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := s.Summary(ctx, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if sum.Failed != 3 || sum.FailureReasons["boom"] != 2 || sum.FailureReasons["expired"] != 1 {
		t.Fatalf("unexpected reasons %+v", sum.FailureReasons)
	}
}

func TestSQLiteMigrationIdempotent(t *testing.T) {
	path := t.TempDir() + "/relay.db"
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	defer s2.Close()
	if err := s2.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}
