// Package storetest provides an in-memory stand-in for the Postgres store, for tests of the layers above it.
// It follows the same rules: a review is keyed by clinic and referral, saving replaces it (last write wins),
// and the version counts saves.
package storetest

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"dev-toolkit-go/referral-workbench/internal/store"
)

type key struct{ clinic, referral string }
type taskKey struct{ clinic, user, key string }

// SeedReviews is the data that store/seed/seed.sql inserts. A store test compares the database with this list,
// so the SQL and this stand-in cannot drift apart.
var SeedReviews = []store.Review{
	{ClinicID: "riverside", ReferralID: "rf-101", Status: "reviewed", UpdatedBy: "coord-riverside",
		Note: "Contact number confirmed and the supporting letter is on file. Ready for scheduling."},
	{ClinicID: "riverside", ReferralID: "rf-102", Status: "in_progress", UpdatedBy: "coord-riverside",
		Note: "Checked the date of birth (1969) so this is not the other Priya Nair."},
	{ClinicID: "riverside", ReferralID: "rf-103", Status: "in_progress", UpdatedBy: "coord-riverside",
		Note: "Asked the referring clinic to send the supporting letter."},
	{ClinicID: "riverside", ReferralID: "rf-104", Status: "in_progress", UpdatedBy: "coord-riverside",
		Note: "No contact phone number on file. Asked reception to collect one."},
	{ClinicID: "hillview", ReferralID: "rf-111", Status: "reviewed", UpdatedBy: "coord-hillview",
		Note: "Checked against Hillview Clinic records."},
}

// Memory is safe for concurrent use. SetErr makes every call fail, as if the database were down.
type Memory struct {
	mu      sync.Mutex
	reviews map[key]store.Review
	tasks   map[taskKey]store.TaskOperation
	err     error
}

// NewMemory returns an empty store.
func NewMemory() *Memory {
	return &Memory{reviews: map[key]store.Review{}, tasks: map[taskKey]store.TaskOperation{}}
}

// SetErr makes every following call return err; nil makes the store work again.
func (m *Memory) SetErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func (m *Memory) SaveReview(_ context.Context, r store.Review) (store.Review, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return store.Review{}, m.err
	}
	k := key{r.ClinicID, r.ReferralID}
	r.Version = m.reviews[k].Version + 1
	r.UpdatedAt = time.Now().UTC()
	m.reviews[k] = r
	return r, nil
}

func (m *Memory) GetReview(_ context.Context, clinicID, referralID string) (store.Review, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return store.Review{}, false, m.err
	}
	r, ok := m.reviews[key{clinicID, referralID}]
	return r, ok, nil
}

func (m *Memory) ListReviews(_ context.Context, clinicID string) ([]store.Review, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	out := []store.Review{}
	for k, r := range m.reviews {
		if k.clinic == clinicID {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ReferralID < out[j].ReferralID })
	return out, nil
}

// Seed puts the seeded reviews in place, resetting each to its seeded values.
func (m *Memory) Seed(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	for _, r := range SeedReviews {
		r.Version = 1
		r.UpdatedAt = time.Now().UTC()
		m.reviews[key{r.ClinicID, r.ReferralID}] = r
	}
	return nil
}

// Reset removes every review.
func (m *Memory) Reset(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.reviews = map[key]store.Review{}
	m.tasks = map[taskKey]store.TaskOperation{}
	return nil
}

func (m *Memory) Ping(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.err
}

func (m *Memory) BeginTask(_ context.Context, o store.TaskOperation) (store.TaskOperation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return store.TaskOperation{}, m.err
	}
	k := taskKey{o.ClinicID, o.UserID, o.Key}
	if existing, ok := m.tasks[k]; ok {
		return existing, nil
	}
	o.State = store.TaskPending
	o.CreatedAt = time.Now().UTC()
	o.UpdatedAt = o.CreatedAt
	m.tasks[k] = o
	return o, nil
}

func (m *Memory) ConfirmTask(_ context.Context, o store.TaskOperation, taskID, taskCreatedAt string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	k := taskKey{o.ClinicID, o.UserID, o.Key}
	if cur, ok := m.tasks[k]; ok && cur.State != store.TaskConfirmed {
		cur.State, cur.TaskID, cur.TaskCreatedAt, cur.UpdatedAt = store.TaskConfirmed, taskID, taskCreatedAt, time.Now().UTC()
		m.tasks[k] = cur
	}
	return nil
}

func (m *Memory) SetTaskState(_ context.Context, o store.TaskOperation, state string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	k := taskKey{o.ClinicID, o.UserID, o.Key}
	if cur, ok := m.tasks[k]; ok && cur.State != store.TaskConfirmed {
		cur.State, cur.UpdatedAt = state, time.Now().UTC()
		m.tasks[k] = cur
	}
	return nil
}

func (m *Memory) ListTaskOperations(_ context.Context, clinicID, referralID string) ([]store.TaskOperation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	out := []store.TaskOperation{}
	for k, o := range m.tasks {
		if k.clinic == clinicID && o.ReferralID == referralID && o.State != store.TaskRejected {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

// MemoryCache stands in for the Redis cache. Like the real one it refuses an entry without a time to live and
// expires entries on its own clock, which a test moves with Advance. SetErr makes every call fail, as if Redis were
// down, and Flush loses everything, as if Redis had restarted. It counts calls so a test can prove what was read.
type MemoryCache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
	offset  time.Duration
	err     error
	gets    int
	sets    int
}

type cacheEntry struct {
	value   []byte
	expires time.Duration // on the cache's own clock
}

// NewMemoryCache returns an empty cache.
func NewMemoryCache() *MemoryCache { return &MemoryCache{entries: map[string]cacheEntry{}} }

func (c *MemoryCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	if c.err != nil {
		return nil, false, c.err
	}
	e, ok := c.entries[key]
	if !ok || e.expires <= c.offset {
		return nil, false, nil
	}
	return append([]byte(nil), e.value...), true, nil
}

func (c *MemoryCache) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sets++
	if c.err != nil {
		return c.err
	}
	if ttl <= 0 {
		return errors.New("a cache entry needs a positive time to live")
	}
	c.entries[key] = cacheEntry{value: append([]byte(nil), value...), expires: c.offset + ttl}
	return nil
}

// SetErr makes every following call fail with err; nil makes the cache work again.
func (c *MemoryCache) SetErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

// Advance moves the cache's clock forward, expiring entries whose time to live has run out.
func (c *MemoryCache) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// Flush removes every entry, as a Redis restart would.
func (c *MemoryCache) Flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[string]cacheEntry{}
}

// Has reports whether key holds an unexpired entry, without counting as a read.
func (c *MemoryCache) Has(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	return ok && e.expires > c.offset
}

// Calls returns how many reads and writes have been attempted, including failed ones.
func (c *MemoryCache) Calls() (gets, sets int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets, c.sets
}
