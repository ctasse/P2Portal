package server

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type pair struct {
	room     string
	sender   *websocket.Conn
	receiver *websocket.Conn
}

func setupPair(t *testing.T, rig *testRig) pair {
	t.Helper()
	room := rig.createRoom(t)
	receiverTicket, status := rig.claimTicket(t, room.RoomCode, "receiver")
	if status != http.StatusOK {
		t.Fatalf("claim receiver ticket status %d", status)
	}
	sender := rig.dialOK(t, room.RoomCode, "sender", room.Ticket)
	readJSONType(t, sender, "ROOM_JOINED")
	receiver := rig.dialOK(t, room.RoomCode, "receiver", receiverTicket)
	readJSONType(t, receiver, "ROOM_JOINED")
	readJSONType(t, receiver, "PEER_JOINED")
	readJSONType(t, sender, "PEER_JOINED")
	return pair{room: room.RoomCode, sender: sender, receiver: receiver}
}

func TestHTTPIntegrationRelayAndHistory(t *testing.T) {
	rig := newTestRig(t, nil)
	p := setupPair(t, rig)
	id := testTransferID(t)

	info := announceFile(t, p, id, 15, 3)
	if info.Token == "" {
		t.Fatal("server did not inject a resume token")
	}
	if info.ProtocolVersion != 2 {
		t.Fatalf("protocol = %d, want 2", info.ProtocolVersion)
	}

	payloads := [][]byte{[]byte("aaaaa"), []byte("bbbbb"), []byte("ccccc")}
	for i, payload := range payloads {
		frame := EncodeDataFrame(FrameHeader{
			TransferID: id, ChunkIndex: uint32(i), TotalChunks: 3, Flags: FlagResend,
		}, payload)
		if err := p.sender.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
		got := readBinary(t, p.receiver)
		if string(got[DataHeaderSize:]) != string(payload) {
			t.Fatalf("payload %d mismatch", i)
		}
	}

	writeWSJSON(t, p.receiver, RelayServerMessage{Type: "FILE_ACK", TransferID: UUIDString(id), ChunkIndex: 2, TotalChunks: 3})
	var ack RelayServerMessage
	if !readJSON(t, p.sender, &ack) || ack.Type != "FILE_ACK" {
		t.Fatalf("sender did not receive ACK: %+v", ack)
	}

	rec := getTransferJSON(t, rig, UUIDString(id))
	if rec.Status != "complete" {
		t.Fatalf("status = %q, want complete", rec.Status)
	}
	if rec.BytesRelayed != 15 {
		t.Fatalf("bytes = %d, want 15", rec.BytesRelayed)
	}
	if rec.ChunksAcked != 3 {
		t.Fatalf("chunks acked = %d, want 3", rec.ChunksAcked)
	}
}

func announceFile(t *testing.T, p pair, id [16]byte, fileSize, total int64) RelayServerMessage {
	t.Helper()
	writeWSJSON(t, p.sender, RelayServerMessage{
		Type:        "FILE_INFO",
		TransferID:  UUIDString(id),
		FileName:    "test.bin",
		FileType:    "application/octet-stream",
		FileSize:    fileSize,
		TotalChunks: total,
	})
	var info RelayServerMessage
	if !readJSON(t, p.receiver, &info) || info.Type != "FILE_INFO" {
		t.Fatalf("receiver missing FILE_INFO: %+v", info)
	}
	return info
}

func getTransferJSON(t *testing.T, rig *testRig, id string) storeTransfer {
	t.Helper()
	resp, err := http.Get(rig.server.URL + "/api/v1/transfers/" + id)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get transfer status %d", resp.StatusCode)
	}
	var out storeTransfer
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

type storeTransfer struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	BytesRelayed int64  `json:"bytesRelayed"`
	ChunksAcked  int64  `json:"chunksAcked"`
	TotalChunks  int64  `json:"totalChunks"`
}

func TestRelayTransferLimitClosesBothSides(t *testing.T) {
	rig := newTestRig(t, func(c *Config) { c.MaxTransferSize = 10 })
	p := setupPair(t, rig)
	id := testTransferID(t)
	announceFile(t, p, id, 16, 2)

	frame0 := EncodeDataFrame(FrameHeader{TransferID: id, ChunkIndex: 0, TotalChunks: 2}, []byte("12345678"))
	if err := p.sender.WriteMessage(websocket.BinaryMessage, frame0); err != nil {
		t.Fatal(err)
	}
	readBinary(t, p.receiver)

	frame1 := EncodeDataFrame(FrameHeader{TransferID: id, ChunkIndex: 1, TotalChunks: 2}, []byte("12345678"))
	if err := p.sender.WriteMessage(websocket.BinaryMessage, frame1); err != nil {
		t.Fatal(err)
	}

	limitSender := readJSONType(t, p.sender, "TRANSFER_LIMIT_EXCEEDED")
	limitReceiver := readJSONType(t, p.receiver, "TRANSFER_LIMIT_EXCEEDED")
	if limitSender.Limit != 10 || limitReceiver.Limit != 10 {
		t.Fatalf("unexpected limit messages %+v %+v", limitSender, limitReceiver)
	}
	if limitSender.Received != 16 {
		t.Fatalf("received = %d, want 16", limitSender.Received)
	}

	// Both connections must close shortly after the termination message.
	assertClosedSoon(t, p.sender)
	assertClosedSoon(t, p.receiver)
}

func assertClosedSoon(t *testing.T, c *websocket.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
	}
}

func TestRelaySlowConsumerDisconnect(t *testing.T) {
	rig := newTestRig(t, func(c *Config) {
		c.SendQueue = 2
		c.MaxTransferSize = 100 * 1024 * 1024
	})
	p := setupPair(t, rig)
	id := testTransferID(t)
	const chunks = 300
	const chunkSize = 256 * 1024
	announceFile(t, p, id, chunks*chunkSize, chunks)

	stop := make(chan struct{})
	writeErr := make(chan error, 1)
	go func() {
		payload := make([]byte, chunkSize)
		for i := 0; i < chunks; i++ {
			select {
			case <-stop:
				writeErr <- nil
				return
			default:
			}
			frame := EncodeDataFrame(FrameHeader{
				TransferID: id, ChunkIndex: uint32(i), TotalChunks: chunks,
			}, payload)
			_ = p.sender.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := p.sender.WriteMessage(websocket.BinaryMessage, frame); err != nil {
				writeErr <- err
				return
			}
		}
		writeErr <- nil
	}()

	// The receiver intentionally never reads. The relay must detect the full
	// queue and disconnect it, notifying the sender.
	readJSONType(t, p.sender, "PEER_LEFT")
	close(stop)
	select {
	case <-writeErr:
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not stop")
	}
}

func TestRelayResumeFlow(t *testing.T) {
	rig := newTestRig(t, nil)
	p := setupPair(t, rig)
	id := testTransferID(t)
	info := announceFile(t, p, id, 20, 4)
	if info.Token == "" {
		t.Fatal("missing resume token")
	}

	sendFrame := func(chunk int, body string) {
		t.Helper()
		frame := EncodeDataFrame(FrameHeader{TransferID: id, ChunkIndex: uint32(chunk), TotalChunks: 4}, []byte(body))
		if err := p.sender.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
		readBinary(t, p.receiver)
	}
	sendFrame(0, "aaaaa")
	sendFrame(1, "bbbbb")
	writeWSJSON(t, p.receiver, RelayServerMessage{Type: "FILE_ACK", TransferID: UUIDString(id), ChunkIndex: 1, TotalChunks: 4})
	readJSONType(t, p.sender, "FILE_ACK")

	// Force a receiver disconnect, then reconnect and resume.
	p.receiver.Close()
	readJSONType(t, p.sender, "PEER_LEFT")

	newTicket, status := rig.claimTicket(t, p.room, "receiver")
	if status != http.StatusOK {
		t.Fatalf("claim reconnect ticket status %d", status)
	}
	receiver := rig.dialOK(t, p.room, "receiver", newTicket)
	readJSONType(t, receiver, "ROOM_JOINED")
	readJSONType(t, receiver, "PEER_JOINED")
	readJSONType(t, p.sender, "PEER_JOINED")

	writeWSJSON(t, receiver, RelayServerMessage{Type: "RESUME_REQUEST", TransferID: UUIDString(id), Token: info.Token})
	stateForReceiver := readJSONType(t, receiver, "RESUME_STATE")
	stateForSender := readJSONType(t, p.sender, "RESUME_STATE")
	if stateForReceiver.TotalChunks != 4 || stateForSender.TotalChunks != 4 {
		t.Fatalf("unexpected totalChunks: %+v %+v", stateForReceiver, stateForSender)
	}
	for _, msg := range []RelayServerMessage{stateForReceiver, stateForSender} {
		got, err := BitmapFromBase64(msg.Have, 4)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Has(0) || !got.Has(1) || got.Has(2) || got.Has(3) {
			t.Fatalf("unexpected bitmap %v", got.MissingChunks())
		}
	}

	resumeFrame := func(chunk int, body string) {
		t.Helper()
		frame := EncodeDataFrame(FrameHeader{
			TransferID: id, ChunkIndex: uint32(chunk), TotalChunks: 4, Flags: FlagResend,
		}, []byte(body))
		if err := p.sender.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
		readBinary(t, receiver)
	}
	resumeFrame(2, "ccccc")
	resumeFrame(3, "ddddd")
	writeWSJSON(t, receiver, RelayServerMessage{Type: "FILE_ACK", TransferID: UUIDString(id), ChunkIndex: 3, TotalChunks: 4})
	readJSONType(t, p.sender, "FILE_ACK")

	rec := getTransferJSON(t, rig, UUIDString(id))
	if rec.Status != "complete" || rec.BytesRelayed != 20 || rec.ChunksAcked != 4 {
		t.Fatalf("unexpected final record %+v", rec)
	}
}

func TestTicketReplayRejectedHTTP(t *testing.T) {
	rig := newTestRig(t, nil)
	room := rig.createRoom(t)
	c := rig.dialOK(t, room.RoomCode, "sender", room.Ticket)
	readJSONType(t, c, "ROOM_JOINED")
	c.Close()

	_, resp, err := rig.dial(t, room.RoomCode, "sender", room.Ticket)
	if err == nil {
		t.Fatal("replayed ticket unexpectedly accepted")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("status = %d, want 401", status)
	}
	resp.Body.Close()
}

func TestStaleRoomCleanupClosesConnection(t *testing.T) {
	rig := newTestRig(t, nil)
	room := rig.createRoom(t)
	c := rig.dialOK(t, room.RoomCode, "sender", room.Ticket)
	readJSONType(t, c, "ROOM_JOINED")

	rig.hub.mu.Lock()
	r := rig.hub.rooms[room.RoomCode]
	rig.hub.mu.Unlock()
	if r == nil {
		t.Fatal("room not registered")
	}
	r.lastActivity.Store(time.Now().Add(-time.Hour).UnixNano())
	if n := rig.hub.CleanupStaleRooms(time.Minute); n != 1 {
		t.Fatalf("cleaned %d rooms, want 1", n)
	}
	assertClosedSoon(t, c)
	rig.hub.mu.Lock()
	_, exists := rig.hub.rooms[room.RoomCode]
	rig.hub.mu.Unlock()
	if exists {
		t.Fatal("stale room still registered")
	}
}

func TestHealthAndReady(t *testing.T) {
	rig := newTestRig(t, nil)
	for _, path := range []string{"/healthz", "/readyz"} {
		resp, err := http.Get(rig.server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status %d", path, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

func TestOriginWhitelist(t *testing.T) {
	if !OriginAllowed("http://a.example", nil) {
		t.Fatal("empty whitelist should be permissive")
	}
	allowed := []string{"https://app.example", "http://localhost:5173/"}
	if !OriginAllowed("https://app.example", allowed) || !OriginAllowed("http://localhost:5173", allowed) {
		t.Fatal("allowed origins rejected")
	}
	if OriginAllowed("https://evil.example", allowed) {
		t.Fatal("unknown origin accepted")
	}
	if !OriginAllowed("", allowed) {
		t.Fatal("non-browser client without Origin should be allowed")
	}
}

func TestRoomPersistsForResumeAfterBothDisconnect(t *testing.T) {
	rig := newTestRig(t, nil)
	p := setupPair(t, rig)
	id := testTransferID(t)
	info := announceFile(t, p, id, 20, 4)

	send := func(chunk int, body string) {
		frame := EncodeDataFrame(FrameHeader{TransferID: id, ChunkIndex: uint32(chunk), TotalChunks: 4}, []byte(body))
		if err := p.sender.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
		readBinary(t, p.receiver)
	}
	send(0, "aaaaa")
	send(1, "bbbbb")
	writeWSJSON(t, p.receiver, RelayServerMessage{Type: "FILE_ACK", TransferID: UUIDString(id), ChunkIndex: 1, TotalChunks: 4})
	readJSONType(t, p.sender, "FILE_ACK")

	// Both sides drop at once. The empty room must survive for the TTL so the
	// transfer can be resumed instead of losing the room code.
	p.sender.Close()
	p.receiver.Close()
	time.Sleep(100 * time.Millisecond)

	senderTicket, status := rig.claimTicket(t, p.room, "sender")
	if status != http.StatusOK {
		t.Fatalf("sender reconnect ticket status %d", status)
	}
	receiverTicket, status := rig.claimTicket(t, p.room, "receiver")
	if status != http.StatusOK {
		t.Fatalf("receiver reconnect ticket status %d", status)
	}
	sender := rig.dialOK(t, p.room, "sender", senderTicket)
	readJSONType(t, sender, "ROOM_JOINED")
	receiver := rig.dialOK(t, p.room, "receiver", receiverTicket)
	readJSONType(t, receiver, "ROOM_JOINED")
	readJSONType(t, receiver, "PEER_JOINED")
	readJSONType(t, sender, "PEER_JOINED")

	writeWSJSON(t, receiver, RelayServerMessage{Type: "RESUME_REQUEST", TransferID: UUIDString(id), Token: info.Token})
	state := readJSONType(t, sender, "RESUME_STATE")
	got, err := BitmapFromBase64(state.Have, 4)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Has(0) || !got.Has(1) || got.Has(2) || got.Has(3) {
		t.Fatalf("unexpected resume bitmap %v", got.MissingChunks())
	}
}
