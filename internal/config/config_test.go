package config

import (
	"strings"
	"testing"
	"time"
)

func validConfig() Config {
	return Config{
		ListenAddr:        "127.0.0.1:8787",
		APIKey:            "",
		ChatGPTBase:       "https://chatgpt.com",
		Language:          "en-US",
		Timezone:          "UTC",
		TimezoneOffsetMin: 0,
		Timeout:           3 * time.Minute,
	}
}

func TestValidateAcceptsLoopbackWithoutAPIKey(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8787", "[::1]:8787", "localhost:8787"} {
		cfg := validConfig()
		cfg.ListenAddr = addr
		if err := cfg.Validate(); err != nil {
			t.Fatalf("addr=%s err=%v", addr, err)
		}
	}
}

func TestValidateRequiresAPIKeyForPublicBind(t *testing.T) {
	cfg := validConfig()
	cfg.ListenAddr = "0.0.0.0:8787"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "GPTWEB_API_KEY") {
		t.Fatalf("err=%v", err)
	}
	cfg.APIKey = "secret"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsInvalidBaseURLAndOffset(t *testing.T) {
	cfg := validConfig()
	cfg.ChatGPTBase = "file:///tmp/chatgpt"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid scheme")
	}
	cfg = validConfig()
	cfg.TimezoneOffsetMin = 841
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid timezone offset")
	}
}

func TestLoadValidatedRejectsMalformedNumbers(t *testing.T) {
	t.Setenv("GPTWEB_TIMEOUT_SECONDS", "not-a-number")
	if _, err := LoadValidated(); err == nil || !strings.Contains(err.Error(), "GPTWEB_TIMEOUT_SECONDS") {
		t.Fatalf("err=%v", err)
	}

	t.Setenv("GPTWEB_TIMEOUT_SECONDS", "180")
	t.Setenv("GPTWEB_TIMEZONE_OFFSET_MIN", "half-hour")
	if _, err := LoadValidated(); err == nil || !strings.Contains(err.Error(), "GPTWEB_TIMEZONE_OFFSET_MIN") {
		t.Fatalf("err=%v", err)
	}
}
