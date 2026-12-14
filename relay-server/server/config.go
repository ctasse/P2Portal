package server

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the complete relay server configuration. Secrets are mandatory:
// a random per-process secret would silently invalidate tickets on restart and
// break multi-instance deployments.
type Config struct {
	Port             string
	MetricsPort      string
	MaxTransferSize  int64
	TicketSecret     []byte
	TicketTTL        time.Duration
	AllowedOrigins   []string
	SendQueue        int
	IPRateRPS        float64
	IPRateBurst      int
	IPMaxConns       int
	FailBanThreshold int
	RoomTTL          time.Duration
	TransferTTL      time.Duration
	DBPath           string
	IPHashSalt       string
	LogLevel         string
}

func LoadConfig() (*Config, error) {
	cfg := &Config{
		Port:             getEnv("RELAY_PORT", "8080"),
		MetricsPort:      getEnv("RELAY_METRICS_PORT", "9090"),
		MaxTransferSize:  getEnvInt64("RELAY_MAX_TRANSFER_SIZE", 100*1024*1024),
		TicketTTL:        getEnvDuration("RELAY_TICKET_TTL", 10*time.Minute),
		AllowedOrigins:   splitCSV(getEnv("RELAY_ALLOWED_ORIGINS", "")),
		SendQueue:        int(getEnvInt64("RELAY_SEND_QUEUE", 256)),
		IPRateRPS:        getEnvFloat("RELAY_IP_RATE_RPS", 5),
		IPRateBurst:      int(getEnvInt64("RELAY_IP_RATE_BURST", 10)),
		IPMaxConns:       int(getEnvInt64("RELAY_IP_MAX_CONNS", 8)),
		FailBanThreshold: int(getEnvInt64("RELAY_FAIL_BAN_THRESHOLD", 5)),
		RoomTTL:          getEnvDuration("RELAY_ROOM_TTL", 5*time.Minute),
		TransferTTL:      getEnvDuration("RELAY_TRANSFER_TTL", 10*time.Minute),
		DBPath:           getEnv("RELAY_DB_PATH", "relay.db"),
		LogLevel:         getEnv("RELAY_LOG_LEVEL", "info"),
	}

	secret := os.Getenv("RELAY_TICKET_SECRET")
	if secret == "" {
		return nil, fmt.Errorf("RELAY_TICKET_SECRET is required")
	}
	salt := os.Getenv("RELAY_IP_HASH_SALT")
	if salt == "" {
		return nil, fmt.Errorf("RELAY_IP_HASH_SALT is required")
	}
	if len(secret) < 16 || strings.Contains(secret, "replace-with") {
		return nil, fmt.Errorf("RELAY_TICKET_SECRET must be a strong random value of at least 16 bytes")
	}
	if len(salt) < 16 || strings.Contains(salt, "replace-with") {
		return nil, fmt.Errorf("RELAY_IP_HASH_SALT must be a strong random value of at least 16 bytes")
	}
	cfg.TicketSecret = []byte(secret)
	cfg.IPHashSalt = salt

	if cfg.SendQueue < 1 {
		return nil, fmt.Errorf("RELAY_SEND_QUEUE must be >= 1")
	}
	if cfg.MaxTransferSize < 1 {
		return nil, fmt.Errorf("RELAY_MAX_TRANSFER_SIZE must be >= 1")
	}
	if cfg.IPRateRPS <= 0 || cfg.IPRateBurst < 1 {
		return nil, fmt.Errorf("RELAY_IP_RATE_RPS and RELAY_IP_RATE_BURST must be positive")
	}
	if cfg.IPMaxConns < 1 {
		return nil, fmt.Errorf("RELAY_IP_MAX_CONNS must be >= 1")
	}
	if cfg.FailBanThreshold < 1 {
		return nil, fmt.Errorf("RELAY_FAIL_BAN_THRESHOLD must be >= 1")
	}
	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt64(key string, fallback int64) int64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvFloat(key string, fallback float64) float64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return fallback
}

func splitCSV(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
