package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Review statuses. The database also enforces them with a CHECK constraint.
const (
	StatusInProgress = "in_progress"
	StatusReviewed   = "reviewed"
)

// Review is a coordinator's internal note and status for one referral. ClinicID and ReferralID identify
// the row and are never part of the API response.
type Review struct {
	ClinicID   string    `json:"-"`
	ReferralID string    `json:"-"`
	Status     string    `json:"status"`
	Note       string    `json:"note"`
	Version    int       `json:"version"`
	UpdatedBy  string    `json:"updatedBy"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

const reviewColumns = "clinic_id, referral_id, status, note, version, updated_by, updated_at"

func scanReview(row pgx.Row) (Review, error) {
	var r Review
	err := row.Scan(&r.ClinicID, &r.ReferralID, &r.Status, &r.Note, &r.Version, &r.UpdatedBy, &r.UpdatedAt)
	return r, err
}

// SaveReview creates the review or replaces the existing one: last write wins. It is one
// atomic statement, so concurrent saves leave exactly one complete row, never a mix of two. The version
// counts saves. It returns the row as stored.
func (s *Store) SaveReview(ctx context.Context, r Review) (Review, error) {
	return scanReview(s.pool.QueryRow(ctx, `
		INSERT INTO reviews (clinic_id, referral_id, status, note, version, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, 1, $5, now())
		ON CONFLICT (clinic_id, referral_id) DO UPDATE SET
			status     = EXCLUDED.status,
			note       = EXCLUDED.note,
			version    = reviews.version + 1,
			updated_by = EXCLUDED.updated_by,
			updated_at = now()
		RETURNING `+reviewColumns,
		r.ClinicID, r.ReferralID, r.Status, r.Note, r.UpdatedBy))
}

// GetReview returns one clinic's review of a referral. found is false when none has been saved.
func (s *Store) GetReview(ctx context.Context, clinicID, referralID string) (review Review, found bool, err error) {
	review, err = scanReview(s.pool.QueryRow(ctx,
		"SELECT "+reviewColumns+" FROM reviews WHERE clinic_id = $1 AND referral_id = $2", clinicID, referralID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Review{}, false, nil
	}
	return review, err == nil, err
}

// ListReviews returns every review saved by one clinic.
func (s *Store) ListReviews(ctx context.Context, clinicID string) ([]Review, error) {
	rows, err := s.pool.Query(ctx,
		"SELECT "+reviewColumns+" FROM reviews WHERE clinic_id = $1 ORDER BY referral_id", clinicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reviews := []Review{}
	for rows.Next() {
		r, err := scanReview(rows)
		if err != nil {
			return nil, err
		}
		reviews = append(reviews, r)
	}
	return reviews, rows.Err()
}

// Task operation states. The database also enforces them with a CHECK constraint.
const (
	TaskPending   = "pending"   // about to be sent, or sent with no answer recorded
	TaskUncertain = "uncertain" // the platform did not say whether the task was saved; retry with the same key
	TaskConfirmed = "confirmed" // the platform returned a receipt
	TaskRejected  = "rejected"  // the platform refused it; nothing was created
)

// TaskOperation is one attempt to create a follow-up task. ClinicID, UserID and Key identify it.
// TaskID and TaskCreatedAt come from the platform's receipt and are set only once it is confirmed.
type TaskOperation struct {
	ClinicID      string
	UserID        string
	Key           string
	ReferralID    string
	Title         string
	Note          string
	State         string
	TaskID        string
	TaskCreatedAt string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

const taskColumns = `clinic_id, user_id, idempotency_key, referral_id, title, note, state,
	COALESCE(task_id, ''), COALESCE(task_created_at, ''), created_at, updated_at`

func scanTask(row pgx.Row) (TaskOperation, error) {
	var o TaskOperation
	err := row.Scan(&o.ClinicID, &o.UserID, &o.Key, &o.ReferralID, &o.Title, &o.Note, &o.State,
		&o.TaskID, &o.TaskCreatedAt, &o.CreatedAt, &o.UpdatedAt)
	return o, err
}

// BeginTask records an attempt as pending and returns the stored row. If the same user already used this key
// in this clinic, nothing is written and the earlier row comes back unchanged, so the caller can compare its
// content and see what happened to it. Two requests with the same key at once both get the first one's row.
func (s *Store) BeginTask(ctx context.Context, o TaskOperation) (TaskOperation, error) {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO task_operations (clinic_id, user_id, idempotency_key, referral_id, title, note, state)
		VALUES ($1, $2, $3, $4, $5, $6, 'pending')
		ON CONFLICT (clinic_id, user_id, idempotency_key) DO NOTHING`,
		o.ClinicID, o.UserID, o.Key, o.ReferralID, o.Title, o.Note); err != nil {
		return TaskOperation{}, err
	}
	return scanTask(s.pool.QueryRow(ctx, `SELECT `+taskColumns+` FROM task_operations
		WHERE clinic_id = $1 AND user_id = $2 AND idempotency_key = $3`, o.ClinicID, o.UserID, o.Key))
}

// ConfirmTask records the platform's receipt. A confirmed operation never changes again.
func (s *Store) ConfirmTask(ctx context.Context, o TaskOperation, taskID, taskCreatedAt string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE task_operations
		SET state = 'confirmed', task_id = $4, task_created_at = $5, updated_at = now()
		WHERE clinic_id = $1 AND user_id = $2 AND idempotency_key = $3 AND state <> 'confirmed'`,
		o.ClinicID, o.UserID, o.Key, taskID, taskCreatedAt)
	return err
}

// SetTaskState moves an operation to uncertain or rejected. A confirmed operation is never moved back.
func (s *Store) SetTaskState(ctx context.Context, o TaskOperation, state string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE task_operations SET state = $4, updated_at = now()
		WHERE clinic_id = $1 AND user_id = $2 AND idempotency_key = $3 AND state <> 'confirmed'`,
		o.ClinicID, o.UserID, o.Key, state)
	return err
}

// ListTaskOperations returns one clinic's operations for a referral, oldest first, leaving out rejected ones
// (nothing was created for them).
func (s *Store) ListTaskOperations(ctx context.Context, clinicID, referralID string) ([]TaskOperation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+taskColumns+` FROM task_operations
		WHERE clinic_id = $1 AND referral_id = $2 AND state <> 'rejected'
		ORDER BY created_at, idempotency_key`, clinicID, referralID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	operations := []TaskOperation{}
	for rows.Next() {
		o, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		operations = append(operations, o)
	}
	return operations, rows.Err()
}
