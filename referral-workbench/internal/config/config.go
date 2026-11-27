// Package config reads the application's settings from the environment.
package config

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"dev-toolkit-go/referral-workbench/internal/platformapi"
	"dev-toolkit-go/referral-workbench/internal/web"
)

// defaultPort is used when PORT is not set.
const defaultPort = 3000

type Config struct {
	Addr            string
	PlatformBaseURL string
	DatabaseURL     string
	RedisURL        string // the worklist cache; holds a password in some deployments, so it comes from a Secret
	StaticDir       string
	LogLevel        slog.Level
	EnableAdmin     bool

	// WorklistCacheTTL is how long a cached worklist lives, so the most a cached list can lag the platform.
	WorklistCacheTTL time.Duration
}

// defaultWorklistCacheTTL is the staleness bound when WORKLIST_CACHE_TTL is not set.
const defaultWorklistCacheTTL = 60 * time.Second

// Load reads HOST and PORT (default 127.0.0.1:3000; the image sets 0.0.0.0:3000), PLATFORM_BASE_URL, DATABASE_URL
// and REDIS_URL (all required), WORKLIST_CACHE_TTL (default 60s), STATIC_DIR, LOG_LEVEL and ENABLE_ADMIN from the
// environment.
func Load() (Config, error) {
	cfg := Config{
		PlatformBaseURL: strings.TrimSpace(os.Getenv("PLATFORM_BASE_URL")),
		DatabaseURL:     strings.TrimSpace(os.Getenv("DATABASE_URL")),
		RedisURL:        strings.TrimSpace(os.Getenv("REDIS_URL")),
		StaticDir:       strings.TrimSpace(os.Getenv("STATIC_DIR")),
	}

	addr, err := web.ListenAddr(defaultPort) // reads HOST and PORT, and rejects a port outside 1-65535
	if err != nil {
		return Config{}, err
	}
	cfg.Addr = addr

	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}

	// Required, but only the URL: the app must start and serve with Redis down, so nothing connects here.
	if cfg.RedisURL == "" {
		return Config{}, errors.New("REDIS_URL is required")
	}

	if cfg.PlatformBaseURL == "" {
		return Config{}, errors.New("PLATFORM_BASE_URL is required")
	}

	cfg.WorklistCacheTTL = defaultWorklistCacheTTL
	if value := strings.TrimSpace(os.Getenv("WORKLIST_CACHE_TTL")); value != "" {
		ttl, err := time.ParseDuration(value)
		if err != nil || ttl < time.Second || ttl > time.Hour {
			return Config{}, errors.New("WORKLIST_CACHE_TTL must be a duration between 1s and 1h, for example 60s")
		}
		cfg.WorklistCacheTTL = ttl
	}

	// checks the URL and returns an error if it isn't a plain HTTP(S) origin.
	// This line is there to reject a bad PLATFORM_BASE_URL at startup, not to use the client.
	if _, err := platformapi.NewClient(context.Background(), cfg.PlatformBaseURL, ""); err != nil {
		return Config{}, err
	}

	if cfg.StaticDir == "" {
		cfg.StaticDir = "/app/dist"
	}

	if level := strings.TrimSpace(os.Getenv("LOG_LEVEL")); level != "" {
		if err := cfg.LogLevel.UnmarshalText([]byte(level)); err != nil {
			return Config{}, errors.New("LOG_LEVEL must be debug, info, warn or error")
		}
	}

	if value := strings.TrimSpace(os.Getenv("ENABLE_ADMIN")); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return Config{}, errors.New("ENABLE_ADMIN must be true or false")
		}
		cfg.EnableAdmin = enabled
	}

	return cfg, nil
}
