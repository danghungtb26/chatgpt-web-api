package config

import (
	"strings"
	"testing"
)

func TestLoadValidatedIgnoresRemovedLocalTrafficControls(t *testing.T) {
	for _, value := range []string{"0", "1", "-1", "many"} {
		t.Setenv("GPTWEB_MAX_CONCURRENT_REQUESTS", value)
		t.Setenv("GPTWEB_REQUESTS_PER_MINUTE", value)
		if _, err := LoadValidated(); err != nil {
			t.Fatalf("legacy value %q should be ignored: %v", value, err)
		}
	}
}

func TestLoadValidatedUpstreamRetries(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
	}{
		{value: "0", want: 0},
		{value: "2", want: 2},
		{value: "5", want: 5},
	} {
		t.Setenv("GPTWEB_UPSTREAM_MAX_RETRIES", tc.value)
		cfg, err := LoadValidated()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.UpstreamMaxRetries != tc.want {
			t.Fatalf("value=%s retries=%d", tc.value, cfg.UpstreamMaxRetries)
		}
	}
}

func TestLoadValidatedRejectsInvalidUpstreamRetries(t *testing.T) {
	for _, value := range []string{"-1", "6", "many"} {
		t.Setenv("GPTWEB_UPSTREAM_MAX_RETRIES", value)
		if _, err := LoadValidated(); err == nil || !strings.Contains(err.Error(), "GPTWEB_UPSTREAM_MAX_RETRIES") {
			t.Fatalf("value=%q err=%v", value, err)
		}
	}
}
