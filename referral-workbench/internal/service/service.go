// Package service holds the business rules: the worklist, the readiness checklist, reviews and task confirmation.
// It knows nothing about HTTP.
package service

import (
	"context"
	"log/slog"
	"time"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/store"
)

// Platform is the part of the platform client this package uses. It is defined here, where it is used, so
// tests can substitute a fake. platformapi.Client satisfies it.
type Platform interface {
	Referrals(cursor *string) (model.ReferralPage, error)
	Referral(id string) (model.Referral, error)
	Patient(id string) (model.Patient, error)
	Documents(referralID string) ([]model.Document, error)
	CreateTask(idempotencyKey string, input model.TaskInput) (model.TaskResult, error)
}

// Store is the persistence this package uses, for reviews and task operations. *store.Store satisfies it, and
// storetest.Memory is a stand-in for tests.
type Store interface {
	SaveReview(ctx context.Context, r store.Review) (store.Review, error)
	GetReview(ctx context.Context, clinicID, referralID string) (store.Review, bool, error)
	ListReviews(ctx context.Context, clinicID string) ([]store.Review, error)
	Ping(ctx context.Context) error
	Seed(ctx context.Context) error
	Reset(ctx context.Context) error

	BeginTask(ctx context.Context, o store.TaskOperation) (store.TaskOperation, error)
	ConfirmTask(ctx context.Context, o store.TaskOperation, taskID, taskCreatedAt string) error
	SetTaskState(ctx context.Context, o store.TaskOperation, state string) error
	ListTaskOperations(ctx context.Context, clinicID, referralID string) ([]store.TaskOperation, error)
}

// Cache is the Redis cache for the worklist's platform data. It holds only data that can be rebuilt
// from the platform, and every entry expires, so a lost or unreachable cache costs speed and never data.
// *store.Cache satisfies it, and storetest.MemoryCache is a stand-in for tests.
type Cache interface {
	Get(ctx context.Context, key string) (value []byte, found bool, err error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

// Review is a coordinator's saved note and status for a referral.
type Review = store.Review

// Caller is the authenticated user making a request. Session was resolved by the platform;
// Platform is a client carrying that user's credential, so every platform call is scoped to their clinic.
type Caller struct {
	Session  model.Session
	Platform Platform
}

// CanWrite reports whether the caller may change data: save reviews and create tasks. Only coordinators may.
// This is the single rule behind both the write checks and the canWrite flag the UI is shown, so the interface
// can never offer something the server will refuse.
func (c Caller) CanWrite() bool { return c.Session.Role == "coordinator" }

// Service is the application's business logic.
type Service struct {
	store    Store
	cache    Cache
	cacheTTL time.Duration // how long a worklist entry lives, so how stale a cached worklist can be
	log      *slog.Logger
}

// New builds the service.
func New(store Store, cache Cache, cacheTTL time.Duration, log *slog.Logger) *Service {
	return &Service{store: store, cache: cache, cacheTTL: cacheTTL, log: log}
}
