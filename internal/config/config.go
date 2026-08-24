package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	ListenAddr           string
	APIKey               string
	ChatGPTBase          string
	ChatGPTCookie        string
	ChatGPTAccessToken   string
	ChatGPTAccountID     string
	ChatGPTDeviceID      string
	UserAgent            string
	Language             string
	OAIClientVersion     string
	OAIClientBuildNumber string
	Timezone             string
	TimezoneOffsetMin    int
	Timeout              time.Duration
	UpstreamMaxRetries   int
}

func Load() Config {
	return Config{
		ListenAddr:           env("GPTWEB_LISTEN", "127.0.0.1:8787"),
		APIKey:               os.Getenv("GPTWEB_API_KEY"),
		ChatGPTBase:          env("GPTWEB_CHATGPT_BASE", "https://chatgpt.com"),
		ChatGPTCookie:        os.Getenv("GPTWEB_COOKIE"),
		ChatGPTAccessToken:   os.Getenv("GPTWEB_OAUTH_TOKEN"),
		ChatGPTAccountID:     os.Getenv("GPTWEB_ACCOUNT_ID"),
		ChatGPTDeviceID:      os.Getenv("GPTWEB_DEVICE_ID"),
		// The direct Web transport is risk-scored like any browser client, so
		// the default identifies as a current desktop Chrome instead of the
		// binary name. Override with GPTWEB_USER_AGENT when needed.
		UserAgent:            env("GPTWEB_USER_AGENT", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36"),
		Language:             env("GPTWEB_LANGUAGE", "en-US"),
		OAIClientVersion:     os.Getenv("GPTWEB_OAI_CLIENT_VERSION"),
		OAIClientBuildNumber: os.Getenv("GPTWEB_OAI_CLIENT_BUILD_NUMBER"),
		Timezone:             env("GPTWEB_TIMEZONE", "UTC"),
		TimezoneOffsetMin:    envSignedInt("GPTWEB_TIMEZONE_OFFSET_MIN", 0),
		Timeout:              time.Duration(envInt("GPTWEB_TIMEOUT_SECONDS", 180)) * time.Second,
		UpstreamMaxRetries:   envNonNegativeInt("GPTWEB_UPSTREAM_MAX_RETRIES", 2),
	}
}

func LoadValidated() (Config, error) {
	cfg := Load()
	if raw := strings.TrimSpace(os.Getenv("GPTWEB_TIMEOUT_SECONDS")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 {
			return Config{}, fmt.Errorf("GPTWEB_TIMEOUT_SECONDS must be a positive integer")
		}
		cfg.Timeout = time.Duration(value) * time.Second
	}
	if raw := strings.TrimSpace(os.Getenv("GPTWEB_TIMEZONE_OFFSET_MIN")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return Config{}, fmt.Errorf("GPTWEB_TIMEZONE_OFFSET_MIN must be an integer")
		}
		cfg.TimezoneOffsetMin = value
	}
	if raw := strings.TrimSpace(os.Getenv("GPTWEB_UPSTREAM_MAX_RETRIES")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 || value > 5 {
			return Config{}, fmt.Errorf("GPTWEB_UPSTREAM_MAX_RETRIES must be an integer between 0 and 5")
		}
		cfg.UpstreamMaxRetries = value
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	listen := strings.TrimSpace(c.ListenAddr)
	if listen == "" {
		return fmt.Errorf("GPTWEB_LISTEN must not be empty")
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("GPTWEB_LISTEN must be host:port: %w", err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return fmt.Errorf("GPTWEB_LISTEN contains invalid port %q", port)
	}
	if strings.TrimSpace(c.APIKey) == "" && !isLoopbackHost(host) {
		return fmt.Errorf("GPTWEB_API_KEY is required when GPTWEB_LISTEN is not loopback")
	}

	base, err := url.Parse(strings.TrimSpace(c.ChatGPTBase))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return fmt.Errorf("GPTWEB_CHATGPT_BASE must be an absolute http(s) URL")
	}
	if base.Scheme != "https" && base.Scheme != "http" {
		return fmt.Errorf("GPTWEB_CHATGPT_BASE must use http or https")
	}
	if base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return fmt.Errorf("GPTWEB_CHATGPT_BASE must not contain userinfo, query, or fragment")
	}
	if c.Timeout <= 0 {
		return fmt.Errorf("GPTWEB_TIMEOUT_SECONDS must be positive")
	}
	if c.UpstreamMaxRetries < 0 || c.UpstreamMaxRetries > 5 {
		return fmt.Errorf("GPTWEB_UPSTREAM_MAX_RETRIES must be between 0 and 5")
	}
	if strings.TrimSpace(c.Language) == "" {
		return fmt.Errorf("GPTWEB_LANGUAGE must not be empty")
	}
	if strings.TrimSpace(c.Timezone) == "" {
		return fmt.Errorf("GPTWEB_TIMEZONE must not be empty")
	}
	if c.TimezoneOffsetMin < -14*60 || c.TimezoneOffsetMin > 14*60 {
		return fmt.Errorf("GPTWEB_TIMEZONE_OFFSET_MIN must be between -840 and 840")
	}
	return nil
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func env(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}

func envInt(k string, fallback int) int {
	v := os.Getenv(k)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func envNonNegativeInt(k string, fallback int) int {
	v := os.Getenv(k)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

func envSignedInt(k string, fallback int) int {
	v := os.Getenv(k)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}
