package server

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"math/big"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"p2portal/relay-server/store"
)

// Hub owns the room registry and the shared admission components.
type Hub struct {
	mu    sync.Mutex
	rooms map[string]*Room

	cfg     *Config
	store   store.Store
	logger  *slog.Logger
	metrics *Metrics
	tickets *TicketManager
	limiter *IPLimiter
	resume  *ResumeManager
}

func NewHub(cfg *Config, st store.Store, logger *slog.Logger) *Hub {
	if logger == nil {
		logger = slog.Default()
	}
	m := NewMetrics()
	return &Hub{
		rooms:   make(map[string]*Room),
		cfg:     cfg,
		store:   st,
		logger:  logger,
		metrics: m,
		tickets: NewTicketManager(cfg.TicketSecret, cfg.TicketTTL),
		limiter: NewIPLimiter(cfg.IPRateRPS, cfg.IPRateBurst, cfg.IPMaxConns, cfg.FailBanThreshold),
		resume:  NewResumeManager(cfg.TicketSecret, cfg.TransferTTL, st, logger, m),
	}
}

func (h *Hub) Metrics() *Metrics       { return h.metrics }
func (h *Hub) Tickets() *TicketManager { return h.tickets }
func (h *Hub) Limiter() *IPLimiter     { return h.limiter }
func (h *Hub) Resume() *ResumeManager  { return h.resume }
func (h *Hub) Store() store.Store      { return h.store }
func (h *Hub) Logger() *slog.Logger    { return h.logger }
func (h *Hub) Config() *Config         { return h.cfg }

// CreateRoom reserves a server-generated 6-digit room code.
func (h *Hub) CreateRoom(now time.Time) (string, error) {
	for attempt := 0; attempt < 100; attempt++ {
		n, err := rand.Int(rand.Reader, big.NewInt(900000))
		if err != nil {
			return "", fmt.Errorf("generate room code: %w", err)
		}
		code := fmt.Sprintf("%06d", n.Int64()+100000)

		h.mu.Lock()
		if _, exists := h.rooms[code]; !exists {
			room := newRoom(code, h)
			h.rooms[code] = room
			h.metrics.ActiveRooms.Inc()
			h.mu.Unlock()
			h.logger.Info("room created", "room", code, "at", now.UTC().Format(time.RFC3339))
			return code, nil
		}
		h.mu.Unlock()
	}
	return "", fmt.Errorf("no free room code available")
}

func (h *Hub) RoomExists(code string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.rooms[code]
	return ok
}

func (h *Hub) HasFreeRole(code, role string) bool {
	h.mu.Lock()
	room := h.rooms[code]
	h.mu.Unlock()
	if room == nil {
		return false
	}
	free := room.HasFreeRole(role)
	if free {
		// Issuing/validating a ticket is activity; keep the room alive while a
		// peer prepares to reconnect.
		room.touch()
	}
	return free
}

// Join upgrades an already-authenticated WebSocket into a room connection.
// Admission (ticket, origin, rate limit, connection cap) happens in the HTTP
// layer before this call.
func (h *Hub) Join(roomCode, role string, ws *websocket.Conn, protocol int, ip, ipHash string) (*Conn, error) {
	h.mu.Lock()
	room := h.rooms[roomCode]
	h.mu.Unlock()
	if room == nil {
		return nil, ErrInvalidRoom
	}

	c := newConn(ws, room, role, protocol, ip, ipHash, h, h.logger)
	if err := room.Join(role, c); err != nil {
		// No writer pump has started yet, so a direct write is safe here and
		// lets the client see the reason before the close frame.
		_ = ws.WriteJSON(NewErrorMsg(err.Error()))
		c.Close(websocket.ClosePolicyViolation, err.Error())
		return nil, err
	}
	return c, nil
}

func (h *Hub) removeRoom(code string, room *Room) {
	h.mu.Lock()
	cur, ok := h.rooms[code]
	if ok && cur == room {
		delete(h.rooms, code)
		h.metrics.ActiveRooms.Dec()
		h.logger.Info("room removed", "room", code)
	}
	h.mu.Unlock()
}

// CleanupStaleRooms closes rooms with no activity, which is what the original
// map-only delete failed to do.
func (h *Hub) CleanupStaleRooms(maxAge time.Duration) int {
	h.mu.Lock()
	var stale []*Room
	for _, room := range h.rooms {
		if room.IsStale(maxAge) {
			stale = append(stale, room)
		}
	}
	h.mu.Unlock()

	for _, room := range stale {
		room.Close("room expired")
	}
	return len(stale)
}

// RunCleanup starts the periodic housekeeping loop. The returned stop function
// is idempotent and waits for the loop to exit.
func (h *Hub) RunCleanup(interval time.Duration) (stop func()) {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-ticker.C:
				h.CleanupStaleRooms(h.cfg.RoomTTL)
				h.tickets.Cleanup(now)
				h.limiter.Cleanup(now, 10*time.Minute)
				h.resume.Cleanup(now)
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(done) })
		<-stopped
	}
}

// Shutdown closes every room and stops accepting new work.
func (h *Hub) Shutdown() {
	h.mu.Lock()
	rooms := make([]*Room, 0, len(h.rooms))
	for _, r := range h.rooms {
		rooms = append(rooms, r)
	}
	h.mu.Unlock()
	for _, r := range rooms {
		r.Close("server shutdown")
	}
}
