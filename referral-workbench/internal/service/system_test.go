package service

import (
	"errors"
	"strings"
	"testing"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/store"
	"dev-toolkit-go/referral-workbench/internal/storetest"
)

func TestADownDatabaseFailsReadsAndWritesInsteadOfShowingStaleData(t *testing.T) {
	m := storetest.NewMemory()
	s := serviceWith(m)
	m.SetErr(errors.New("connection refused"))

	if _, err := s.Worklist(ctx, caller(samplePlatform()), "", false); model.Status(err) != 503 {
		t.Errorf("worklist: %v", err)
	}
	if _, err := s.Referral(ctx, caller(samplePlatform()), "rf-101"); model.Status(err) != 503 {
		t.Errorf("detail: %v", err)
	}
	_, err := s.SaveReview(ctx, caller(samplePlatform()), "rf-101", ReviewInput{Status: store.StatusReviewed})
	if model.Status(err) != 503 {
		t.Errorf("save: %v", err)
	}
	// The client sees a generic message, not the database error.
	if strings.Contains(err.Error(), "connection refused") {
		t.Errorf("database error text reached the client: %v", err)
	}
	if s.Healthcheck(ctx) == nil {
		t.Error("readiness reports a down database as ready")
	}

	m.SetErr(nil)
	if s.Healthcheck(ctx) != nil {
		t.Error("readiness did not recover")
	}
}

func TestSeedAndResetLoadAndClearTheReviews(t *testing.T) {
	s := serviceWith(storetest.NewMemory())
	if err := s.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := s.Worklist(ctx, caller(samplePlatform()), "", false)
	if statusOf(t, w, "rf-101") != store.StatusReviewed || statusOf(t, w, "rf-102") != store.StatusInProgress || statusOf(t, w, "rf-103") != store.StatusInProgress {
		t.Fatalf("seeded statuses: %+v", w.Items)
	}
	if err := s.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ = s.Worklist(ctx, caller(samplePlatform()), "", false)
	for _, item := range w.Items {
		if item.ReviewStatus != ReviewNotStarted {
			t.Errorf("%s still has status %q after reset", item.ID, item.ReviewStatus)
		}
	}
}

func TestSeedAndResetReportADownDatabaseAs503(t *testing.T) {
	m := storetest.NewMemory()
	s := serviceWith(m)
	m.SetErr(errors.New("connection refused"))
	if err := s.Seed(ctx); model.Status(err) != 503 {
		t.Errorf("seed: %v", err)
	}
	if err := s.Reset(ctx); model.Status(err) != 503 {
		t.Errorf("reset: %v", err)
	}
}
