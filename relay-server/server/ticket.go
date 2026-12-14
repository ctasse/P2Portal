package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

var (
	ErrTicketInvalid  = errors.New("ticket signature invalid")
	ErrTicketExpired  = errors.New("ticket expired")
	ErrTicketMismatch = errors.New("ticket room/role mismatch")
	ErrTicketUsed     = errors.New("ticket already used")
)

type ticketPayload struct {
	Room string `json:"room"`
	Role string `json:"role"`
	Exp  int64  `json:"exp"`
	JTI  string `json:"jti"`
}

// TicketManager issues and verifies short-lived, single-use HMAC tickets.
type TicketManager struct {
	secret []byte
	ttl    time.Duration

	mu   sync.Mutex
	used map[string]int64 // jti -> expiry unix seconds
}

func NewTicketManager(secret []byte, ttl time.Duration) *TicketManager {
	return &TicketManager{
		secret: append([]byte(nil), secret...),
		ttl:    ttl,
		used:   make(map[string]int64),
	}
}

func (m *TicketManager) TTL() time.Duration { return m.ttl }

// Issue returns a signed ticket valid for room/role for ttl.
func (m *TicketManager) Issue(room, role string, now time.Time) (string, time.Time, error) {
	jti, err := randomHex(16)
	if err != nil {
		return "", time.Time{}, err
	}
	exp := now.Add(m.ttl)
	payload, err := json.Marshal(ticketPayload{Room: room, Role: role, Exp: exp.Unix(), JTI: jti})
	if err != nil {
		return "", time.Time{}, err
	}
	return signPayload(m.secret, payload), exp, nil
}

// Verify validates signature, expiry, room/role binding, and single use. The
// jti is consumed only after every other check succeeds, so a mismatched room
// cannot burn an otherwise valid ticket.
func (m *TicketManager) Verify(token, room, role string, now time.Time) error {
	payload, err := verifyPayload(m.secret, token)
	if err != nil {
		return ErrTicketInvalid
	}
	var p ticketPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return ErrTicketInvalid
	}
	if p.Exp <= now.Unix() {
		return ErrTicketExpired
	}
	if p.Room != room || p.Role != role {
		return ErrTicketMismatch
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.used[p.JTI]; ok {
		return ErrTicketUsed
	}
	m.used[p.JTI] = p.Exp
	return nil
}

// Cleanup drops consumed jti entries whose tickets already expired.
func (m *TicketManager) Cleanup(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for jti, exp := range m.used {
		if exp <= now.Unix() {
			delete(m.used, jti)
		}
	}
}

func signPayload(secret, payload []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	sum := mac.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(sum)
}

func verifyPayload(secret []byte, token string) ([]byte, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, errors.New("malformed token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, err
	}
	got, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	want := mac.Sum(nil)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return nil, ErrTicketInvalid
	}
	return payload, nil
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// HashIP returns a salted, non-reversible identifier for retention-minimised
// auditing. The salt is mandatory configuration.
func HashIP(ip, salt string) string {
	sum := sha256.Sum256([]byte(salt + "|" + ip))
	return hex.EncodeToString(sum[:])
}
