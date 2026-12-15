package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
	"github.com/5yu4n/gptweb2api/internal/config"
	"github.com/5yu4n/gptweb2api/internal/openai"
)

const shutdownDrainNote = "graceful shutdown drains for the configured period before closing remaining connections"

const defaultShutdownTimeout = 15 * time.Second

var shutdownTimeout = defaultShutdownTimeout

type staticCredentials struct {
	snapshot chatgpt.CredentialSnapshot
}

func (s staticCredentials) Current(context.Context) (chatgpt.CredentialSnapshot, error) {
	return s.snapshot, nil
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		slog.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	startedAt := time.Now()
	configFile := strings.TrimSpace(os.Getenv("GPTWEB_CONFIG_FILE"))
	if configFile == "" {
		configFile = ".env"
	}
	if err := config.LoadEnvFile(expandHome(configFile), strings.TrimSpace(os.Getenv("GPTWEB_CONFIG_FILE")) != ""); err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	cfg, err := config.LoadValidated()
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	responseStateFile := strings.TrimSpace(os.Getenv("GPTWEB_RESPONSE_STATE_FILE"))
	if responseStateFile == "" {
		responseStateFile = ".gptweb2api-state.json"
	}
	responseState, err := openai.NewResponseContinuationStore(expandHome(responseStateFile))
	if err != nil {
		return fmt.Errorf("response state: %w", err)
	}
	fileStoreDir := strings.TrimSpace(os.Getenv("GPTWEB_FILE_STORE_DIR"))
	if fileStoreDir == "" {
		fileStoreDir = ".gptweb2api-files"
	}
	fileStore, err := openai.NewFileStore(expandHome(fileStoreDir))
	if err != nil {
		return fmt.Errorf("file store: %w", err)
	}
	apiStoreDir := strings.TrimSpace(os.Getenv("GPTWEB_API_STORE_DIR"))
	if apiStoreDir == "" {
		apiStoreDir = ".gptweb2api-api"
	}
	apiStore, err := openai.NewLocalStore(expandHome(apiStoreDir))
	if err != nil {
		return fmt.Errorf("API store: %w", err)
	}

	cookie := cfg.ChatGPTCookie
	cookieFile := strings.TrimSpace(os.Getenv("GPTWEB_COOKIE_FILE"))
	if cookieFile != "" {
		b, err := os.ReadFile(expandHome(cookieFile))
		if err != nil {
			return fmt.Errorf("read GPTWEB_COOKIE_FILE: %w", err)
		}
		cookie, err = chatgpt.ParseCookieFile(b)
		if err != nil {
			return fmt.Errorf("parse GPTWEB_COOKIE_FILE: %w", err)
		}
	}

	accessToken := strings.TrimSpace(cfg.ChatGPTAccessToken)
	accountID := strings.TrimSpace(cfg.ChatGPTAccountID)
	oauthFile := strings.TrimSpace(os.Getenv("GPTWEB_OAUTH_TOKEN_FILE"))
	var credentials chatgpt.CredentialSource
	if accessToken != "" {
		credentials = staticCredentials{snapshot: chatgpt.CredentialSnapshot{AccessToken: accessToken, AccountID: accountID}}
	} else if oauthFile != "" {
		fileCredentials := &chatgpt.FileCredentialSource{
			Path:              expandHome(oauthFile),
			AccountIDOverride: accountID,
			CheckInterval:     time.Second,
			RefreshURL:        strings.TrimSpace(os.Getenv("GPTWEB_OAUTH_REFRESH_URL")),
			ClientID:          strings.TrimSpace(os.Getenv("GPTWEB_OAUTH_CLIENT_ID")),
			DisableRefresh:    envTruthy("GPTWEB_OAUTH_REFRESH_DISABLED"),
		}
		if envTruthy("GPTWEB_OAUTH_REFRESH_ON_START") {
			fileCredentials.Invalidate()
		}
		credentials = fileCredentials
	}

	transportMode := strings.ToLower(strings.TrimSpace(os.Getenv("GPTWEB_TRANSPORT_MODE")))
	if transportMode == "" {
		transportMode = "auto"
	}
	switch transportMode {
	case "auto", "direct", "browser":
	default:
		return fmt.Errorf("configuration: GPTWEB_TRANSPORT_MODE must be auto, direct, or browser")
	}

	var requirements chatgpt.RequirementsProvider = chatgpt.NoopRequirements{}
	brokerURL := strings.TrimSpace(os.Getenv("GPTWEB_REQUIREMENTS_BROKER"))
	if brokerURL != "" {
		requirements = chatgpt.HTTPRequirementsBroker{URL: brokerURL, APIKey: os.Getenv("GPTWEB_REQUIREMENTS_BROKER_KEY")}
	} else if transportMode != "browser" && credentials != nil {
		requirements = chatgpt.NewLocalSentinel(chatgpt.SentinelConfig{
			BaseURL:           cfg.ChatGPTBase,
			Credentials:       credentials,
			UserAgent:         cfg.UserAgent,
			Language:          cfg.Language,
			Timezone:          cfg.Timezone,
			TimezoneOffsetMin: cfg.TimezoneOffsetMin,
		})
	}

	streamMaxHandoffs := 0
	if raw := strings.TrimSpace(os.Getenv("GPTWEB_STREAM_MAX_HANDOFFS")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 1 || parsed > 512 {
			return fmt.Errorf("configuration: GPTWEB_STREAM_MAX_HANDOFFS must be an integer between 1 and 512")
		}
		streamMaxHandoffs = parsed
	}
	directBackend := chatgpt.New(chatgpt.Config{
		BaseURL:            cfg.ChatGPTBase,
		Cookie:             cookie,
		AccessToken:        accessToken,
		AccountID:          accountID,
		DeviceID:           cfg.ChatGPTDeviceID,
		UserAgent:          cfg.UserAgent,
		Language:           cfg.Language,
		ClientVersion:      cfg.OAIClientVersion,
		ClientBuildNumber:  cfg.OAIClientBuildNumber,
		Timezone:           cfg.Timezone,
		TimezoneOffsetMin:  cfg.TimezoneOffsetMin,
		Timeout:            cfg.Timeout,
		UpstreamMaxRetries: cfg.UpstreamMaxRetries,
		StreamMaxHandoffs:  streamMaxHandoffs,
		Requirements:       requirements,
		Credentials:        credentials,
	})
	// Transport selection stays inside the large-context wrapper so an
	// oversized request is uploaded once and the resulting Web file IDs can be
	// consumed by either direct transport or browser fallback.
	var transportBackend openai.Backend = requirementsDiagnosticBackend{
		Backend:    directBackend,
		Configured: brokerURL != "" || (transportMode != "browser" && credentials != nil),
	}
	relayURL := strings.TrimSpace(os.Getenv("GPTWEB_BROWSER_RELAY_URL"))
	useRelay := transportMode != "direct" && relayURL != ""
	var relayBackend *chatgpt.BrowserRelayBackend
	if useRelay {
		relayCredentials := credentials
		if strings.EqualFold(strings.TrimSpace(os.Getenv("GPTWEB_BROWSER_AUTH_MODE")), "profile") {
			relayCredentials = nil
		}
		relayBackend = &chatgpt.BrowserRelayBackend{
			URL:         relayURL,
			APIKey:      os.Getenv("GPTWEB_BROWSER_RELAY_KEY"),
			Credentials: relayCredentials,
			Catalog:     directBackend,
		}
		if transportMode == "browser" {
			transportBackend = relayBackend
		} else {
			transportBackend = &chatgpt.FallbackBackend{
				Primary:   directBackend,
				Secondary: relayBackend,
			}
		}
	}
	largeContextBackend := &chatgpt.LargeContextBackend{
		Primary:   transportBackend,
		Uploader:  directBackend,
		AutoModel: strings.TrimSpace(os.Getenv("GPTWEB_LONG_CONTEXT_AUTO_MODEL")),
	}
	var apiBackend openai.Backend = largeContextBackend
	if useRelay {
		// Replay must be the outer wrapper: it reconstructs stored Responses
		// history before the large-context layer decides whether to externalize.
		apiBackend = openai.WithBrowserContinuationReplay(largeContextBackend, responseState)
	}
	api := openai.Handler{Backend: apiBackend, ProjectProvider: directBackend, APIKey: cfg.APIKey, ResponseContinuations: responseState, Files: fileStore, Local: apiStore}
	api.ResumeBatches()
	authMode := authSource(accessToken, oauthFile, cookie)
	handler := openai.WrapOperations(api.Routes(), openai.OperationsConfig{
		APIKey:                         cfg.APIKey,
		AuthConfigured:                 authMode != "none",
		RequirementsConfigured:         brokerURL != "" || (transportMode != "browser" && credentials != nil),
		BrowserTransportConfigured:     useRelay,
		BrowserTransportGatesReadiness: transportMode == "browser",
		BrowserTransportReady: func(ctx context.Context) bool {
			return relayBackend != nil && relayBackend.Ready(ctx)
		},
		StartedAt: startedAt,
	})

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serverErrors := make(chan error, 1)
	go func() {
		slog.Info(
			"server_start",
			"listen_addr", cfg.ListenAddr,
			"auth_source", authMode,
			"transport_mode", transportMode,
			"api_key_configured", strings.TrimSpace(cfg.APIKey) != "",
			"requirements_broker", brokerURL != "",
			"local_sentinel", brokerURL == "" && transportMode != "browser" && credentials != nil,
			"browser_relay", useRelay,
			"upstream_max_retries", cfg.UpstreamMaxRetries,
		)
		serverErrors <- server.ListenAndServe()
	}()

	select {
	case err := <-serverErrors:
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
		slog.Info("shutdown_signal")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
		return fmt.Errorf("graceful shutdown: %w", err)
	}

	select {
	case err := <-serverErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve during shutdown: %w", err)
		}
	case <-shutdownCtx.Done():
		return fmt.Errorf("server did not stop before shutdown deadline: %w", shutdownCtx.Err())
	}
	if err := responseState.Close(); err != nil {
		return fmt.Errorf("close response state: %w", err)
	}
	slog.Info("server_stopped")
	return nil
}

func authSource(accessToken, oauthFile, cookie string) string {
	switch {
	case strings.TrimSpace(accessToken) != "":
		return "oauth-env"
	case strings.TrimSpace(oauthFile) != "":
		return "oauth-file"
	case strings.TrimSpace(cookie) != "":
		return "cookie"
	default:
		return "none"
	}
}

func envTruthy(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if path == "~" {
				return home
			}
			return filepath.Join(home, strings.TrimPrefix(path, "~/"))
		}
	}
	return path
}
