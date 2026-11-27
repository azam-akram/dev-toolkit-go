package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"dev-toolkit-go/referral-workbench/internal/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5"
)

// These tests need a real Postgres. Set TEST_DATABASE_URL to run them, for example:
//
//	docker run --rm -d -p 127.0.0.1:55432:5432 -e POSTGRES_PASSWORD=test -e POSTGRES_DB=workbench_test postgres:17
//	TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55432/workbench_test?sslmode=disable' go test ./internal/store/
//
// Each test works in its own schema, so tests never see each other's data.
func schemaURL(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping tests that need Postgres")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect to TEST_DATABASE_URL: %v", err)
	}
	defer func() { _ = admin.Close(ctx) }()

	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	schema := "t_" + hex.EncodeToString(suffix)
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, base)
		if err == nil {
			_, _ = c.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
			_ = c.Close(ctx)
		}
	})

	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// open migrates a fresh schema and returns a store on it.
func open(t *testing.T) (*store.Store, string) {
	t.Helper()
	url := schemaURL(t)
	if err := store.Migrate(url); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, url
}

func TestReviewsSurviveANewStoreOnTheSameDatabase(t *testing.T) {
	s, url := open(t)
	ctx := context.Background()
	if _, err := s.SaveReview(ctx, review("riverside", "rf-101", store.StatusReviewed, "kept", "coord")); err != nil {
		t.Fatal(err)
	}
	s.Close() // as if this application instance were replaced

	replacement, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	if got, found, err := replacement.GetReview(ctx, "riverside", "rf-101"); err != nil || !found || got.Note != "kept" {
		t.Fatalf("%+v found=%v %v", got, found, err)
	}
}

// Needs no database: nothing listens on this port. Open checks the connection, so a dead database is a clear startup
// error rather than a problem found on the first request, and it must not hang.
func TestOpenFailsFastWhenTheDatabaseIsUnreachable(t *testing.T) {
	started := time.Now()
	s, err := store.Open(context.Background(), "postgres://postgres:test@127.0.0.1:1/none?sslmode=disable")
	if err == nil {
		s.Close()
		t.Fatal("Open succeeded against a database that is not there")
	}
	if !strings.Contains(err.Error(), "ping database") {
		t.Fatalf("the error should say what failed: %v", err)
	}
	if took := time.Since(started); took > 6*time.Second {
		t.Fatalf("Open took %v; startup would hang", took)
	}
}

func TestOpenRejectsAnInvalidURL(t *testing.T) {
	if _, err := store.Open(context.Background(), "not a url ://"); err == nil {
		t.Fatal("an invalid DATABASE_URL was accepted")
	}
}

// The Redis tests run against miniredis, an in-memory Redis server, so they need no external service.
func openTestCache(t *testing.T) (*store.Cache, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	cache, err := store.OpenCache("redis://" + server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	return cache, server
}

func TestCacheStoresValuesAndTheyExpire(t *testing.T) {
	cache, server := openTestCache(t)
	ctx := context.Background()

	if err := cache.Set(ctx, "worklist:riverside:v1", []byte(`{"items":[]}`), 60*time.Second); err != nil {
		t.Fatal(err)
	}
	got, found, err := cache.Get(ctx, "worklist:riverside:v1")
	if err != nil || !found || string(got) != `{"items":[]}` {
		t.Fatalf("%q found=%v %v", got, found, err)
	}
	if ttl := server.TTL("worklist:riverside:v1"); ttl != 60*time.Second {
		t.Fatalf("Redis holds the entry with ttl %v, want 60s", ttl)
	}

	server.FastForward(61 * time.Second)
	if _, found, err := cache.Get(ctx, "worklist:riverside:v1"); err != nil || found {
		t.Fatalf("an expired entry: found=%v err=%v", found, err)
	}
}

func TestCacheMissIsNotAnError(t *testing.T) {
	cache, _ := openTestCache(t)
	if value, found, err := cache.Get(context.Background(), "nothing:here"); err != nil || found || value != nil {
		t.Fatalf("%q found=%v err=%v", value, found, err)
	}
}

func TestCacheNeverStoresAnEntryThatCannotExpire(t *testing.T) {
	cache, server := openTestCache(t)
	for _, ttl := range []time.Duration{0, -time.Second} {
		if err := cache.Set(context.Background(), "k", []byte("v"), ttl); err == nil {
			t.Errorf("ttl %v was accepted", ttl)
		}
	}
	if server.Exists("k") {
		t.Fatal("an entry without an expiry reached Redis, so its staleness would have no bound")
	}
}

func TestCacheOverwriteResetsTheTimeToLive(t *testing.T) {
	cache, server := openTestCache(t)
	ctx := context.Background()
	_ = cache.Set(ctx, "k", []byte("old"), 60*time.Second)
	server.FastForward(45 * time.Second)
	if err := cache.Set(ctx, "k", []byte("new"), 60*time.Second); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := cache.Get(ctx, "k"); string(got) != "new" {
		t.Fatalf("got %q", got)
	}
	if ttl := server.TTL("k"); ttl != 60*time.Second {
		t.Fatalf("an overwrite should restart the clock: ttl %v", ttl)
	}
}

func TestCacheOutageFailsFastAndTheClientRecovers(t *testing.T) {
	cache, server := openTestCache(t)
	ctx := context.Background()
	_ = cache.Set(ctx, "k", []byte("v"), time.Minute)

	server.Close() // Redis goes away
	started := time.Now()
	if _, _, err := cache.Get(ctx, "k"); err == nil {
		t.Fatal("a Get against a dead Redis succeeded")
	}
	if err := cache.Set(ctx, "k", []byte("v"), time.Minute); err == nil {
		t.Fatal("a Set against a dead Redis succeeded")
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("two failed operations took %v; a cache outage would slow every request", took)
	}

	if err := server.Restart(); err != nil { // Redis comes back, empty
		t.Fatal(err)
	}
	if err := cache.Set(ctx, "k", []byte("again"), time.Minute); err != nil {
		t.Fatalf("the client did not reconnect: %v", err)
	}
	if got, found, err := cache.Get(ctx, "k"); err != nil || !found || string(got) != "again" {
		t.Fatalf("%q found=%v %v", got, found, err)
	}
}

func TestCacheTimeoutsBoundAnUnreachableHost(t *testing.T) {
	// 10.255.255.1 is not routable: connecting neither succeeds nor is refused quickly.
	cache, err := store.OpenCache("redis://10.255.255.1:6379")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cache.Close() }()
	started := time.Now()
	if _, _, err := cache.Get(context.Background(), "k"); err == nil {
		t.Fatal("a Get against an unreachable host succeeded")
	}
	// One attempt of 250 ms. The client's default of five connection attempts would take about 1.6 s and fail this.
	if took := time.Since(started); took > time.Second {
		t.Fatalf("the Get took %v; the timeout is meant to bound it to a fraction of a second", took)
	}
}

func TestOpenCacheDoesNotConnectAndRejectsABadURLWithoutLeakingThePassword(t *testing.T) {
	// A well-formed URL for a Redis that is not running must still open: the app has to start without Redis.
	if cache, err := store.OpenCache("redis://127.0.0.1:1"); err != nil {
		t.Fatalf("OpenCache must not connect: %v", err)
	} else {
		_ = cache.Close()
	}

	_, err := store.OpenCache("redis://:hunter2secret@host:notaport")
	if err == nil {
		t.Fatal("a malformed URL was accepted")
	}
	if strings.Contains(err.Error(), "hunter2secret") {
		t.Fatalf("the error leaks the password: %v", err)
	}
}
