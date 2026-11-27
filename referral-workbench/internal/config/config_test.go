package config_test

import (
	"log/slog"
	"testing"
	"time"

	"dev-toolkit-go/referral-workbench/internal/config"
)

const clusterOrigin = "http://mock-platform.referral-workbench.svc.cluster.local:4000"

// setEnv sets the variables Load reads, and clears HOST and PORT so tests do not depend on the machine.
// Empty means unset.
func setEnv(t *testing.T, origin, staticDir, logLevel string) {
	t.Helper()
	t.Setenv("HOST", "")
	t.Setenv("PORT", "")
	t.Setenv("DATABASE_URL", "postgres://app:secret@db.example:5432/workbench")
	t.Setenv("REDIS_URL", "redis://redis.example:6379")
	t.Setenv("WORKLIST_CACHE_TTL", "")
	t.Setenv("PLATFORM_BASE_URL", origin)
	t.Setenv("STATIC_DIR", staticDir)
	t.Setenv("LOG_LEVEL", logLevel)
}

func TestLoadConfigRejectsMissingOrInvalidPlatformOrigin(t *testing.T) {
	for name, origin := range map[string]string{
		"missing":              "",
		"blank":                "   ",
		"embedded credentials": "http://user:pass@host:4000",
		"path":                 "http://host:4000/api",
		"query":                "http://host:4000?x=1",
		"non-http scheme":      "ftp://host:4000",
		"no scheme":            "host:4000",
	} {
		t.Run(name, func(t *testing.T) {
			setEnv(t, origin, "", "")
			if cfg, err := config.Load(); err == nil {
				t.Fatalf("%q was accepted: %+v", origin, cfg)
			}
		})
	}
}

func TestLoadConfigAcceptsValidOrigins(t *testing.T) {
	for _, origin := range []string{clusterOrigin, "http://127.0.0.1:4010", "https://platform.example"} {
		setEnv(t, origin, "", "")
		cfg, err := config.Load()
		if err != nil || cfg.PlatformBaseURL != origin {
			t.Fatalf("%q: %+v %v", origin, cfg, err)
		}
	}
}

func TestLoadConfigDefaultsAndTrimming(t *testing.T) {
	setEnv(t, clusterOrigin, "", "")
	cfg, err := config.Load()
	if err != nil || cfg.StaticDir != "/app/dist" || cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}

	setEnv(t, "  "+clusterOrigin+"\n", "  /srv/web  ", " debug ")
	cfg, err = config.Load()
	if err != nil || cfg.PlatformBaseURL != clusterOrigin || cfg.StaticDir != "/srv/web" || cfg.LogLevel != slog.LevelDebug {
		t.Fatalf("trimmed: %+v %v", cfg, err)
	}
}

func TestLoadConfigRejectsAnUnknownLogLevel(t *testing.T) {
	setEnv(t, clusterOrigin, "", "loud")
	if _, err := config.Load(); err == nil {
		t.Fatal("an unknown LOG_LEVEL was accepted")
	}
}

func TestLoadListenAddress(t *testing.T) {
	setEnv(t, clusterOrigin, "", "")
	cfg, err := config.Load()
	if err != nil || cfg.Addr != "127.0.0.1:3000" {
		t.Fatalf("default: %q %v", cfg.Addr, err)
	}

	t.Setenv("HOST", "0.0.0.0") // what the image sets
	t.Setenv("PORT", "8080")
	cfg, err = config.Load()
	if err != nil || cfg.Addr != "0.0.0.0:8080" {
		t.Fatalf("from HOST and PORT: %q %v", cfg.Addr, err)
	}
}

func TestLoadRejectsAnInvalidPort(t *testing.T) {
	for _, port := range []string{"abc", "0", "70000", "-1"} {
		setEnv(t, clusterOrigin, "", "")
		t.Setenv("PORT", port)
		if cfg, err := config.Load(); err == nil {
			t.Errorf("PORT=%q was accepted: %q", port, cfg.Addr)
		}
	}
}

func TestLoadRequiresADatabaseURL(t *testing.T) {
	setEnv(t, clusterOrigin, "", "")
	t.Setenv("DATABASE_URL", "")
	if _, err := config.Load(); err == nil {
		t.Fatal("a missing DATABASE_URL was accepted")
	}
	t.Setenv("DATABASE_URL", "   ")
	if _, err := config.Load(); err == nil {
		t.Fatal("a blank DATABASE_URL was accepted")
	}
}

func TestAdminEndpointsAreOffUnlessEnabled(t *testing.T) {
	setEnv(t, clusterOrigin, "", "")
	t.Setenv("ENABLE_ADMIN", "")
	cfg, err := config.Load()
	if err != nil || cfg.EnableAdmin {
		t.Fatalf("default: admin=%v %v", cfg.EnableAdmin, err)
	}
	for value, want := range map[string]bool{"true": true, "1": true, "TRUE": true, " true ": true, "false": false, "0": false} {
		t.Setenv("ENABLE_ADMIN", value)
		cfg, err := config.Load()
		if err != nil || cfg.EnableAdmin != want {
			t.Errorf("ENABLE_ADMIN=%q: admin=%v %v, want %v", value, cfg.EnableAdmin, err, want)
		}
	}
	t.Setenv("ENABLE_ADMIN", "banana")
	if _, err := config.Load(); err == nil {
		t.Error("an unreadable ENABLE_ADMIN was accepted")
	}
}

func TestLoadRequiresARedisURLButDoesNotConnectToIt(t *testing.T) {
	setEnv(t, clusterOrigin, "", "")
	t.Setenv("REDIS_URL", "")
	if _, err := config.Load(); err == nil {
		t.Fatal("a missing REDIS_URL was accepted")
	}
	t.Setenv("REDIS_URL", "   ")
	if _, err := config.Load(); err == nil {
		t.Fatal("a blank REDIS_URL was accepted")
	}

	// Nothing listens here. Loading must still succeed: the app has to start and serve with Redis down.
	t.Setenv("REDIS_URL", "redis://127.0.0.1:1")
	cfg, err := config.Load()
	if err != nil || cfg.RedisURL != "redis://127.0.0.1:1" {
		t.Fatalf("%q %v", cfg.RedisURL, err)
	}
}

func TestWorklistCacheTTLDefaultsToAMinuteAndIsBounded(t *testing.T) {
	setEnv(t, clusterOrigin, "", "")
	cfg, err := config.Load()
	if err != nil || cfg.WorklistCacheTTL != time.Minute {
		t.Fatalf("default: %v %v", cfg.WorklistCacheTTL, err)
	}

	for value, want := range map[string]time.Duration{"30s": 30 * time.Second, "5m": 5 * time.Minute, "1h": time.Hour, " 90s ": 90 * time.Second, "1s": time.Second} {
		t.Setenv("WORKLIST_CACHE_TTL", value)
		cfg, err := config.Load()
		if err != nil || cfg.WorklistCacheTTL != want {
			t.Errorf("%q: %v %v, want %v", value, cfg.WorklistCacheTTL, err, want)
		}
	}
	// A TTL that is not a duration, is too short to be useful, or is long enough to make staleness hard to defend.
	for _, value := range []string{"abc", "60", "0s", "500ms", "-5s", "2h", "24h"} {
		t.Setenv("WORKLIST_CACHE_TTL", value)
		if _, err := config.Load(); err == nil {
			t.Errorf("%q was accepted", value)
		}
	}
}
