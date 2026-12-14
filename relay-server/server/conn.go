package server

import (
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	readLimit  = 1 << 20 // control JSON and one data frame
	writeWait  = 10 * time.Second
	pongWait   = 60 * time.Second
	pingPeriod = 45 * time.Second
)

type outbound struct {
	messageType int
	data        []byte
}

// Conn wraps a WebSocket with the single-writer invariant: every write goes
// through writePump via the bounded send queue. enqueue never blocks, so a slow
// consumer cannot stall the sender's read loop.
type Conn struct {
	ws        *websocket.Conn
	send      chan outbound
	done      chan struct{}
	closeOnce sync.Once

	room     *Room
	role     string
	id       string
	protocol int
	ip       string
	ipHash   string
	hub      *Hub
	logger   *slog.Logger
}

func newConn(ws *websocket.Conn, room *Room, role string, protocol int, ip, ipHash string, hub *Hub, logger *slog.Logger) *Conn {
	id, err := randomHex(8)
	if err != nil {
		id = "unknown"
	}
	c := &Conn{
		ws:       ws,
		send:     make(chan outbound, hub.cfg.SendQueue),
		done:     make(chan struct{}),
		room:     room,
		role:     role,
		id:       id,
		protocol: protocol,
		ip:       ip,
		ipHash:   ipHash,
		hub:      hub,
		logger:   logger.With("conn_id", id, "room", room.Code(), "role", role),
	}
	hub.metrics.ActiveConnections.WithLabelValues(role).Inc()
	c.logger.Debug("connection established", "protocol", protocol)
	return c
}

// run starts the writer and blocks in the reader until the connection closes.
func (c *Conn) run() {
	go c.writePump()
	c.readPump()
}

func (c *Conn) readPump() {
	defer c.Close(websocket.CloseNormalClosure, "read loop ended")
	c.ws.SetReadLimit(readLimit)
	_ = c.ws.SetReadDeadline(time.Now().Add(pongWait))
	c.ws.SetPongHandler(func(string) error {
		_ = c.ws.SetReadDeadline(time.Now().Add(pongWait))
		c.room.touch()
		return nil
	})

	for {
		messageType, data, err := c.ws.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseNormalClosure) {
				c.logger.Info("read error", "error", err)
			}
			return
		}
		if !c.room.handleFrame(c, messageType, data) {
			return
		}
	}
}

func (c *Conn) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-c.done:
			return
		case out := <-c.send:
			_ = c.ws.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.ws.WriteMessage(out.messageType, out.data); err != nil {
				c.logger.Debug("write error", "error", err)
				c.Close(websocket.CloseAbnormalClosure, "write failed")
				return
			}
		case <-ticker.C:
			if err := c.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeWait)); err != nil {
				c.Close(websocket.CloseAbnormalClosure, "ping failed")
				return
			}
		}
	}
}

// enqueue returns false when the queue is full or the connection is closing.
func (c *Conn) enqueue(messageType int, data []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.send <- outbound{messageType: messageType, data: data}:
		return true
	case <-c.done:
		return false
	default:
		return false
	}
}

func (c *Conn) enqueueJSON(msg RelayServerMessage) bool {
	b, err := json.Marshal(msg)
	if err != nil {
		c.logger.Error("marshal control message failed", "error", err)
		return false
	}
	return c.enqueue(websocket.TextMessage, b)
}

// Close is idempotent and safe to call from either pump or from a peer's
// cleanup path.
func (c *Conn) Close(code int, reason string) {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.ws.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(code, reason), time.Now().Add(250*time.Millisecond))
		_ = c.ws.Close()
		if c.room != nil {
			c.room.leave(c)
		}
		c.hub.metrics.ActiveConnections.WithLabelValues(c.role).Dec()
		c.hub.limiter.ReleaseConn(c.ip)
		c.logger.Debug("connection closed", "code", code, "reason", reason)
	})
}

func (c *Conn) RemoteIP() string { return c.ip }
func (c *Conn) IPHash() string   { return c.ipHash }
func (c *Conn) Role() string     { return c.role }
func (c *Conn) Protocol() int    { return c.protocol }
