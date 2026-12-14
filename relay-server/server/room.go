package server

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// Room holds at most one sender and one receiver. All connection lifecycle is
// owned by the room; a room with no connections is removed from the Hub.
type Room struct {
	code string
	hub  *Hub

	mu           sync.Mutex
	sender       *Conn
	receiver     *Conn
	closed       bool
	lastActivity atomic.Int64

	tracker *TransferTracker
	aborted map[string]bool
}

func newRoom(code string, hub *Hub) *Room {
	r := &Room{
		code:    code,
		hub:     hub,
		tracker: NewTransferTracker(hub.cfg.MaxTransferSize),
		aborted: make(map[string]bool),
	}
	r.lastActivity.Store(time.Now().UnixNano())
	return r
}

func (r *Room) Code() string { return r.code }

func (r *Room) touch() {
	r.lastActivity.Store(time.Now().UnixNano())
}

func (r *Room) IsStale(maxAge time.Duration) bool {
	return time.Since(time.Unix(0, r.lastActivity.Load())) > maxAge
}

func (r *Room) HasFreeRole(role string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	if role == "sender" {
		return r.sender == nil
	}
	if role == "receiver" {
		return r.receiver == nil
	}
	return false
}

// Join assigns a role and announces peer presence. It must be called before
// Conn.run.
func (r *Room) Join(role string, c *Conn) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrRoomClosed
	}
	switch role {
	case "sender":
		if r.sender != nil {
			r.mu.Unlock()
			return ErrRoleAlreadyTaken
		}
		r.sender = c
	case "receiver":
		if r.receiver != nil {
			r.mu.Unlock()
			return ErrRoleAlreadyTaken
		}
		r.receiver = c
	default:
		r.mu.Unlock()
		return ErrInvalidRole
	}
	r.touch()
	bothPresent := r.sender != nil && r.receiver != nil
	peer := r.peerLocked(c)
	r.mu.Unlock()

	c.enqueueJSON(NewRoomJoinedMsg(r.code, role, c.Protocol()))
	if bothPresent {
		c.enqueueJSON(NewPeerJoinedMsg())
		if peer != nil {
			peer.enqueueJSON(NewPeerJoinedMsg())
		}
	}
	r.hub.logger.Info("room join", "room", r.code, "role", role, "conn_id", c.id)
	return nil
}

func (r *Room) peerLocked(c *Conn) *Conn {
	if c == r.sender {
		return r.receiver
	}
	return r.sender
}

func (r *Room) peerOf(c *Conn) *Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	return r.peerLocked(c)
}

// leave removes a connection from the room, notifies the peer, and removes the
// room once both sides are gone. It is called by Conn.Close.
func (r *Room) leave(c *Conn) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	if r.sender == c {
		r.sender = nil
	} else if r.receiver == c {
		r.receiver = nil
	} else {
		r.mu.Unlock()
		return
	}
	peer := r.peerLocked(c)
	r.mu.Unlock()

	if peer != nil {
		peer.enqueueJSON(NewPeerLeftMsg())
	}
	// Keep the now-empty room until the inactivity TTL. A simultaneous
	// disconnect must not destroy the resume state before either side can
	// reclaim its role with a fresh ticket.
	r.hub.logger.Info("room leave", "room", r.code, "role", c.role, "conn_id", c.id)
}

// Close terminates both connections and removes the room. It is idempotent.
func (r *Room) Close(reason string) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	sender, receiver := r.sender, r.receiver
	r.sender, r.receiver = nil, nil
	r.mu.Unlock()

	r.hub.removeRoom(r.code, r)
	if sender != nil {
		sender.Close(websocket.CloseGoingAway, reason)
	}
	if receiver != nil {
		receiver.Close(websocket.CloseGoingAway, reason)
	}
}

func (r *Room) forwardData(from *Conn, data []byte, byteCount int) bool {
	target := r.peerOf(from)
	if target == nil {
		return true
	}
	direction := "s2r"
	if from.role == "receiver" {
		direction = "r2s"
	}
	if !target.enqueue(websocket.BinaryMessage, data) {
		r.disconnectSlowConsumer(target)
		return true
	}
	if byteCount > 0 {
		r.hub.metrics.BytesRelayed.WithLabelValues(direction).Add(float64(byteCount))
	}
	return true
}

func (r *Room) forwardControl(from *Conn, raw []byte, kind string) {
	target := r.peerOf(from)
	if target == nil {
		return
	}
	r.hub.metrics.IncMessage(kind)
	if !target.enqueue(websocket.TextMessage, raw) {
		r.disconnectSlowConsumer(target)
	}
}

func (r *Room) forwardControlMsg(from *Conn, msg RelayServerMessage) {
	b, err := json.Marshal(msg)
	if err != nil {
		r.hub.logger.Error("marshal forward failed", "room", r.code, "error", err)
		return
	}
	r.forwardControl(from, b, msg.Type)
}

func (r *Room) disconnectSlowConsumer(c *Conn) {
	r.hub.metrics.SlowConsumerDisconnects.Inc()
	c.logger.Warn("slow consumer disconnected: send queue full")
	c.Close(websocket.ClosePolicyViolation, "slow consumer")
}

// handleFrame processes one inbound frame. Returning false closes the reader.
func (r *Room) handleFrame(c *Conn, messageType int, data []byte) bool {
	r.touch()

	if messageType == websocket.BinaryMessage {
		if c.Protocol() < ProtocolV2 {
			c.enqueueJSON(NewErrorMsg("binary frames require protocol=2"))
			return false
		}
		h, err := ParseDataFrame(data)
		if err != nil {
			c.logger.Warn("invalid data frame", "error", err)
			return false
		}
		id := UUIDString(h.TransferID)
		if r.isAborted(id) {
			return true
		}
		if err := r.tracker.TrackData(id, int(h.PayloadLen)); err != nil {
			r.abortTransfer(id)
			return true
		}
		r.hub.resume.Touch(id)
		r.hub.resume.AddBytes(id, int(h.PayloadLen))
		r.hub.metrics.IncMessage("DATA")
		return r.forwardData(c, data, int(h.PayloadLen))
	}

	var msg RelayServerMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		c.logger.Warn("invalid control frame", "error", err)
		return true
	}
	r.hub.metrics.IncMessage(msg.Type)

	switch msg.Type {
	case "FILE_INFO":
		if c.role != "sender" {
			c.enqueueJSON(NewErrorMsg("only the sender may announce a file"))
			return true
		}
		return r.handleFileInfo(c, msg)

	case "FILE_CHUNK":
		if c.role != "sender" {
			c.enqueueJSON(NewErrorMsg("only the sender may send file chunks"))
			return true
		}
		if r.isAborted(msg.TransferID) {
			return true
		}
		n, err := r.tracker.TrackControl(msg)
		if err != nil {
			r.abortTransfer(msg.TransferID)
			return true
		}
		r.hub.resume.AddBytes(msg.TransferID, n)
		r.forwardControl(c, data, msg.Type)
		if n > 0 {
			direction := "s2r"
			if c.role == "receiver" {
				direction = "r2s"
			}
			r.hub.metrics.BytesRelayed.WithLabelValues(direction).Add(float64(n))
		}
		return true

	case "FILE_ACK":
		if c.role != "receiver" {
			c.enqueueJSON(NewErrorMsg("only the receiver may acknowledge chunks"))
			return true
		}
		acked, bytesRelayed, complete, ok := r.hub.resume.AckThrough(msg.TransferID, msg.ChunkIndex)
		if ok && complete {
			r.tracker.Cleanup(msg.TransferID)
			r.hub.resume.Complete(msg.TransferID)
		}
		c.logger.Debug("ack", "transfer_id", msg.TransferID, "through", msg.ChunkIndex, "acked", acked, "bytes", bytesRelayed, "complete", complete)
		r.forwardControl(c, data, msg.Type)
		return true

	case "FILE_ERROR":
		r.forwardControl(c, data, msg.Type)
		return true

	case "RESUME_REQUEST":
		r.handleResumeRequest(c, msg)
		return true

	default:
		r.forwardControl(c, data, msg.Type)
		return true
	}
}

func (r *Room) handleFileInfo(c *Conn, msg RelayServerMessage) bool {
	if r.isAborted(msg.TransferID) {
		return true
	}
	idBytes, err := ParseUUID(msg.TransferID)
	if err != nil {
		c.enqueueJSON(NewErrorMsg("invalid transferId"))
		return true
	}
	msg.TransferID = UUIDString(idBytes)
	r.tracker.Reset(msg.TransferID)
	if c.Protocol() >= ProtocolV2 {
		st, err := r.hub.resume.Create(r.code, msg.TransferID, msg.FileName, msg.FileType, msg.FileSize, msg.TotalChunks, c.IPHash())
		if err != nil {
			c.logger.Warn("reject FILE_INFO", "error", err)
			c.enqueueJSON(NewErrorMsg("invalid FILE_INFO: " + err.Error()))
			return true
		}
		msg.Token = st.Token
		msg.ExpiresAt = st.TokenExpiry.Unix()
	}
	msg.ProtocolVersion = c.Protocol()
	r.hub.logger.Info("transfer start",
		"room", r.code, "transfer_id", msg.TransferID,
		"file_name", msg.FileName, "file_size", msg.FileSize,
		"total_chunks", msg.TotalChunks, "protocol", c.Protocol(),
	)
	r.forwardControlMsg(c, msg)
	return true
}

func (r *Room) handleResumeRequest(c *Conn, msg RelayServerMessage) {
	if err := r.hub.resume.ValidateResumeToken(msg.Token, msg.TransferID, r.code); err != nil {
		r.hub.metrics.IncMessage("RESUME_REQUEST_REJECTED")
		c.enqueueJSON(NewErrorMsg("invalid resume token"))
		return
	}
	have, total, expiresAt, ok := r.hub.resume.ResumeInfo(msg.TransferID)
	if !ok {
		c.enqueueJSON(NewErrorMsg("transfer not found"))
		return
	}
	r.hub.metrics.ResumeRequests.Inc()
	state := NewResumeStateMsg(msg.TransferID, have, int64(total), expiresAt)
	c.enqueueJSON(state)
	if peer := r.peerOf(c); peer != nil {
		peer.enqueueJSON(state)
	}
	r.hub.logger.Info("resume requested", "room", r.code, "transfer_id", msg.TransferID, "conn_id", c.id)
}

func (r *Room) isAborted(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.aborted[id]
}

func (r *Room) abortTransfer(id string) {
	r.mu.Lock()
	if r.aborted[id] {
		r.mu.Unlock()
		return
	}
	r.aborted[id] = true
	sender, receiver := r.sender, r.receiver
	r.mu.Unlock()

	received := r.tracker.Received(id)
	msg := NewTransferLimitExceededMsg(r.tracker.MaxSize(), received, id)
	if sender != nil {
		sender.enqueueJSON(msg)
	}
	if receiver != nil {
		receiver.enqueueJSON(msg)
	}
	r.hub.logger.Warn("transfer limit exceeded",
		"room", r.code, "transfer_id", id, "limit", r.tracker.MaxSize(), "received", received)
	r.hub.resume.Fail(id, "transfer size limit exceeded")

	// Give the writer pump a moment to flush the termination message before
	// closing both sides; the whole room is unsafe after the limit breach.
	time.AfterFunc(750*time.Millisecond, func() {
		r.Close("transfer limit exceeded")
	})
}
