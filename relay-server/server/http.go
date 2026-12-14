package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"p2portal/relay-server/store"
)

var roomCodeRegex = regexp.MustCompile(`^\d{6}$`)

// HTTPHandler wires the public relay endpoint, admission API, history API, and
// health probes.
type HTTPHandler struct {
	hub      *Hub
	cfg      *Config
	logger   *slog.Logger
	upgrader websocket.Upgrader
}

func NewHTTPHandler(hub *Hub, cfg *Config, logger *slog.Logger) *HTTPHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &HTTPHandler{
		hub:    hub,
		cfg:    cfg,
		logger: logger,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			// Origin is enforced by OriginAllowed before the upgrade.
			CheckOrigin: func(*http.Request) bool { return true },
		},
	}
}

func (h *HTTPHandler) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", h.handleWS)
	mux.HandleFunc("POST /api/v1/rooms", h.handleCreateRoom)
	mux.HandleFunc("POST /api/v1/rooms/{code}/tickets", h.handleIssueTicket)
	mux.HandleFunc("GET /api/v1/transfers", h.handleListTransfers)
	mux.HandleFunc("GET /api/v1/transfers/{id}", h.handleGetTransfer)
	mux.HandleFunc("GET /api/v1/stats/summary", h.handleSummary)
	mux.HandleFunc("GET /healthz", h.handleHealthz)
	mux.HandleFunc("GET /health", h.handleHealthz)
	mux.HandleFunc("GET /readyz", h.handleReadyz)
	return h.withCORS(mux)
}

func (h *HTTPHandler) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && OriginAllowed(origin, h.cfg.AllowedOrigins) {
			if len(h.cfg.AllowedOrigins) == 0 {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *HTTPHandler) handleWS(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	now := time.Now()
	origin := r.Header.Get("Origin")

	roomCode := r.URL.Query().Get("room")
	role := r.URL.Query().Get("role")
	protocol := ProtocolV1
	if p := r.URL.Query().Get("protocol"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || (n != ProtocolV1 && n != ProtocolV2) {
			w.WriteHeader(http.StatusUpgradeRequired)
			fmt.Fprint(w, "unsupported protocol")
			return
		}
		protocol = n
	}

	if !roomCodeRegex.MatchString(roomCode) || (role != "sender" && role != "receiver") {
		h.reject(w, ip, http.StatusBadRequest, "bad_request", "invalid room code or role")
		return
	}
	if !OriginAllowed(origin, h.cfg.AllowedOrigins) {
		h.reject(w, ip, http.StatusForbidden, "origin", "origin not allowed")
		return
	}
	if ok, reason := h.hub.limiter.Allow(ip, now); !ok {
		h.hub.metrics.RateLimited.Inc()
		h.hub.metrics.JoinFailures.WithLabelValues(reason).Inc()
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, "rate limited")
		return
	}

	ticket := r.URL.Query().Get("ticket")
	if ticket == "" {
		h.hub.metrics.JoinFailures.WithLabelValues("ticket_missing").Inc()
		h.hub.limiter.RecordFailure(ip, now)
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, "missing ticket")
		return
	}
	if err := h.hub.tickets.Verify(ticket, roomCode, role, now); err != nil {
		h.hub.limiter.RecordFailure(ip, now)
		reason, status := ticketFailure(err)
		h.hub.metrics.JoinFailures.WithLabelValues(reason).Inc()
		w.WriteHeader(status)
		fmt.Fprint(w, reason)
		return
	}

	if !h.hub.RoomExists(roomCode) {
		h.hub.metrics.JoinFailures.WithLabelValues("room_missing").Inc()
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, "room not found")
		return
	}
	if !h.hub.HasFreeRole(roomCode, role) {
		h.hub.metrics.JoinFailures.WithLabelValues("role_taken").Inc()
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, "role already taken")
		return
	}

	if !h.hub.limiter.AcquireConn(ip, now) {
		h.hub.metrics.RateLimited.Inc()
		h.hub.metrics.JoinFailures.WithLabelValues("conn_limit").Inc()
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, "too many connections")
		return
	}

	ws, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		h.hub.limiter.ReleaseConn(ip)
		h.hub.metrics.JoinFailures.WithLabelValues("upgrade").Inc()
		h.logger.Info("websocket upgrade failed", "error", err, "ip", ip)
		return
	}

	c, err := h.hub.Join(roomCode, role, ws, protocol, ip, HashIP(ip, h.cfg.IPHashSalt))
	if err != nil {
		if c == nil {
			h.hub.limiter.ReleaseConn(ip)
			_ = ws.Close()
		}
		reason := "join"
		if errors.Is(err, ErrRoleAlreadyTaken) {
			reason = "role_taken"
		} else if errors.Is(err, ErrInvalidRoom) {
			reason = "room_missing"
		}
		h.hub.metrics.JoinFailures.WithLabelValues(reason).Inc()
		return
	}

	h.hub.limiter.ResetFailures(ip)
	c.run()
}

func (h *HTTPHandler) handleCreateRoom(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if ok, reason := h.hub.limiter.Allow(ip, time.Now()); !ok {
		h.hub.metrics.RateLimited.Inc()
		h.hub.metrics.JoinFailures.WithLabelValues(reason).Inc()
		writeJSONError(w, http.StatusTooManyRequests, "rate limited")
		return
	}
	code, err := h.hub.CreateRoom(time.Now())
	if err != nil {
		h.logger.Error("create room failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not allocate room")
		return
	}
	now := time.Now()
	ticket, exp, err := h.hub.tickets.Issue(code, "sender", now)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not issue ticket")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"roomCode":  code,
		"role":      "sender",
		"ticket":    ticket,
		"expiresAt": exp.UTC().Format(time.RFC3339),
		"protocol":  ProtocolV2,
	})
}

func (h *HTTPHandler) handleIssueTicket(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if ok, reason := h.hub.limiter.Allow(ip, time.Now()); !ok {
		h.hub.metrics.RateLimited.Inc()
		h.hub.metrics.JoinFailures.WithLabelValues(reason).Inc()
		writeJSONError(w, http.StatusTooManyRequests, "rate limited")
		return
	}
	code := r.PathValue("code")
	if !roomCodeRegex.MatchString(code) {
		writeJSONError(w, http.StatusBadRequest, "invalid room code")
		return
	}
	var body struct {
		Role string `json:"role"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Role == "" {
		body.Role = "receiver"
	}
	if body.Role != "sender" && body.Role != "receiver" {
		writeJSONError(w, http.StatusBadRequest, "invalid role")
		return
	}
	if !h.hub.RoomExists(code) {
		// Count misses toward the anti-enumeration backoff.
		h.hub.limiter.RecordFailure(ip, time.Now())
		writeJSONError(w, http.StatusNotFound, "room not found")
		return
	}
	if !h.hub.HasFreeRole(code, body.Role) {
		writeJSONError(w, http.StatusConflict, "role already taken")
		return
	}
	now := time.Now()
	ticket, exp, err := h.hub.tickets.Issue(code, body.Role, now)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not issue ticket")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"roomCode":  code,
		"role":      body.Role,
		"ticket":    ticket,
		"expiresAt": exp.UTC().Format(time.RFC3339),
		"protocol":  ProtocolV2,
	})
}

func (h *HTTPHandler) handleListTransfers(w http.ResponseWriter, r *http.Request) {
	if h.hub.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "storage unavailable")
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	f := store.ListFilter{
		Status: q.Get("status"),
		Limit:  limit,
		Cursor: q.Get("cursor"),
	}
	var err error
	if f.From, err = parseOptionalTime(q.Get("from")); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid from")
		return
	}
	if f.To, err = parseOptionalTime(q.Get("to")); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid to")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	res, err := h.hub.store.ListTransfers(ctx, f)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *HTTPHandler) handleGetTransfer(w http.ResponseWriter, r *http.Request) {
	if h.hub.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "storage unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	t, err := h.hub.store.GetTransfer(ctx, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		writeJSONError(w, http.StatusNotFound, "transfer not found")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "storage error")
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (h *HTTPHandler) handleSummary(w http.ResponseWriter, r *http.Request) {
	if h.hub.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "storage unavailable")
		return
	}
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}
	since := time.Unix(0, 0)
	if window != "all" {
		d, err := time.ParseDuration(window)
		if err != nil || d <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid window")
			return
		}
		since = time.Now().Add(-d)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	sum, err := h.hub.store.Summary(ctx, since)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "storage error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"window": window, "since": since.UTC().Format(time.RFC3339), "summary": sum})
}

func (h *HTTPHandler) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func (h *HTTPHandler) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if len(h.cfg.TicketSecret) == 0 || h.cfg.IPHashSalt == "" {
		writeJSONError(w, http.StatusServiceUnavailable, "secrets not loaded")
		return
	}
	if h.hub.store != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := h.hub.store.Ping(ctx); err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "storage unavailable")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (h *HTTPHandler) reject(w http.ResponseWriter, ip string, status int, reason, msg string) {
	h.hub.metrics.JoinFailures.WithLabelValues(reason).Inc()
	if status == http.StatusTooManyRequests {
		h.hub.metrics.RateLimited.Inc()
	}
	w.WriteHeader(status)
	fmt.Fprint(w, msg)
}

func ticketFailure(err error) (string, int) {
	switch {
	case errors.Is(err, ErrTicketExpired):
		return "ticket_expired", http.StatusUnauthorized
	case errors.Is(err, ErrTicketUsed):
		return "ticket_used", http.StatusUnauthorized
	case errors.Is(err, ErrTicketMismatch):
		return "ticket_mismatch", http.StatusForbidden
	default:
		return "ticket_invalid", http.StatusUnauthorized
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func parseOptionalTime(v string) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return &t, nil
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		// Accept unix seconds and unix milliseconds.
		if n > 1_000_000_000_000 {
			t := time.UnixMilli(n)
			return &t, nil
		}
		t := time.Unix(n, 0)
		return &t, nil
	}
	return nil, fmt.Errorf("invalid time %q", v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": strings.TrimSpace(msg)})
}
