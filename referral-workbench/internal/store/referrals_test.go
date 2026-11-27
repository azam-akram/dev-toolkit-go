package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"dev-toolkit-go/referral-workbench/internal/store"

	"github.com/jackc/pgx/v5"
)

func review(clinic, referral, status, note, by string) store.Review {
	return store.Review{ClinicID: clinic, ReferralID: referral, Status: status, Note: note, UpdatedBy: by}
}

func TestSaveCreatesThenReplacesAndCountsSaves(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()

	first, err := s.SaveReview(ctx, review("riverside", "rf-101", store.StatusInProgress, "waiting for letter", "coord-riverside"))
	if err != nil || first.Version != 1 || first.Note != "waiting for letter" || first.UpdatedAt.IsZero() {
		t.Fatalf("first save: %+v %v", first, err)
	}
	second, err := s.SaveReview(ctx, review("riverside", "rf-101", store.StatusReviewed, "letter received", "coord-2"))
	if err != nil || second.Version != 2 || second.Status != store.StatusReviewed || second.UpdatedBy != "coord-2" {
		t.Fatalf("second save: %+v %v", second, err)
	}
	if !second.UpdatedAt.After(first.UpdatedAt) {
		t.Errorf("updated_at did not advance: %v then %v", first.UpdatedAt, second.UpdatedAt)
	}

	got, found, err := s.GetReview(ctx, "riverside", "rf-101")
	if err != nil || !found || got.Note != "letter received" || got.Version != 2 {
		t.Fatalf("read back: %+v found=%v %v", got, found, err)
	}
}

func TestGetReviewReportsMissingRows(t *testing.T) {
	s, _ := open(t)
	if _, found, err := s.GetReview(context.Background(), "riverside", "rf-199"); err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
}

func TestReviewsAreSeparatedByClinic(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	// The same referral ID in two clinics is two different reviews.
	_, _ = s.SaveReview(ctx, review("riverside", "rf-101", store.StatusReviewed, "riverside note", "coord-riverside"))
	_, _ = s.SaveReview(ctx, review("hillview", "rf-101", store.StatusInProgress, "hillview note", "coord-hillview"))
	_, _ = s.SaveReview(ctx, review("riverside", "rf-102", store.StatusInProgress, "", "coord-riverside"))

	riverside, _, _ := s.GetReview(ctx, "riverside", "rf-101")
	hillview, _, _ := s.GetReview(ctx, "hillview", "rf-101")
	if riverside.Note != "riverside note" || hillview.Note != "hillview note" || riverside.Version != 1 || hillview.Version != 1 {
		t.Fatalf("clinics bled into each other: %+v / %+v", riverside, hillview)
	}
	if _, found, _ := s.GetReview(ctx, "other", "rf-101"); found {
		t.Fatal("a third clinic can read a review it did not write")
	}
	listed, err := s.ListReviews(ctx, "riverside")
	if err != nil || len(listed) != 2 || listed[0].ReferralID != "rf-101" || listed[1].ReferralID != "rf-102" {
		t.Fatalf("riverside list: %+v %v", listed, err)
	}
	if listed, _ := s.ListReviews(ctx, "empty-clinic"); listed == nil || len(listed) != 0 {
		t.Fatalf("an empty clinic should list as an empty slice, got %#v", listed)
	}
}

func TestDatabaseRejectsInvalidStatusAndOverlongNote(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if _, err := s.SaveReview(ctx, review("riverside", "rf-101", "approved", "", "coord")); err == nil {
		t.Error("an unknown status was stored")
	}
	long := make([]rune, 4001)
	for i := range long {
		long[i] = 'é' // multi-byte, so this also checks characters rather than bytes
	}
	if _, err := s.SaveReview(ctx, review("riverside", "rf-101", store.StatusReviewed, string(long), "coord")); err == nil {
		t.Error("a 4001-character note was stored")
	}
	long = long[:4000]
	if _, err := s.SaveReview(ctx, review("riverside", "rf-101", store.StatusReviewed, string(long), "coord")); err != nil {
		t.Errorf("a 4000-character note was rejected: %v", err)
	}
	if _, found, _ := s.GetReview(ctx, "riverside", "rf-102"); found {
		t.Error("a rejected save left a row behind")
	}
}

// Many writers saving the same review at once: last write wins, and the stored row is always one writer's
// complete save, never a mix of two.
func TestConcurrentSavesLeaveOneCompleteRow(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	const writers = 25
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Go(func() {
			status := store.StatusInProgress
			if i%2 == 0 {
				status = store.StatusReviewed
			}
			_, err := s.SaveReview(ctx, review("riverside", "rf-101", status, fmt.Sprintf("note-%d", i), fmt.Sprintf("user-%d", i)))
			if err != nil {
				t.Errorf("writer %d: %v", i, err)
			}
		})
	}
	wg.Wait()

	got, found, err := s.GetReview(ctx, "riverside", "rf-101")
	if err != nil || !found {
		t.Fatalf("%v found=%v", err, found)
	}
	if got.Version != writers {
		t.Errorf("version = %d, want %d: a save was lost", got.Version, writers)
	}
	var i int
	if _, err := fmt.Sscanf(got.Note, "note-%d", &i); err != nil || got.UpdatedBy != fmt.Sprintf("user-%d", i) {
		t.Fatalf("row mixes writers: note %q by %q", got.Note, got.UpdatedBy)
	}
	wantStatus := store.StatusInProgress
	if i%2 == 0 {
		wantStatus = store.StatusReviewed
	}
	if got.Status != wantStatus {
		t.Fatalf("status %q does not belong to writer %d", got.Status, i)
	}
}

func attempt(clinic, user, key, referral, title string) store.TaskOperation {
	return store.TaskOperation{ClinicID: clinic, UserID: user, Key: key, ReferralID: referral, Title: title, Note: "note for " + title}
}

func TestBeginTaskRecordsPendingAndKeepsTheFirstRowForTheSameKey(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()

	first, err := s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-aaaaaaaa", "rf-101", "call the patient"))
	if err != nil || first.State != store.TaskPending || first.TaskID != "" || first.Title != "call the patient" || first.CreatedAt.IsZero() {
		t.Fatalf("first: %+v %v", first, err)
	}

	// The same key again, even with different content, returns the original row untouched. The caller
	// compares the content and reports the conflict.
	again, err := s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-aaaaaaaa", "rf-102", "something else"))
	if err != nil || again.ReferralID != "rf-101" || again.Title != "call the patient" || !again.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("second begin changed the row: %+v %v", again, err)
	}
}

// Two replicas receive the same retry at the same moment: one row results, and both see the first one's content.
func TestConcurrentBeginsWithOneKeyLeaveOneRow(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	const callers = 20
	var wg sync.WaitGroup
	titles := make(chan string, callers)
	for i := 0; i < callers; i++ {
		wg.Go(func() {
			got, err := s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-bbbbbbbb", "rf-101", fmt.Sprintf("title-%d", i)))
			if err != nil {
				t.Errorf("caller %d: %v", i, err)
				return
			}
			titles <- got.Title
		})
	}
	wg.Wait()
	close(titles)

	first := ""
	for title := range titles {
		if first == "" {
			first = title
		}
		if title != first {
			t.Fatalf("callers saw different rows: %q and %q", first, title)
		}
	}
	list, _ := s.ListTaskOperations(ctx, "riverside", "rf-101")
	if len(list) != 1 {
		t.Fatalf("%d rows for one key", len(list))
	}
}

func TestConfirmTaskStoresTheReceiptAndNeverGoesBack(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	op, _ := s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-cccccccc", "rf-101", "call"))

	if err := s.ConfirmTask(ctx, op, "task-123", "2026-11-13T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.BeginTask(ctx, op)
	if got.State != store.TaskConfirmed || got.TaskID != "task-123" || got.TaskCreatedAt != "2026-11-13T10:00:00Z" {
		t.Fatalf("after confirm: %+v", got)
	}

	// A late failure report or a second receipt cannot undo or change a confirmed operation.
	_ = s.SetTaskState(ctx, op, store.TaskUncertain)
	_ = s.ConfirmTask(ctx, op, "task-999", "2030-01-01T00:00:00Z")
	got, _ = s.BeginTask(ctx, op)
	if got.State != store.TaskConfirmed || got.TaskID != "task-123" {
		t.Fatalf("a confirmed operation changed: %+v", got)
	}
}

func TestSetTaskStateMovesAnOperationToUncertainOrRejected(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	op, _ := s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-dddddddd", "rf-106", "call"))

	if err := s.SetTaskState(ctx, op, store.TaskUncertain); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.BeginTask(ctx, op); got.State != store.TaskUncertain || !got.UpdatedAt.After(got.CreatedAt) {
		t.Fatalf("uncertain: %+v", got)
	}
	// An uncertain operation can still be retried and confirmed.
	if err := s.ConfirmTask(ctx, op, "task-1", "2026-11-13T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.BeginTask(ctx, op); got.State != store.TaskConfirmed {
		t.Fatalf("confirm after uncertain: %+v", got)
	}

	// The database refuses a state it does not know (checked on a pending operation, since a confirmed one is never updated).
	fresh, _ := s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-pppppppp", "rf-106", "call"))
	if err := s.SetTaskState(ctx, fresh, "invented"); err == nil {
		t.Error("an unknown state was accepted")
	}
}

func TestTaskKeysAreScopedToClinicAndUser(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	const key = "key-eeeeeeee"
	a, _ := s.BeginTask(ctx, attempt("riverside", "coord-riverside", key, "rf-101", "riverside coordinator"))
	b, _ := s.BeginTask(ctx, attempt("riverside", "other-user", key, "rf-101", "another user"))
	c, _ := s.BeginTask(ctx, attempt("hillview", "coord-riverside", key, "rf-111", "another clinic"))
	if a.Title != "riverside coordinator" || b.Title != "another user" || c.Title != "another clinic" {
		t.Fatalf("one key collided across users or clinics: %q %q %q", a.Title, b.Title, c.Title)
	}
	// Confirming one does not confirm the others.
	_ = s.ConfirmTask(ctx, a, "task-a", "t")
	if got, _ := s.BeginTask(ctx, b); got.State != store.TaskPending {
		t.Fatalf("another user's operation changed: %+v", got)
	}
}

func TestListTaskOperationsIsScopedByClinicAndReferralAndHidesRejected(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	first, _ := s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-ffffffff", "rf-101", "first"))
	_, _ = s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-gggggggg", "rf-102", "other referral"))
	_, _ = s.BeginTask(ctx, attempt("hillview", "coord-hillview", "key-hhhhhhhh", "rf-101", "other clinic"))
	rejected, _ := s.BeginTask(ctx, attempt("riverside", "coord-riverside", "key-iiiiiiii", "rf-101", "rejected"))
	_ = s.SetTaskState(ctx, rejected, store.TaskRejected)
	second, _ := s.BeginTask(ctx, attempt("riverside", "coord-2", "key-jjjjjjjj", "rf-101", "second"))
	_ = s.ConfirmTask(ctx, second, "task-2", "t")

	list, err := s.ListTaskOperations(ctx, "riverside", "rf-101")
	if err != nil || len(list) != 2 || list[0].Key != first.Key || list[1].Key != second.Key {
		t.Fatalf("%+v %v", list, err)
	}
	if empty, _ := s.ListTaskOperations(ctx, "riverside", "rf-199"); empty == nil || len(empty) != 0 {
		t.Fatalf("a referral with no operations should list as an empty slice, got %#v", empty)
	}
}

func TestDatabaseRequiresATaskIdExactlyWhenConfirmed(t *testing.T) {
	_, url := open(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	const insert = `INSERT INTO task_operations (clinic_id, user_id, idempotency_key, referral_id, title, note, state, task_id)
	                VALUES ('n', 'u', $1, 'rf-101', 't', 'n', $2, $3)`
	taskID := "task-1"
	if _, err := conn.Exec(ctx, insert, "key-kkkkkkkk", "confirmed", nil); err == nil {
		t.Error("a confirmed operation without a task id was stored")
	}
	if _, err := conn.Exec(ctx, insert, "key-llllllll", "uncertain", taskID); err == nil {
		t.Error("an unconfirmed operation with a task id was stored")
	}
	if _, err := conn.Exec(ctx, insert, "key-mmmmmmmm", "invented", nil); err == nil {
		t.Error("an unknown state was stored")
	}
	if _, err := conn.Exec(ctx, insert, "key-nnnnnnnn", "confirmed", taskID); err != nil {
		t.Errorf("a valid confirmed operation was rejected: %v", err)
	}
}
