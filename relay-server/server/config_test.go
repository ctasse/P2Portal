package server

import (
	"strings"
	"testing"
)

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"RELAY_TICKET_SECRET", "RELAY_IP_HASH_SALT", "RELAY_PORT",
		"RELAY_MAX_TRANSFER_SIZE", "RELAY_SEND_QUEUE",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadConfigRequiresSecrets(t *testing.T) {
	clearConfigEnv(t)
	if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), "RELAY_TICKET_SECRET") {
		t.Fatalf("want ticket secret error, got %v", err)
	}
	t.Setenv("RELAY_TICKET_SECRET", "short")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("want weak secret error")
	}
}

func TestLoadConfigRejectsPlaceholderSecrets(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("RELAY_TICKET_SECRET", "replace-with-a-long-random-secret")
	t.Setenv("RELAY_IP_HASH_SALT", "replace-with-a-different-random-salt")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("want placeholder rejection")
	}
}

func TestLoadConfigValid(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("RELAY_TICKET_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("RELAY_IP_HASH_SALT", "abcdef0123456789abcdef0123456789")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != "8080" || cfg.MaxTransferSize != 100*1024*1024 || cfg.SendQueue != 256 {
		t.Fatalf("unexpected defaults %+v", cfg)
	}
}
