package server

// RelayServerMessage represents a JSON control message between clients and the
// relay. Protocol v2 file payloads never use this type: only control frames
// (FILE_INFO, FILE_ACK, resume frames, ...) do.
type RelayServerMessage struct {
	Type string `json:"type"`

	// Room/role fields
	Room string `json:"room,omitempty"`
	Role string `json:"role,omitempty"`

	// Error fields
	Error string `json:"error,omitempty"`

	// Transfer limit fields
	Limit      int64  `json:"limit,omitempty"`
	Received   int64  `json:"received,omitempty"`
	TransferID string `json:"transferId,omitempty"`

	// File metadata / legacy chunk fields
	FileName    string `json:"fileName,omitempty"`
	FileType    string `json:"fileType,omitempty"`
	FileSize    int64  `json:"fileSize,omitempty"`
	TotalChunks int64  `json:"totalChunks,omitempty"`
	ChunkIndex  int64  `json:"chunkIndex,omitempty"`
	ChunkData   string `json:"chunkData,omitempty"`

	// Resume fields
	Token           string `json:"token,omitempty"`
	Have            string `json:"have,omitempty"`
	ExpiresAt       int64  `json:"expiresAt,omitempty"`
	ProtocolVersion int    `json:"protocol,omitempty"`
}

func NewRoomJoinedMsg(room, role string, protocol int) RelayServerMessage {
	return RelayServerMessage{Type: "ROOM_JOINED", Room: room, Role: role, ProtocolVersion: protocol}
}

func NewPeerJoinedMsg() RelayServerMessage {
	return RelayServerMessage{Type: "PEER_JOINED"}
}

func NewPeerLeftMsg() RelayServerMessage {
	return RelayServerMessage{Type: "PEER_LEFT"}
}

func NewErrorMsg(err string) RelayServerMessage {
	return RelayServerMessage{Type: "ERROR", Error: err}
}

func NewTransferLimitExceededMsg(limit, received int64, transferID string) RelayServerMessage {
	return RelayServerMessage{
		Type:       "TRANSFER_LIMIT_EXCEEDED",
		Limit:      limit,
		Received:   received,
		TransferID: transferID,
	}
}

func NewResumeStateMsg(transferID, have string, totalChunks, expiresAt int64) RelayServerMessage {
	return RelayServerMessage{
		Type:        "RESUME_STATE",
		TransferID:  transferID,
		Have:        have,
		TotalChunks: totalChunks,
		ExpiresAt:   expiresAt,
	}
}
