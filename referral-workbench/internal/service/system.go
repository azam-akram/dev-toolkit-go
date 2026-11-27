package service

import (
	"context"
	"net/http"

	"dev-toolkit-go/referral-workbench/internal/model"
)

// reviewsUnavailable logs a store failure and returns the error clients see. Saved reviews are the source of
// truth and can't be guessed, so a database outage fails the request instead of showing stale or empty data.
func (s *Service) reviewsUnavailable(err error) error {
	s.log.Error("review store failed", "error", err)
	return model.Fail(http.StatusServiceUnavailable, "reviews_unavailable", "Saved reviews are unavailable right now. Try again shortly.")
}

// Healthcheck reports whether what the service depends on, the database, is reachable. It backs /readyz.
func (s *Service) Healthcheck(ctx context.Context) error {
	return s.store.Ping(ctx)
}

// Seed loads the demo and test data. It is test-only: the handler exposes it only when the admin endpoints
// are enabled.
func (s *Service) Seed(ctx context.Context) error {
	if err := s.store.Seed(ctx); err != nil {
		return s.reviewsUnavailable(err)
	}
	return nil
}

// Reset removes all application data. It is test-only, like Seed.
func (s *Service) Reset(ctx context.Context) error {
	if err := s.store.Reset(ctx); err != nil {
		return s.reviewsUnavailable(err)
	}
	return nil
}

// operationsUnavailable logs a store failure and returns the error clients see.
func (s *Service) operationsUnavailable(err error) error {
	s.log.Error("task operation store failed", "error", err)
	return model.Fail(http.StatusServiceUnavailable, "tasks_unavailable", "Task records are unavailable right now. Try again shortly.")
}
