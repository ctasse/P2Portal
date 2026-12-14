package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"go.uber.org/goleak"

	"p2portal/relay-server/store"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("net/http.(*Server).Shutdown"),
		goleak.IgnoreTopFunction("internal/poll.runtime_pollWait"),
	)
}

func testConfig() *Config {
	return &Config{
		Port:             "0",
		MetricsPort:      "0",
		MaxTransferSize:  10 * 1024 * 1024,
		TicketSecret:     []byte("test-ticket-secret"),
		TicketTTL:        5 * time.Minute,
		SendQueue:        16,
		IPRateRPS:        1000,
		IPRateBurst:      1000,
		IPMaxConns:       100,
		FailBanThreshold: 100,
		RoomTTL:          5 * time.Minute,
		TransferTTL:      10 * time.Minute,
		DBPath:           "test.db",
		IPHashSalt:       "test-salt",
		LogLevel:         "error",
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type testRig struct {
	cfg    *Config
	store  *store.SQLiteStore
	hub    *Hub
	server *httptest.Server
	logger *slog.Logger
}

func newTestRig(t *testing.T, mutate func(*Config)) *testRig {
	t.Helper()
	cfg := testConfig()
	if mutate != nil {
		mutate(cfg)
	}
	if cfg.DBPath == "test.db" {
		cfg.DBPath = tempDB(t)
	}
	logger := discardLogger()

	var st *store.SQLiteStore
	if cfg.DBPath != "" {
		var err error
		st, err = store.OpenSQLite(cfg.DBPath)
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
	}
	hub := NewHub(cfg, st, logger)
	h := NewHTTPHandler(hub, cfg, logger)
	srv := httptest.NewServer(h.Handler())

	rig := &testRig{cfg: cfg, store: st, hub: hub, server: srv, logger: logger}
	t.Cleanup(func() {
		hub.Shutdown()
		srv.Close()
		if st != nil {
			_ = st.Close()
		}
	})
	return rig
}

func (r *testRig) wsBase() string {
	return "ws" + strings.TrimPrefix(r.server.URL, "http")
}

type roomResponse struct {
	RoomCode  string `json:"roomCode"`
	Role      string `json:"role"`
	Ticket    string `json:"ticket"`
	ExpiresAt string `json:"expiresAt"`
}

func (r *testRig) createRoom(t *testing.T) roomResponse {
	t.Helper()
	resp, err := http.Post(r.server.URL+"/api/v1/rooms", "application/json", bytes.NewReader(nil))
	if err != nil {
		t.Fatalf("create room: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("create room status %d: %s", resp.StatusCode, body)
	}
	var out roomResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode room: %v", err)
	}
	return out
}

func (r *testRig) claimTicket(t *testing.T, code, role string) (string, int) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"role": role})
	resp, err := http.Post(r.server.URL+"/api/v1/rooms/"+code+"/tickets", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("claim ticket: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode
	}
	var out roomResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode ticket: %v", err)
	}
	return out.Ticket, resp.StatusCode
}

func (r *testRig) dial(t *testing.T, roomCode, role, ticket string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	u := fmt.Sprintf("%s/ws?room=%s&role=%s&ticket=%s&protocol=2",
		r.wsBase(), url.QueryEscape(roomCode), role, url.QueryEscape(ticket))
	return websocket.DefaultDialer.Dial(u, nil)
}

func (r *testRig) dialOK(t *testing.T, roomCode, role, ticket string) *websocket.Conn {
	t.Helper()
	c, resp, err := r.dial(t, roomCode, role, ticket)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
			resp.Body.Close()
		}
		t.Fatalf("dial %s: %v (status %d)", role, err, status)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func readJSON(t *testing.T, c *websocket.Conn, out any) bool {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	mt, data, err := c.ReadMessage()
	if err != nil {
		return false
	}
	if mt != websocket.TextMessage {
		t.Fatalf("expected text frame, got %d", mt)
	}
	if err := json.Unmarshal(data, out); err != nil {
		t.Fatalf("decode message: %v (%s)", err, data)
	}
	return true
}

func readJSONType(t *testing.T, c *websocket.Conn, want string) RelayServerMessage {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var msg RelayServerMessage
		if !readJSON(t, c, &msg) {
			t.Fatalf("connection closed while waiting for %s", want)
		}
		if msg.Type == want {
			return msg
		}
	}
	t.Fatalf("timed out waiting for %s", want)
	return RelayServerMessage{}
}

func readBinary(t *testing.T, c *websocket.Conn) []byte {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	mt, data, err := c.ReadMessage()
	if err != nil {
		t.Fatalf("read binary: %v", err)
	}
	if mt != websocket.BinaryMessage {
		t.Fatalf("expected binary frame, got %d", mt)
	}
	return data
}

func writeWSJSON(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	if err := c.WriteJSON(v); err != nil {
		t.Fatalf("write json: %v", err)
	}
}

func testTransferID(t *testing.T) [16]byte {
	t.Helper()
	id, err := ParseUUID("11111111-2222-3333-4444-555555555555")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func tempDB(t *testing.T) string {
	t.Helper()
	return t.TempDir() + string(os.PathSeparator) + "relay-test.db"
}
