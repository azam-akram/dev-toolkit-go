package service

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/store"
	"dev-toolkit-go/referral-workbench/internal/storetest"
)

var unavailable = model.Fail(503, "unavailable", "down")

// newService builds a Service on an empty in-memory store.
func newService() *Service { return serviceWith(storetest.NewMemory()) }

func caller(p Platform) Caller {
	return Caller{Session: model.Session{UserID: "coord-riverside", ClinicID: "riverside", Role: "coordinator"}, Platform: p}
}

var ctx = context.Background()

func viewer(p Platform) Caller {
	c := caller(p)
	c.Session.UserID, c.Session.Role = "viewer-riverside", "viewer"
	return c
}

func hillview(p Platform) Caller {
	return Caller{Session: model.Session{UserID: "coord-hillview", ClinicID: "hillview", Role: "coordinator"}, Platform: p}
}

// serviceWith returns a Service on the given store, so a test can inspect or break the store.
func serviceWith(m *storetest.Memory) *Service {
	return serviceWithCache(m, storetest.NewMemoryCache())
}

// testTTL is the worklist cache lifetime the service tests use.
const testTTL = 60 * time.Second

// serviceWithCache returns a Service on the given store and cache, so a test can share, break or inspect either.
func serviceWithCache(m *storetest.Memory, c *storetest.MemoryCache) *Service {
	return New(m, c, testTTL, slog.New(slog.DiscardHandler))
}

func TestCanWriteIsTheOneRuleBehindEveryWriteCheck(t *testing.T) {
	for _, role := range []string{"coordinator", "viewer", "admin", "Coordinator", ""} {
		tp, m := newTaskPlatform(), storetest.NewMemory()
		s := serviceWith(m)
		c := caller(withTasks(tp))
		c.Session.Role = role

		_, reviewErr := s.SaveReview(ctx, c, "rf-101", ReviewInput{Status: store.StatusReviewed})
		_, taskErr := s.ConfirmTask(ctx, c, "rf-101", key1, draft())

		// Only the exact role "coordinator" may write; an unknown or differently spelled role is refused.
		want := role == "coordinator"
		if c.CanWrite() != want {
			t.Errorf("role %q: CanWrite = %v, want %v", role, c.CanWrite(), want)
		}
		if (model.Status(reviewErr) != 403) != c.CanWrite() || (model.Status(taskErr) != 403) != c.CanWrite() {
			t.Errorf("role %q: CanWrite=%v but review error %v, task error %v", role, c.CanWrite(), reviewErr, taskErr)
		}
	}
}
