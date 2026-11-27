package store_test

import (
	"context"
	"sync"
	"testing"

	"dev-toolkit-go/referral-workbench/internal/store"
	"dev-toolkit-go/referral-workbench/internal/storetest"

	"github.com/jackc/pgx/v5"
)

func TestMigrateRecordsEachVersionOnceAndIsRepeatable(t *testing.T) {
	url := schemaURL(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := store.Migrate(url); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}
	conn, _ := pgx.Connect(ctx, url)
	defer func() { _ = conn.Close(ctx) }()
	var count, version int
	var dirty bool
	if err := conn.QueryRow(ctx, "SELECT count(*), max(version), bool_or(dirty) FROM schema_migrations").Scan(&count, &version, &dirty); err != nil {
		t.Fatal(err)
	}
	// golang-migrate keeps one row: the current version, and whether the last migration was left half-applied.
	if count != 1 || version != 1 || dirty {
		t.Fatalf("schema_migrations has %d rows, version %d, dirty=%v", count, version, dirty)
	}
}

func TestConcurrentMigratorsTakeTurns(t *testing.T) {
	url := schemaURL(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Go(func() { errs <- store.Migrate(url) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a migrator failed while others ran: %v", err)
		}
	}
	conn, _ := pgx.Connect(context.Background(), url)
	defer func() { _ = conn.Close(context.Background()) }()
	var count int
	_ = conn.QueryRow(context.Background(), "SELECT count(*) FROM schema_migrations").Scan(&count)
	if count != 1 {
		t.Fatalf("%d migration rows after a concurrent run, want 1", count)
	}
}

func TestPingSucceedsWhenTheDatabaseIsUp(t *testing.T) {
	s, _ := open(t)
	if err := s.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func tableExists(t *testing.T, url, table string) bool {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var exists bool
	if err := conn.QueryRow(context.Background(), "SELECT to_regclass($1) IS NOT NULL", table).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

// sameAsSeed fails unless the clinic's stored reviews are exactly the seeded ones, freshly seeded.
func sameAsSeed(t *testing.T, s *store.Store, clinic string) {
	t.Helper()
	var want []store.Review
	for _, r := range storetest.SeedReviews {
		if r.ClinicID == clinic {
			want = append(want, r)
		}
	}
	got, err := s.ListReviews(context.Background(), clinic)
	if err != nil || len(got) != len(want) {
		t.Fatalf("%s: %d reviews, want %d (%v)", clinic, len(got), len(want), err)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.ReferralID != w.ReferralID || g.Status != w.Status || g.Note != w.Note || g.UpdatedBy != w.UpdatedBy || g.Version != 1 || g.UpdatedAt.IsZero() {
			t.Errorf("%s/%s: got %+v, want %+v at version 1", clinic, w.ReferralID, g, w)
		}
	}
}

func TestSeedLoadsTheDemoDataAndPutsChangedRowsBack(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if err := s.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	sameAsSeed(t, s, "riverside")
	sameAsSeed(t, s, "hillview")

	// Seeding again changes nothing, and undoes any edit made since.
	if _, err := s.SaveReview(ctx, review("riverside", "rf-101", store.StatusInProgress, "edited", "someone-else")); err != nil {
		t.Fatal(err)
	}
	if err := s.Seed(ctx); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	sameAsSeed(t, s, "riverside")
	sameAsSeed(t, s, "hillview")
}

func TestResetRemovesAllDataButKeepsTheSchema(t *testing.T) {
	s, url := open(t)
	ctx := context.Background()
	if err := s.Reset(ctx); err != nil {
		t.Fatalf("reset on an empty database: %v", err)
	}
	if err := s.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	for _, clinic := range []string{"riverside", "hillview"} {
		if list, err := s.ListReviews(ctx, clinic); err != nil || len(list) != 0 {
			t.Fatalf("%s after reset: %+v %v", clinic, list, err)
		}
	}

	// The tables and the migration history survive, so the app keeps working and migrate stays a no-op.
	if !tableExists(t, url, "reviews") || !tableExists(t, url, "schema_migrations") {
		t.Fatal("reset dropped a table")
	}
	if err := store.Migrate(url); err != nil {
		t.Fatalf("migrate after reset: %v", err)
	}
	if _, err := s.SaveReview(ctx, review("riverside", "rf-101", store.StatusReviewed, "after reset", "coord")); err != nil {
		t.Fatalf("save after reset: %v", err)
	}
}

func TestResetClearsTaskOperationsToo(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	op, _ := s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-oooooooo", "rf-101", "call"))
	_ = s.ConfirmTask(ctx, op, "task-1", "t")
	if err := s.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListTaskOperations(ctx, "riverside", "rf-101"); len(list) != 0 {
		t.Fatalf("reset left %+v", list)
	}
}
