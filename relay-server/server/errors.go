package server

import "errors"

var (
	ErrRoleAlreadyTaken      = errors.New("role already taken")
	ErrInvalidRoom           = errors.New("invalid room code")
	ErrInvalidRole           = errors.New("invalid role")
	ErrRoomClosed            = errors.New("room closed")
	ErrTransferLimitExceeded = errors.New("transfer size limit exceeded")
)
