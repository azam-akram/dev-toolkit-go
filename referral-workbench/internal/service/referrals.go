package service

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/store"
)

const (
	maxQueryLength     = 100
	maxReferralPages   = 50 // stops a misbehaving platform from paging forever
	patientLookupLimit = 5  // concurrent patient lookups per request
)

// PatientSummary is the patient detail shown in the worklist. It leaves out the phone number.
type PatientSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DateOfBirth string `json:"dateOfBirth"`
}

// WorklistItem is one row of the worklist. Patient is null when the patient record could not be loaded;
// the row is still shown.
type WorklistItem struct {
	ID         string          `json:"id"`
	Patient    *PatientSummary `json:"patient"`
	Specialty  string          `json:"specialty"`
	ReceivedAt string          `json:"receivedAt"`
	Reason     string          `json:"reason"`
	// ReviewStatus is in_progress, reviewed or not_started, read fresh from the database on every request.
	ReviewStatus string `json:"reviewStatus"`
}

// Worklist is the list result. Total counts every referral before the search filter, so the UI can tell
// an empty list (total 0) from a search with no matches (total above 0, no items).
type Worklist struct {
	Items []WorklistItem `json:"items"`
	Total int            `json:"total"`
	Cache CacheInfo      `json:"cache"`
}

// Where the worklist's referral data came from.
const (
	CacheHit         = "hit"         // served from Redis
	CacheMiss        = "miss"        // not in Redis: fetched from the platform
	CacheRefreshed   = "refreshed"   // the caller asked for fresh data: fetched from the platform
	CacheUnavailable = "unavailable" // Redis failed: fetched from the platform without it
)

// CacheInfo tells the UI how fresh the referral data is. Review status is never part of what is cached, so it is
// always current whatever this says.
type CacheInfo struct {
	Status     string    `json:"status"`
	FetchedAt  time.Time `json:"fetchedAt"`  // when the referral data was fetched from the platform
	TTLSeconds int       `json:"ttlSeconds"` // how long an entry lives: the most a cached list can lag the platform
}

// cachedWorklist is what is stored in Redis: the platform's referrals with their patients, and when they were fetched.
// ReviewStatus is deliberately left empty here; it is merged in fresh from Postgres on every request.
type cachedWorklist struct {
	FetchedAt time.Time      `json:"fetchedAt"`
	Items     []WorklistItem `json:"items"`
}

// worklistKey names a clinic's entry. The clinic comes from the platform session, so one clinic can never be served
// another's entry. "v1" lets the stored format change later without reading old entries as new ones.
func worklistKey(clinicID string) string { return "worklist:" + clinicID + ":v1" }

// ReferralDetail is everything needed to review one referral. Patient is null and Documents empty when
// those sources were unavailable; Readiness then reports "unknown" for the affected items.
type ReferralDetail struct {
	Referral  model.Referral   `json:"referral"`
	Patient   *model.Patient   `json:"patient"`
	Documents []model.Document `json:"documents"`
	Readiness Readiness        `json:"readiness"`
	Review    *Review          `json:"review"` // null until someone saves one
}

// Worklist returns the caller's clinic referrals, filtered by the search text if there is any. Clinic scope comes
// from the caller's platform credential, never from an argument.
//
// The platform's referrals and patients may come from Redis, at most cacheTTL old; refresh forces a fetch from the
// platform and replaces the entry. Review status is always read from Postgres, never from the cache.
func (s *Service) Worklist(ctx context.Context, caller Caller, query string, refresh bool) (Worklist, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	if utf8.RuneCountInString(query) > maxQueryLength {
		return Worklist{}, model.Fail(http.StatusBadRequest, "invalid_query", "The search text is too long.")
	}
	items, info, err := s.platformWorklist(ctx, caller, refresh)
	if err != nil {
		return Worklist{}, err
	}

	reviews, err := s.store.ListReviews(ctx, caller.Session.ClinicID)
	if err != nil {
		return Worklist{}, s.reviewsUnavailable(err)
	}
	statuses := make(map[string]string, len(reviews))
	for _, review := range reviews {
		statuses[review.ReferralID] = review.Status
	}
	for i := range items {
		items[i].ReviewStatus = ReviewNotStarted
		if status, ok := statuses[items[i].ID]; ok {
			items[i].ReviewStatus = status
		}
	}

	matching := []WorklistItem{}
	for _, item := range items {
		if matches(item, query) {
			matching = append(matching, item)
		}
	}
	return Worklist{Items: matching, Total: len(items), Cache: info}, nil
}

// platformWorklist returns the clinic's referrals with their patients, from Redis when it can and from the platform
// otherwise. A Redis failure is never an error: the platform is asked instead and the result says "unavailable".
func (s *Service) platformWorklist(ctx context.Context, caller Caller, refresh bool) ([]WorklistItem, CacheInfo, error) {
	key := worklistKey(caller.Session.ClinicID)
	info := CacheInfo{TTLSeconds: int(s.cacheTTL / time.Second)}
	redisWorks := true

	if !refresh {
		raw, found, err := s.cache.Get(ctx, key)
		switch {
		case err != nil:
			redisWorks = false
			s.log.Warn("worklist cache read failed; using the platform", "error", err)
		case found:
			var cached cachedWorklist
			if err := json.Unmarshal(raw, &cached); err == nil {
				info.Status, info.FetchedAt = CacheHit, cached.FetchedAt
				return cached.Items, info, nil
			}
			s.log.Warn("worklist cache entry is unreadable; replacing it")
		}
	}

	referrals, err := allReferrals(caller.Platform)
	if err != nil {
		return nil, info, err
	}
	items := worklistItems(caller.Platform, referrals)
	info.FetchedAt = time.Now().UTC()
	info.Status = CacheMiss
	if refresh {
		info.Status = CacheRefreshed
	}
	if !redisWorks {
		// The read just failed, so skip the write: a broken Redis costs one bounded attempt per request, not two.
		info.Status = CacheUnavailable
		return items, info, nil
	}

	// A list with a missing patient (a lookup failed) is not stored: keeping it for the whole TTL would hide the
	// platform's recovery. It is served this once and fetched again next time.
	if complete(items) {
		payload, err := json.Marshal(cachedWorklist{FetchedAt: info.FetchedAt, Items: items})
		if err == nil {
			err = s.cache.Set(ctx, key, payload, s.cacheTTL)
		}
		if err != nil {
			s.log.Warn("worklist cache write failed", "error", err)
			info.Status = CacheUnavailable
		}
	}
	return items, info, nil
}

// complete reports whether every row has its patient.
func complete(items []WorklistItem) bool {
	for _, item := range items {
		if item.Patient == nil {
			return false
		}
	}
	return true
}

// Referral returns one referral with its patient, letters and readiness. A referral outside the caller's
// clinic is a 404 from the platform, which is passed on without revealing anything.
func (s *Service) Referral(ctx context.Context, caller Caller, id string) (ReferralDetail, error) {
	referral, err := caller.Platform.Referral(id)
	if err != nil {
		return ReferralDetail{}, err
	}
	// The patient and documents may fail independently. Keep whatever loaded, and let the readiness
	// check say what could not be checked.
	patient, patientErr := caller.Platform.Patient(referral.PatientID)
	documents, documentsErr := caller.Platform.Documents(referral.ID)

	detail := ReferralDetail{
		Referral:  referral,
		Documents: []model.Document{},
		Readiness: assess(referral, patient, patientErr, documents, documentsErr),
	}
	if patientErr == nil {
		detail.Patient = &patient
	}
	if documentsErr == nil {
		detail.Documents = ownDocuments(referral, documents)
	}

	review, found, err := s.store.GetReview(ctx, caller.Session.ClinicID, referral.ID)
	if err != nil {
		return ReferralDetail{}, s.reviewsUnavailable(err)
	}
	if found {
		detail.Review = &review
	}
	return detail, nil
}

// allReferrals follows the platform's cursor until the last page.
func allReferrals(platform Platform) ([]model.Referral, error) {
	var all []model.Referral
	var cursor *string
	for range maxReferralPages {
		page, err := platform.Referrals(cursor)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.NextCursor == nil {
			return all, nil
		}
		cursor = page.NextCursor
	}
	return nil, model.Fail(http.StatusBadGateway, "invalid_platform_response", "The platform returned too many pages of referrals.")
}

// worklistItems adds each referral's patient. Lookups run a few at a time; a failed lookup leaves that
// row's Patient null instead of failing the whole list.
func worklistItems(platform Platform, referrals []model.Referral) []WorklistItem {
	items := make([]WorklistItem, len(referrals))
	slots := make(chan struct{}, patientLookupLimit)
	var wg sync.WaitGroup
	for i, referral := range referrals {
		items[i] = WorklistItem{ID: referral.ID, Specialty: referral.Specialty, ReceivedAt: referral.ReceivedAt, Reason: referral.Reason}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if patient, err := platform.Patient(referral.PatientID); err == nil {
				items[i].Patient = &PatientSummary{ID: patient.ID, Name: patient.Name, DateOfBirth: patient.DateOfBirth}
			}
		})
	}
	wg.Wait()
	return items
}

// matches reports whether the lower-case query appears in the referral ID, patient name, specialty or reason.
// An empty query matches everything.
func matches(item WorklistItem, query string) bool {
	if query == "" {
		return true
	}
	fields := []string{item.ID, item.Specialty, item.Reason}
	if item.Patient != nil {
		fields = append(fields, item.Patient.Name)
	}
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), query) {
			return true
		}
	}
	return false
}

// Overall readiness.
const (
	StatusReady            = "ready"
	StatusNeedsInformation = "needs_information"
	StatusUnknown          = "unknown"
)

// Result of one checklist item.
const (
	ResultOK      = "ok"
	ResultMissing = "missing" // confirmed absent
	ResultUnknown = "unknown" // the source could not be checked
)

// ReadinessCheck is one item of the intake checklist: reason, phone or letter.
type ReadinessCheck struct {
	Name    string `json:"name"`
	Result  string `json:"result"`
	Message string `json:"message"`
}

// Readiness is the explained outcome of the intake checklist. It is administrative only; it makes no
// clinical judgement.
type Readiness struct {
	Status string           `json:"status"`
	Checks []ReadinessCheck `json:"checks"`
}

// belongsTo reports whether a document is a letter for this exact referral and patient. Both IDs must
// match: names are not unique and patient IDs repeat across clinics.
func belongsTo(document model.Document, referral model.Referral) bool {
	return document.ReferralID == referral.ID && document.PatientID == referral.PatientID
}

// ownDocuments keeps only the documents that belong to the referral.
func ownDocuments(referral model.Referral, documents []model.Document) []model.Document {
	own := []model.Document{}
	for _, document := range documents {
		if belongsTo(document, referral) {
			own = append(own, document)
		}
	}
	return own
}

// assess runs the checklist. A source that failed to load gives "unknown", never "missing": being unable
// to check is not the same as confirming something is absent.
//
// Overall: any missing item gives needs_information (the coordinator can act on it now); otherwise any
// unknown item gives unknown; otherwise ready.
func assess(referral model.Referral, patient model.Patient, patientErr error, documents []model.Document, documentsErr error) Readiness {
	checks := []ReadinessCheck{
		reasonCheck(referral),
		phoneCheck(patient, patientErr),
		letterCheck(referral, documents, documentsErr),
	}
	status := StatusReady
	for _, check := range checks {
		switch check.Result {
		case ResultMissing:
			return Readiness{Status: StatusNeedsInformation, Checks: checks}
		case ResultUnknown:
			status = StatusUnknown
		}
	}
	return Readiness{Status: status, Checks: checks}
}

func reasonCheck(referral model.Referral) ReadinessCheck {
	if strings.TrimSpace(referral.Reason) == "" {
		return ReadinessCheck{"reason", ResultMissing, "No referral reason has been recorded."}
	}
	return ReadinessCheck{"reason", ResultOK, "A referral reason is recorded."}
}

func phoneCheck(patient model.Patient, err error) ReadinessCheck {
	switch {
	case err != nil && model.Status(err) == http.StatusNotFound:
		return ReadinessCheck{"phone", ResultMissing, "The patient record was not found."}
	case err != nil:
		return ReadinessCheck{"phone", ResultUnknown, "The patient record could not be checked right now."}
	case patient.Phone == nil || strings.TrimSpace(*patient.Phone) == "":
		return ReadinessCheck{"phone", ResultMissing, "No patient contact phone number is recorded."}
	}
	return ReadinessCheck{"phone", ResultOK, "A patient contact phone number is recorded."}
}

func letterCheck(referral model.Referral, documents []model.Document, err error) ReadinessCheck {
	if err != nil {
		return ReadinessCheck{"letter", ResultUnknown, "Supporting letters could not be checked because the documents source is unavailable."}
	}
	for _, document := range documents {
		if belongsTo(document, referral) {
			return ReadinessCheck{"letter", ResultOK, "Supporting letter " + document.ID + " belongs to this patient and referral."}
		}
	}
	return ReadinessCheck{"letter", ResultMissing, "No supporting letter belongs to this patient and referral."}
}

const maxNoteLength = 4000 // characters; the database enforces the same limit

// ReviewNotStarted is the review status of a referral nobody has saved a review for.
const ReviewNotStarted = "not_started"

// ReviewInput is what a coordinator submits. Clinic, referral and author are never part of it: they come
// from the platform session and the URL.
type ReviewInput struct {
	Status string `json:"status"`
	Note   string `json:"note"`
}

// SaveReview saves the caller's review of a referral, replacing any earlier one: last write wins (D3).
// Only coordinators may save, and only for referrals in their own clinic.
func (s *Service) SaveReview(ctx context.Context, caller Caller, referralID string, input ReviewInput) (Review, error) {
	if !caller.CanWrite() {
		return Review{}, model.Fail(http.StatusForbidden, "forbidden", "This identity cannot save reviews.")
	}
	input.Note = strings.TrimSpace(input.Note)
	if input.Status != store.StatusInProgress && input.Status != store.StatusReviewed {
		return Review{}, model.Fail(http.StatusBadRequest, "invalid_review", "Status must be in_progress or reviewed.")
	}
	if utf8.RuneCountInString(input.Note) > maxNoteLength {
		return Review{}, model.Fail(http.StatusBadRequest, "invalid_review", "The note is too long.")
	}
	// The platform answers 404 for a referral outside the caller's clinic, so a review can only be written
	// for a referral this user is allowed to see.
	referral, err := caller.Platform.Referral(referralID)
	if err != nil {
		return Review{}, err
	}
	saved, err := s.store.SaveReview(ctx, Review{
		ClinicID:   caller.Session.ClinicID,
		ReferralID: referral.ID,
		Status:     input.Status,
		Note:       input.Note,
		UpdatedBy:  caller.Session.UserID,
	})
	if err != nil {
		return Review{}, s.reviewsUnavailable(err)
	}
	return saved, nil
}

// The platform's rule for an Idempotency-Key: 8-100 ASCII letters, digits, hyphens or underscores.
var keyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{8,100}$`)

// TaskDraft is what a coordinator reviews, edits and then confirms. The referral comes from the URL.
type TaskDraft struct {
	Title string `json:"title"`
	Note  string `json:"note"`
}

// TaskOperation is one attempt to create a task, as shown to the UI. State is pending, uncertain or confirmed.
// An uncertain operation is retried with its IdempotencyKey, which is shown only to the user who made it.
type TaskOperation struct {
	IdempotencyKey string      `json:"idempotencyKey,omitempty"`
	State          string      `json:"state"`
	Title          string      `json:"title"`
	Note           string      `json:"note"`
	Task           *model.Task `json:"task"` // the platform's receipt; null until confirmed
	Mine           bool        `json:"mine"`
	CreatedAt      time.Time   `json:"createdAt"`
	UpdatedAt      time.Time   `json:"updatedAt"`
}

// ConfirmTask creates a follow-up task at the platform after the coordinator explicitly confirms it.
//
// The attempt is recorded in Postgres BEFORE the platform is called. If the platform saves the task but its
// answer is lost, the record is still there, and retrying with the same key and the same content returns the
// original receipt instead of creating a second task. Success is reported only when the platform returned a
// receipt; anything else that is not a clear refusal is reported as an uncertain outcome.
func (s *Service) ConfirmTask(ctx context.Context, caller Caller, referralID, key string, draft TaskDraft) (model.TaskResult, error) {
	if !caller.CanWrite() {
		return model.TaskResult{}, model.Fail(http.StatusForbidden, "forbidden", "This identity cannot create tasks.")
	}
	if !keyPattern.MatchString(key) {
		return model.TaskResult{}, model.Fail(http.StatusBadRequest, "invalid_idempotency_key", "Send an Idempotency-Key of 8 to 100 letters, digits, hyphens or underscores.")
	}
	input, err := normalizeTask(referralID, draft)
	if err != nil {
		return model.TaskResult{}, err
	}
	// The platform answers 404 for a referral outside the caller's clinic.
	if _, err := caller.Platform.Referral(referralID); err != nil {
		return model.TaskResult{}, err
	}

	op, err := s.store.BeginTask(ctx, store.TaskOperation{
		ClinicID: caller.Session.ClinicID, UserID: caller.Session.UserID, Key: key,
		ReferralID: input.ReferralID, Title: input.Title, Note: input.Note,
	})
	if err != nil {
		// Without a record there would be no way to recover a lost response, so the platform is not called.
		return model.TaskResult{}, s.operationsUnavailable(err)
	}
	if op.ReferralID != input.ReferralID || op.Title != input.Title || op.Note != input.Note {
		return model.TaskResult{}, model.Fail(http.StatusConflict, "idempotency_conflict",
			"This Idempotency-Key was already used for a different task. Use a new key for a changed task.")
	}
	if op.State == store.TaskConfirmed {
		return receipt(op, true), nil // already done, possibly through another replica
	}

	result, err := caller.Platform.CreateTask(key, input)
	if err != nil {
		return model.TaskResult{}, s.afterFailedCreate(ctx, op, err)
	}
	// The platform's receipt is the evidence of success. If recording it fails, the user still gets the receipt;
	// the next retry with this key will replay it from the platform and record it then.
	if err := s.store.ConfirmTask(ctx, op, result.Task.ID, result.Task.CreatedAt); err != nil {
		s.log.Error("could not record a confirmed task", "error", err, "task", result.Task.ID)
	}
	return result, nil
}

// afterFailedCreate decides what a failed platform call means. A 4xx is a clear refusal: nothing was created.
// Anything else (a timeout, a 5xx, an unreadable answer) leaves the outcome unknown, because the platform may have
// saved the task before the answer was lost, so the operation is kept for a retry.
func (s *Service) afterFailedCreate(ctx context.Context, op store.TaskOperation, err error) error {
	if status := model.Status(err); status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		if markErr := s.store.SetTaskState(ctx, op, store.TaskRejected); markErr != nil {
			s.log.Error("could not record a rejected task", "error", markErr)
		}
		return err
	}
	if markErr := s.store.SetTaskState(ctx, op, store.TaskUncertain); markErr != nil {
		s.log.Error("could not record an uncertain task", "error", markErr)
	}
	return model.Fail(http.StatusGatewayTimeout, "outcome_unknown",
		"The platform did not confirm whether the task was created. Retry with the same Idempotency-Key and the same content; a task will not be created twice.")
}

// TaskOperations lists the task attempts for a referral in the caller's clinic, oldest first, so the UI can show
// confirmed tasks and offer a retry for uncertain ones. Anyone who can read the referral can read this; only the
// user who made an attempt sees its key.
func (s *Service) TaskOperations(ctx context.Context, caller Caller, referralID string) ([]TaskOperation, error) {
	referral, err := caller.Platform.Referral(referralID)
	if err != nil {
		return nil, err
	}
	stored, err := s.store.ListTaskOperations(ctx, caller.Session.ClinicID, referral.ID)
	if err != nil {
		return nil, s.operationsUnavailable(err)
	}
	operations := make([]TaskOperation, 0, len(stored))
	for _, op := range stored {
		view := TaskOperation{State: op.State, Title: op.Title, Note: op.Note, Mine: op.UserID == caller.Session.UserID,
			CreatedAt: op.CreatedAt, UpdatedAt: op.UpdatedAt}
		if view.Mine {
			view.IdempotencyKey = op.Key
		}
		if op.State == store.TaskConfirmed {
			task := receipt(op, false).Task
			view.Task = &task
		}
		operations = append(operations, view)
	}
	return operations, nil
}

// normalizeTask trims the draft and applies the platform's limits, so a bad draft is refused before anything is recorded.
func normalizeTask(referralID string, draft TaskDraft) (model.TaskInput, error) {
	input := model.TaskInput{ReferralID: referralID, Title: strings.TrimSpace(draft.Title), Note: strings.TrimSpace(draft.Note)}
	if input.ReferralID == "" || utf8.RuneCountInString(input.ReferralID) > 80 ||
		input.Title == "" || utf8.RuneCountInString(input.Title) > 200 ||
		input.Note == "" || utf8.RuneCountInString(input.Note) > 2000 {
		return input, model.Fail(http.StatusBadRequest, "invalid_task", "A task needs a title (up to 200 characters) and a note (up to 2000).")
	}
	return input, nil
}

// receipt rebuilds the platform's receipt from a confirmed operation.
func receipt(op store.TaskOperation, replayed bool) model.TaskResult {
	return model.TaskResult{
		Task: model.Task{
			TaskInput: model.TaskInput{ReferralID: op.ReferralID, Title: op.Title, Note: op.Note},
			ID:        op.TaskID, CreatedAt: op.TaskCreatedAt, CreatedBy: op.UserID,
		},
		Replayed: replayed,
	}
}
