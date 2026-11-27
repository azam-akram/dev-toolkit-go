package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/store"
	"dev-toolkit-go/referral-workbench/internal/storetest"
)

// fake is a Platform whose behaviour each test sets. Calling a method the test did not set panics, which
// shows the service reaching for data the test did not expect it to need.
type fake struct {
	referrals  func(cursor *string) (model.ReferralPage, error)
	referral   func(id string) (model.Referral, error)
	patient    func(id string) (model.Patient, error)
	documents  func(id string) ([]model.Document, error)
	createTask func(key string, input model.TaskInput) (model.TaskResult, error)
}

func (f fake) Referrals(c *string) (model.ReferralPage, error) { return f.referrals(c) }

func (f fake) Referral(id string) (model.Referral, error) { return f.referral(id) }

func (f fake) Patient(id string) (model.Patient, error) { return f.patient(id) }

func (f fake) Documents(id string) ([]model.Document, error) { return f.documents(id) }

func (f fake) CreateTask(key string, in model.TaskInput) (model.TaskResult, error) {
	return f.createTask(key, in)
}

// samplePlatform serves three referrals over two pages: rf-101 and rf-102 on the first, rf-103 on the second.
func samplePlatform() fake {
	referrals := map[string]model.Referral{
		"rf-101": {ID: "rf-101", PatientID: "p1", Specialty: "General medicine", Reason: "Review of history"},
		"rf-102": {ID: "rf-102", PatientID: "p2", Specialty: "General medicine", Reason: "Follow-up"},
		"rf-103": {ID: "rf-103", PatientID: "p3", Specialty: "Cardiology", Reason: ""},
	}
	patients := map[string]model.Patient{
		"p1": {ID: "p1", Name: "Priya Nair", DateOfBirth: "1988-05-21"},
		"p2": {ID: "p2", Name: "Priya Nair", DateOfBirth: "1969-11-08"},
		"p3": {ID: "p3", Name: "Omar Haddad", DateOfBirth: "1990-01-01"},
	}
	next := "2"
	return fake{
		referrals: func(c *string) (model.ReferralPage, error) {
			if c == nil {
				return model.ReferralPage{Items: []model.Referral{referrals["rf-101"], referrals["rf-102"]}, NextCursor: &next}, nil
			}
			return model.ReferralPage{Items: []model.Referral{referrals["rf-103"]}}, nil
		},
		referral: func(id string) (model.Referral, error) {
			if r, ok := referrals[id]; ok {
				return r, nil
			}
			return model.Referral{}, model.Fail(404, "not_found", "Referral not found in this clinic.")
		},
		patient: func(id string) (model.Patient, error) {
			if p, ok := patients[id]; ok {
				return p, nil
			}
			return model.Patient{}, model.Fail(404, "not_found", "Patient not found in this clinic.")
		},
		documents: func(id string) ([]model.Document, error) { return nil, nil },
	}
}

func ids(w Worklist) string {
	out := []string{}
	for _, item := range w.Items {
		out = append(out, item.ID)
	}
	return strings.Join(out, ",")
}

func TestWorklistFollowsEveryPage(t *testing.T) {
	w, err := newService().Worklist(context.Background(), caller(samplePlatform()), "", false)
	if err != nil || w.Total != 3 || ids(w) != "rf-101,rf-102,rf-103" {
		t.Fatalf("%+v %v", w, err)
	}
	if w.Items[0].Patient == nil || w.Items[0].Patient.Name != "Priya Nair" {
		t.Fatalf("patient not joined: %+v", w.Items[0])
	}
	for _, item := range w.Items {
		if item.Patient != nil && strings.Contains(item.Patient.ID+item.Patient.Name+item.Patient.DateOfBirth, "555") {
			t.Fatal("the worklist exposes a phone number")
		}
	}
}

func TestWorklistSearch(t *testing.T) {
	for query, want := range map[string]string{
		"":                  "rf-101,rf-102,rf-103",
		"priya":             "rf-101,rf-102",
		"PRIYA":             "rf-101,rf-102",
		"  priya  ":         "rf-101,rf-102",
		"omar haddad":       "rf-103",
		"rf-102":            "rf-102",
		"cardio":            "rf-103",
		"follow":            "rf-102",
		"general medicine":  "rf-101,rf-102",
		"nothing like this": "",
	} {
		w, err := newService().Worklist(context.Background(), caller(samplePlatform()), query, false)
		if err != nil || ids(w) != want {
			t.Errorf("%q: got %q (%v), want %q", query, ids(w), err, want)
		}
		if w.Total != 3 {
			t.Errorf("%q: total = %d, want 3 (the count before filtering)", query, w.Total)
		}
		if w.Items == nil {
			t.Errorf("%q: items is nil, which would serialise as null", query)
		}
	}
}

func TestWorklistRejectsAnOverlongSearch(t *testing.T) {
	_, err := newService().Worklist(context.Background(), caller(samplePlatform()), strings.Repeat("a", maxQueryLength+1), false)
	if model.Status(err) != 400 {
		t.Fatalf("101 characters: %v", err)
	}
	if _, err := newService().Worklist(context.Background(), caller(samplePlatform()), strings.Repeat("a", maxQueryLength), false); err != nil {
		t.Fatalf("100 characters was rejected: %v", err)
	}
}

func TestWorklistGivesUpOnAnEndlessCursor(t *testing.T) {
	cursor := "again"
	p := samplePlatform()
	p.referrals = func(*string) (model.ReferralPage, error) {
		return model.ReferralPage{Items: []model.Referral{{ID: "rf-101", PatientID: "p1"}}, NextCursor: &cursor}, nil
	}
	if _, err := newService().Worklist(context.Background(), caller(p), "", false); model.Status(err) != 502 {
		t.Fatalf("endless paging: %v", err)
	}
}

func TestWorklistPassesPlatformFailuresThrough(t *testing.T) {
	p := samplePlatform()
	p.referrals = func(*string) (model.ReferralPage, error) { return model.ReferralPage{}, unavailable }
	if _, err := newService().Worklist(context.Background(), caller(p), "", false); model.Status(err) != 503 {
		t.Fatalf("got %v", err)
	}
}

func TestWorklistKeepsRowsWhoseLookupFails(t *testing.T) {
	p := samplePlatform()
	inner := p.patient
	p.patient = func(id string) (model.Patient, error) {
		if id == "p2" {
			return model.Patient{}, unavailable
		}
		return inner(id)
	}
	w, err := newService().Worklist(context.Background(), caller(p), "", false)
	if err != nil || w.Total != 3 || w.Items[0].Patient == nil || w.Items[1].Patient != nil {
		t.Fatalf("%+v %v", w, err)
	}
	// A row without a patient can still be found by its other fields.
	found, _ := newService().Worklist(context.Background(), caller(p), "rf-102", false)
	if ids(found) != "rf-102" {
		t.Fatalf("row without patient not searchable: %q", ids(found))
	}
}

func TestWorklistLimitsConcurrentPatientLookups(t *testing.T) {
	const count = 30
	var running, peak atomic.Int32
	var items []model.Referral
	for i := 0; i < count; i++ {
		items = append(items, model.Referral{ID: "ref-" + strconv.Itoa(i), PatientID: "p" + strconv.Itoa(i)})
	}
	p := fake{
		referrals: func(*string) (model.ReferralPage, error) { return model.ReferralPage{Items: items}, nil },
		patient: func(id string) (model.Patient, error) {
			now := running.Add(1)
			for {
				seen := peak.Load()
				if now <= seen || peak.CompareAndSwap(seen, now) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			running.Add(-1)
			return model.Patient{ID: id, Name: id}, nil
		},
	}
	w, err := newService().Worklist(context.Background(), caller(p), "", false)
	if err != nil || w.Total != count {
		t.Fatalf("%+v %v", w, err)
	}
	if got := peak.Load(); got > patientLookupLimit {
		t.Fatalf("%d lookups ran at once, limit is %d", got, patientLookupLimit)
	}
}

func TestWorklistDoesNotShareStateBetweenCalls(t *testing.T) {
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if w, err := newService().Worklist(context.Background(), caller(samplePlatform()), "priya", false); err != nil || ids(w) != "rf-101,rf-102" {
				t.Errorf("%q %v", ids(w), err)
			}
		})
	}
	wg.Wait()
}

func TestReferralDetail(t *testing.T) {
	p := samplePlatform()
	phone := "555-0101"
	p.patient = func(id string) (model.Patient, error) {
		return model.Patient{ID: id, Name: "Priya Nair", Phone: &phone}, nil
	}
	p.documents = func(string) ([]model.Document, error) {
		return []model.Document{{ID: "doc-101", ReferralID: "rf-101", PatientID: "p1"}}, nil
	}
	d, err := newService().Referral(context.Background(), caller(p), "rf-101")
	if err != nil || d.Patient == nil || len(d.Documents) != 1 || d.Readiness.Status != StatusReady {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestReferralNotFoundIsPassedThrough(t *testing.T) {
	if _, err := newService().Referral(context.Background(), caller(samplePlatform()), "rf-199"); model.Status(err) != 404 {
		t.Fatalf("got %v", err)
	}
}

func TestUnavailablePatientMakesThePhoneCheckUnknown(t *testing.T) {
	p := samplePlatform()
	p.patient = func(string) (model.Patient, error) { return model.Patient{}, unavailable }
	p.documents = func(string) ([]model.Document, error) {
		return []model.Document{{ID: "doc-101", ReferralID: "rf-101", PatientID: "p1"}}, nil
	}
	d, err := newService().Referral(context.Background(), caller(p), "rf-101")
	if err != nil || d.Patient != nil || d.Readiness.Status != StatusUnknown || len(d.Documents) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestUnavailableDocumentsKeepThePatientAndMakeTheLetterUnknown(t *testing.T) {
	p := samplePlatform()
	phone := "555-0101"
	p.patient = func(id string) (model.Patient, error) {
		return model.Patient{ID: id, Name: "Priya Nair", Phone: &phone}, nil
	}
	p.documents = func(string) ([]model.Document, error) { return nil, unavailable }
	d, err := newService().Referral(context.Background(), caller(p), "rf-101")
	if err != nil || d.Patient == nil || d.Documents == nil || len(d.Documents) != 0 || d.Readiness.Status != StatusUnknown {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestDocumentsForAnotherPatientOrReferralAreNotShown(t *testing.T) {
	p := samplePlatform()
	phone := "555-0101"
	p.patient = func(id string) (model.Patient, error) {
		return model.Patient{ID: id, Name: "Priya Nair", Phone: &phone}, nil
	}
	// A misbehaving platform returns other people's letters; they must not count or appear.
	p.documents = func(string) ([]model.Document, error) {
		return []model.Document{
			{ID: "doc-102", ReferralID: "rf-102", PatientID: "p1"},
			{ID: "doc-109", ReferralID: "rf-101", PatientID: "p99"},
		}, nil
	}
	d, err := newService().Referral(context.Background(), caller(p), "rf-101")
	if err != nil || len(d.Documents) != 0 || d.Readiness.Status != StatusNeedsInformation {
		t.Fatalf("foreign letters accepted: %+v %v", d, err)
	}
}

func statusOf(t *testing.T, w Worklist, id string) string {
	t.Helper()
	for _, item := range w.Items {
		if item.ID == id {
			return item.ReviewStatus
		}
	}
	t.Fatalf("%s is not in the worklist", id)
	return ""
}

func TestCoordinatorSavesAReviewAttributedToThem(t *testing.T) {
	m := storetest.NewMemory()
	s := serviceWith(m)

	saved, err := s.SaveReview(ctx, caller(samplePlatform()), "rf-101", ReviewInput{Status: store.StatusInProgress, Note: "  waiting for the letter \n"})
	if err != nil || saved.Version != 1 || saved.Note != "waiting for the letter" || saved.UpdatedBy != "coord-riverside" {
		t.Fatalf("%+v %v", saved, err)
	}
	// Clinic, referral and author come from the session and the URL, so the stored row has them.
	stored, found, _ := m.GetReview(ctx, "riverside", "rf-101")
	if !found || stored.ClinicID != "riverside" || stored.ReferralID != "rf-101" || stored.UpdatedBy != "coord-riverside" {
		t.Fatalf("stored row: %+v found=%v", stored, found)
	}

	// A second save replaces the first: last write wins, and the version counts saves.
	again, err := s.SaveReview(ctx, caller(samplePlatform()), "rf-101", ReviewInput{Status: store.StatusReviewed, Note: "letter received"})
	if err != nil || again.Version != 2 || again.Status != store.StatusReviewed || again.Note != "letter received" {
		t.Fatalf("%+v %v", again, err)
	}
}

func TestReadOnlyUsersCannotSaveReviews(t *testing.T) {
	m := storetest.NewMemory()
	var platformCalls atomic.Int32
	p := samplePlatform()
	inner := p.referral
	p.referral = func(id string) (model.Referral, error) { platformCalls.Add(1); return inner(id) }

	_, err := serviceWith(m).SaveReview(ctx, viewer(p), "rf-101", ReviewInput{Status: store.StatusReviewed})
	if model.Status(err) != 403 {
		t.Fatalf("viewer save: %v", err)
	}
	if platformCalls.Load() != 0 {
		t.Error("a denied write still consulted the platform")
	}
	if list, _ := m.ListReviews(ctx, "riverside"); len(list) != 0 {
		t.Fatalf("a denied write stored %+v", list)
	}
}

func TestInvalidReviewsAreRejectedAndStoreNothing(t *testing.T) {
	m := storetest.NewMemory()
	s := serviceWith(m)
	for name, input := range map[string]ReviewInput{
		"empty status":     {Status: "", Note: "x"},
		"unknown status":   {Status: "approved", Note: "x"},
		"wrong case":       {Status: "REVIEWED", Note: "x"},
		"note too long":    {Status: store.StatusReviewed, Note: strings.Repeat("é", maxNoteLength+1)},
		"status as clinic": {Status: "riverside", Note: "x"},
	} {
		if _, err := s.SaveReview(ctx, caller(samplePlatform()), "rf-101", input); model.Status(err) != 400 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if list, _ := m.ListReviews(ctx, "riverside"); len(list) != 0 {
		t.Fatalf("invalid input stored %+v", list)
	}
	for _, ok := range []ReviewInput{
		{Status: store.StatusReviewed, Note: ""},                                   // a status alone is a valid review
		{Status: store.StatusInProgress, Note: strings.Repeat("é", maxNoteLength)}, // exactly the limit
	} {
		if _, err := s.SaveReview(ctx, caller(samplePlatform()), "rf-101", ok); err != nil {
			t.Errorf("%d-character note: %v", len([]rune(ok.Note)), err)
		}
	}
}

func TestSavingForAReferralOutsideTheClinicIsNotFoundAndStoresNothing(t *testing.T) {
	m := storetest.NewMemory()
	// The platform answers 404 for referrals that are not in the caller's clinic.
	_, err := serviceWith(m).SaveReview(ctx, caller(samplePlatform()), "rf-111", ReviewInput{Status: store.StatusReviewed})
	if model.Status(err) != 404 {
		t.Fatalf("got %v", err)
	}
	for _, clinic := range []string{"riverside", "hillview"} {
		if list, _ := m.ListReviews(ctx, clinic); len(list) != 0 {
			t.Fatalf("%s stored %+v", clinic, list)
		}
	}
}

func TestReviewsBelongToTheClinicThatSavedThem(t *testing.T) {
	m := storetest.NewMemory()
	s := serviceWith(m)
	if _, err := s.SaveReview(ctx, caller(samplePlatform()), "rf-101", ReviewInput{Status: store.StatusReviewed, Note: "riverside"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveReview(ctx, hillview(samplePlatform()), "rf-101", ReviewInput{Status: store.StatusInProgress, Note: "hillview"}); err != nil {
		t.Fatal(err)
	}

	riverside, _ := s.Referral(ctx, caller(samplePlatform()), "rf-101")
	other, _ := s.Referral(ctx, hillview(samplePlatform()), "rf-101")
	if riverside.Review == nil || riverside.Review.Note != "riverside" || other.Review == nil || other.Review.Note != "hillview" {
		t.Fatalf("clinics saw each other's reviews: %+v / %+v", riverside.Review, other.Review)
	}
	if riverside.Review.Version != 1 || other.Review.Version != 1 {
		t.Fatalf("versions: %d / %d", riverside.Review.Version, other.Review.Version)
	}
}

func TestReferralDetailIncludesTheSavedReviewForEveryone(t *testing.T) {
	s := serviceWith(storetest.NewMemory())
	before, err := s.Referral(ctx, caller(samplePlatform()), "rf-101")
	if err != nil || before.Review != nil {
		t.Fatalf("before any save: %+v %v", before.Review, err)
	}
	_, _ = s.SaveReview(ctx, caller(samplePlatform()), "rf-101", ReviewInput{Status: store.StatusReviewed, Note: "done"})

	// A read-only user can inspect the saved review.
	after, err := s.Referral(ctx, viewer(samplePlatform()), "rf-101")
	if err != nil || after.Review == nil || after.Review.Status != store.StatusReviewed || after.Review.Note != "done" {
		t.Fatalf("%+v %v", after.Review, err)
	}
}

func TestWorklistShowsTheCurrentReviewStatusOfEachReferral(t *testing.T) {
	s := serviceWith(storetest.NewMemory())
	w, _ := s.Worklist(ctx, caller(samplePlatform()), "", false)
	for _, id := range []string{"rf-101", "rf-102", "rf-103"} {
		if got := statusOf(t, w, id); got != ReviewNotStarted {
			t.Fatalf("%s before any review = %q", id, got)
		}
	}

	_, _ = s.SaveReview(ctx, caller(samplePlatform()), "rf-101", ReviewInput{Status: store.StatusInProgress})
	_, _ = s.SaveReview(ctx, caller(samplePlatform()), "rf-102", ReviewInput{Status: store.StatusReviewed})
	w, _ = s.Worklist(ctx, caller(samplePlatform()), "", false)
	if statusOf(t, w, "rf-101") != "in_progress" || statusOf(t, w, "rf-102") != "reviewed" || statusOf(t, w, "rf-103") != ReviewNotStarted {
		t.Fatalf("statuses: %+v", w.Items)
	}

	// A change shows on the very next read: nothing is cached.
	_, _ = s.SaveReview(ctx, caller(samplePlatform()), "rf-101", ReviewInput{Status: store.StatusReviewed})
	w, _ = s.Worklist(ctx, caller(samplePlatform()), "", false)
	if statusOf(t, w, "rf-101") != "reviewed" {
		t.Fatal("a saved change did not show in the next worklist")
	}

	// Another clinic's reviews never appear.
	other, _ := s.Worklist(ctx, hillview(samplePlatform()), "", false)
	if statusOf(t, other, "rf-101") != ReviewNotStarted {
		t.Fatal("a review saved in one clinic showed in another's worklist")
	}
}

func text(s string) *string { return &s }

var (
	referral = model.Referral{ID: "rf-101", PatientID: "pt-101", Reason: "Review of history"}
	patient  = model.Patient{ID: "pt-101", Name: "Priya Nair", Phone: text("555-0101")}
	letter   = model.Document{ID: "doc-101", ReferralID: "rf-101", PatientID: "pt-101"}
)

// results returns name -> result for the three checks, failing if they are not reason, phone, letter in order.
func results(t *testing.T, r Readiness) map[string]string {
	t.Helper()
	got := map[string]string{}
	var order []string
	for _, check := range r.Checks {
		got[check.Name] = check.Result
		order = append(order, check.Name)
		if check.Message == "" {
			t.Errorf("check %q has no explanation", check.Name)
		}
	}
	if len(order) != 3 || order[0] != "reason" || order[1] != "phone" || order[2] != "letter" {
		t.Fatalf("checks = %v, want reason, phone, letter", order)
	}
	return got
}

func TestAssess(t *testing.T) {
	unavailable := model.Fail(503, "documents_unavailable", "down")
	notFound := model.Fail(404, "not_found", "no such patient")

	noReason, blankReason := referral, referral
	noReason.Reason, blankReason.Reason = "", "   \n"
	noPhone, blankPhone := patient, patient
	noPhone.Phone, blankPhone.Phone = nil, text("  ")

	cases := []struct {
		name       string
		referral   model.Referral
		patient    model.Patient
		patientErr error
		documents  []model.Document
		docsErr    error
		status     string
		want       map[string]string
	}{
		{"everything present", referral, patient, nil, []model.Document{letter}, nil, StatusReady,
			map[string]string{"reason": ResultOK, "phone": ResultOK, "letter": ResultOK}},
		{"empty reason", noReason, patient, nil, []model.Document{letter}, nil, StatusNeedsInformation,
			map[string]string{"reason": ResultMissing, "phone": ResultOK, "letter": ResultOK}},
		{"blank reason", blankReason, patient, nil, []model.Document{letter}, nil, StatusNeedsInformation,
			map[string]string{"reason": ResultMissing, "phone": ResultOK, "letter": ResultOK}},
		{"no phone", referral, noPhone, nil, []model.Document{letter}, nil, StatusNeedsInformation,
			map[string]string{"reason": ResultOK, "phone": ResultMissing, "letter": ResultOK}},
		{"blank phone", referral, blankPhone, nil, []model.Document{letter}, nil, StatusNeedsInformation,
			map[string]string{"reason": ResultOK, "phone": ResultMissing, "letter": ResultOK}},
		{"no letters", referral, patient, nil, nil, nil, StatusNeedsInformation,
			map[string]string{"reason": ResultOK, "phone": ResultOK, "letter": ResultMissing}},
		{"patient record not found is a confirmed gap", referral, model.Patient{}, notFound, []model.Document{letter}, nil, StatusNeedsInformation,
			map[string]string{"reason": ResultOK, "phone": ResultMissing, "letter": ResultOK}},
		{"patient source down is unknown, not missing", referral, model.Patient{}, unavailable, []model.Document{letter}, nil, StatusUnknown,
			map[string]string{"reason": ResultOK, "phone": ResultUnknown, "letter": ResultOK}},
		{"documents source down is unknown, not missing", referral, patient, nil, nil, unavailable, StatusUnknown,
			map[string]string{"reason": ResultOK, "phone": ResultOK, "letter": ResultUnknown}},
		{"missing wins over unknown", noReason, patient, nil, nil, unavailable, StatusNeedsInformation,
			map[string]string{"reason": ResultMissing, "phone": ResultOK, "letter": ResultUnknown}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := assess(c.referral, c.patient, c.patientErr, c.documents, c.docsErr)
			if got.Status != c.status {
				t.Fatalf("status = %q, want %q (%+v)", got.Status, c.status, got.Checks)
			}
			for name, want := range c.want {
				if r := results(t, got)[name]; r != want {
					t.Errorf("%s = %q, want %q", name, r, want)
				}
			}
		})
	}
}

func TestLettersMustMatchBothPatientAndReferral(t *testing.T) {
	wrongPatient := model.Document{ID: "doc-109", ReferralID: "rf-101", PatientID: "pt-199"}
	wrongReferral := model.Document{ID: "doc-102", ReferralID: "rf-102", PatientID: "pt-101"}

	// Same referral but another patient, and same patient but another referral, are both somebody else's letter.
	got := assess(referral, patient, nil, []model.Document{wrongPatient, wrongReferral}, nil)
	if got.Status != StatusNeedsInformation || results(t, got)["letter"] != ResultMissing {
		t.Fatalf("a letter for a different patient or referral was accepted: %+v", got)
	}

	// The correct letter among wrong ones is found.
	got = assess(referral, patient, nil, []model.Document{wrongPatient, letter, wrongReferral}, nil)
	if got.Status != StatusReady {
		t.Fatalf("the correct letter was not found: %+v", got)
	}

	own := ownDocuments(referral, []model.Document{wrongPatient, letter, wrongReferral})
	if len(own) != 1 || own[0].ID != "doc-101" {
		t.Fatalf("ownDocuments = %+v, want only doc-101", own)
	}
}

// taskPlatform imitates the platform's task endpoint: it saves a task once per key, replays it when the same key
// comes again, and can lose its answer after saving. created counts tasks really saved; calls counts requests.
type taskPlatform struct {
	mu       sync.Mutex
	saved    map[string]model.TaskResult
	calls    int
	created  int
	loseNext int   // the next N saves succeed at the platform but the answer is lost (504 outcome_unknown)
	failWith error // when set, every call fails with this error and saves nothing
	last     model.TaskInput
}

func newTaskPlatform() *taskPlatform { return &taskPlatform{saved: map[string]model.TaskResult{}} }

func (p *taskPlatform) CreateTask(key string, in model.TaskInput) (model.TaskResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.last = in
	if p.failWith != nil {
		return model.TaskResult{}, p.failWith
	}
	if prior, ok := p.saved[key]; ok {
		if prior.Task.TaskInput != in {
			return model.TaskResult{}, model.Fail(409, "conflict", "key reused with different content")
		}
		prior.Replayed = true
		return prior, nil
	}
	p.created++
	result := model.TaskResult{Task: model.Task{
		TaskInput: in, ID: fmt.Sprintf("task-%d", p.created), CreatedAt: "2026-11-13T10:00:00Z", CreatedBy: "coord-riverside"}}
	p.saved[key] = result
	if p.loseNext > 0 {
		p.loseNext--
		return model.TaskResult{}, model.Fail(504, "outcome_unknown", "the destination response was lost")
	}
	return result, nil
}

// withTasks is the sample platform with its task endpoint replaced by tp.
func withTasks(tp *taskPlatform) fake {
	p := samplePlatform()
	p.createTask = tp.CreateTask
	return p
}

const key1 = "key-00000001"

func draft() TaskDraft {
	return TaskDraft{Title: "Call the patient", Note: "Confirm the appointment date."}
}

func coordinator2(p Platform) Caller {
	c := caller(p)
	c.Session.UserID = "coord-2"
	return c
}

func operationsOf(t *testing.T, s *Service, c Caller, referral string) []TaskOperation {
	t.Helper()
	ops, err := s.TaskOperations(ctx, c, referral)
	if err != nil {
		t.Fatal(err)
	}
	return ops
}

func TestConfirmTaskCreatesOneTaskAndRecordsTheReceipt(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	s := serviceWith(m)
	c := caller(withTasks(tp))

	result, err := s.ConfirmTask(ctx, c, "rf-101", key1, TaskDraft{Title: "  Call the patient ", Note: " Confirm the appointment date.\n"})
	if err != nil || result.Task.ID != "task-1" || result.Replayed {
		t.Fatalf("%+v %v", result, err)
	}
	// The platform got the trimmed content and the referral from the URL.
	if tp.last.ReferralID != "rf-101" || tp.last.Title != "Call the patient" || tp.last.Note != "Confirm the appointment date." {
		t.Fatalf("platform received %+v", tp.last)
	}

	ops := operationsOf(t, s, c, "rf-101")
	if len(ops) != 1 || ops[0].State != store.TaskConfirmed || ops[0].Task == nil || ops[0].Task.ID != "task-1" ||
		!ops[0].Mine || ops[0].IdempotencyKey != key1 || ops[0].Task.CreatedBy != "coord-riverside" {
		t.Fatalf("operations: %+v", ops)
	}
}

func TestReadOnlyUsersCannotConfirmTasks(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	_, err := serviceWith(m).ConfirmTask(ctx, viewer(withTasks(tp)), "rf-101", key1, draft())
	if model.Status(err) != 403 || tp.calls != 0 {
		t.Fatalf("err %v, platform calls %d", err, tp.calls)
	}
	if ops, _ := m.ListTaskOperations(ctx, "riverside", "rf-101"); len(ops) != 0 {
		t.Fatalf("a denied request was recorded: %+v", ops)
	}
}

func TestBadKeysAndDraftsAreRefusedBeforeAnythingIsRecordedOrSent(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	s := serviceWith(m)
	c := caller(withTasks(tp))

	for name, key := range map[string]string{
		"missing": "", "too short": "short", "too long": strings.Repeat("k", 101),
		"spaces": "key with spaces", "symbols": "key/with!symbols",
	} {
		if _, err := s.ConfirmTask(ctx, c, "rf-101", key, draft()); model.Status(err) != 400 {
			t.Errorf("key %s: %v", name, err)
		}
	}
	for name, d := range map[string]TaskDraft{
		"no title": {Title: "", Note: "n"}, "blank title": {Title: "   ", Note: "n"},
		"no note": {Title: "t", Note: ""}, "blank note": {Title: "t", Note: " \n "},
		"long title": {Title: strings.Repeat("t", 201), Note: "n"}, "long note": {Title: "t", Note: strings.Repeat("n", 2001)},
	} {
		if _, err := s.ConfirmTask(ctx, c, "rf-101", key1, d); model.Status(err) != 400 {
			t.Errorf("draft %s: %v", name, err)
		}
	}
	if tp.calls != 0 {
		t.Errorf("the platform was called %d times for invalid requests", tp.calls)
	}
	if ops, _ := m.ListTaskOperations(ctx, "riverside", "rf-101"); len(ops) != 0 {
		t.Errorf("invalid requests were recorded: %+v", ops)
	}
	// The limits themselves are allowed.
	ok := TaskDraft{Title: strings.Repeat("t", 200), Note: strings.Repeat("n", 2000)}
	if _, err := s.ConfirmTask(ctx, c, "rf-101", strings.Repeat("k", 100), ok); err != nil {
		t.Errorf("limits rejected: %v", err)
	}
}

func TestATaskForAnotherClinicsReferralIsNotFoundAndNothingIsRecorded(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	_, err := serviceWith(m).ConfirmTask(ctx, caller(withTasks(tp)), "rf-111", key1, draft())
	if model.Status(err) != 404 || tp.calls != 0 {
		t.Fatalf("err %v, platform calls %d", err, tp.calls)
	}
	if ops, _ := m.ListTaskOperations(ctx, "riverside", "rf-111"); len(ops) != 0 {
		t.Fatalf("recorded %+v", ops)
	}
}

// The case the design exists for: the platform saved the task, but the answer was lost.
func TestALostResponseIsReportedAsUncertainAndARetryFindsTheSavedTask(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	tp.loseNext = 1
	s := serviceWith(m)
	c := caller(withTasks(tp))

	result, err := s.ConfirmTask(ctx, c, "rf-103", key1, draft())
	if model.Status(err) != 504 || err.(*model.Error).Code != "outcome_unknown" {
		t.Fatalf("first attempt: %+v %v", result, err)
	}
	if result.Task.ID != "" {
		t.Fatal("success was reported without a receipt")
	}
	if tp.created != 1 {
		t.Fatalf("the platform saved %d tasks", tp.created)
	}
	ops := operationsOf(t, s, c, "rf-103")
	if len(ops) != 1 || ops[0].State != store.TaskUncertain || ops[0].Task != nil || ops[0].IdempotencyKey != key1 {
		t.Fatalf("an uncertain operation should be listed with its key for a retry: %+v", ops)
	}

	// Retrying with the same key and content returns the task the platform already saved.
	retry, err := s.ConfirmTask(ctx, c, "rf-103", key1, draft())
	if err != nil || retry.Task.ID != "task-1" || !retry.Replayed {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	if tp.created != 1 {
		t.Fatalf("a duplicate task was created: %d", tp.created)
	}
	if ops := operationsOf(t, s, c, "rf-103"); ops[0].State != store.TaskConfirmed || ops[0].Task.ID != "task-1" {
		t.Fatalf("after retry: %+v", ops)
	}
}

func TestEveryFailureThatIsNotAClearRefusalIsUncertain(t *testing.T) {
	for name, failure := range map[string]error{
		"timeout":           model.Fail(504, "platform_unavailable", "could not be completed"),
		"unreadable answer": model.Fail(502, "invalid_platform_response", "bad JSON"),
		"unavailable":       model.Fail(503, "unavailable", "down"),
		"outcome unknown":   model.Fail(504, "outcome_unknown", "lost"),
		"unexpected error":  errors.New("connection reset"),
	} {
		t.Run(name, func(t *testing.T) {
			tp, m := newTaskPlatform(), storetest.NewMemory()
			tp.failWith = failure
			s := serviceWith(m)
			c := caller(withTasks(tp))
			_, err := s.ConfirmTask(ctx, c, "rf-101", key1, draft())
			if model.Status(err) != 504 || err.(*model.Error).Code != "outcome_unknown" {
				t.Fatalf("got %v", err)
			}
			if ops := operationsOf(t, s, c, "rf-101"); len(ops) != 1 || ops[0].State != store.TaskUncertain {
				t.Fatalf("operations: %+v", ops)
			}
		})
	}
}

func TestAClearRefusalIsPassedOnAndIsNotKeptForRetry(t *testing.T) {
	for status, failure := range map[int]error{
		400: model.Fail(400, "invalid_task", "bad"), 403: model.Fail(403, "forbidden", "no"), 404: model.Fail(404, "not_found", "none"),
	} {
		tp, m := newTaskPlatform(), storetest.NewMemory()
		tp.failWith = failure
		s := serviceWith(m)
		c := caller(withTasks(tp))

		if _, err := s.ConfirmTask(ctx, c, "rf-101", key1, draft()); model.Status(err) != status {
			t.Errorf("%d: got %v", status, err)
		}
		if ops := operationsOf(t, s, c, "rf-101"); len(ops) != 0 {
			t.Errorf("%d: a refused task is listed: %+v", status, ops)
		}
		// Nothing was created, so the same key can be tried again once the cause is fixed.
		tp.failWith = nil
		if result, err := s.ConfirmTask(ctx, c, "rf-101", key1, draft()); err != nil || result.Task.ID == "" {
			t.Errorf("%d: retry after a refusal: %+v %v", status, result, err)
		}
	}
}

func TestTheSameKeyWithDifferentContentIsAConflict(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	s := serviceWith(m)
	c := caller(withTasks(tp))
	if _, err := s.ConfirmTask(ctx, c, "rf-101", key1, draft()); err != nil {
		t.Fatal(err)
	}

	for name, attempt := range map[string]struct {
		referral string
		d        TaskDraft
	}{
		"other title":    {"rf-101", TaskDraft{Title: "Different", Note: draft().Note}},
		"other note":     {"rf-101", TaskDraft{Title: draft().Title, Note: "Different"}},
		"other referral": {"rf-102", draft()},
	} {
		_, err := s.ConfirmTask(ctx, c, attempt.referral, key1, attempt.d)
		if model.Status(err) != 409 || err.(*model.Error).Code != "idempotency_conflict" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if tp.calls != 1 || tp.created != 1 {
		t.Fatalf("conflicts reached the platform: %d calls, %d created", tp.calls, tp.created)
	}
}

func TestAnEditedRetryOfAnUncertainTaskIsAConflictToo(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	tp.loseNext = 1
	s := serviceWith(m)
	c := caller(withTasks(tp))
	_, _ = s.ConfirmTask(ctx, c, "rf-103", key1, draft())

	// The platform may already hold the original task, so a changed task needs a new key.
	edited := TaskDraft{Title: draft().Title, Note: "an edit after the lost response"}
	if _, err := s.ConfirmTask(ctx, c, "rf-103", key1, edited); model.Status(err) != 409 {
		t.Fatalf("got %v", err)
	}
	if tp.calls != 1 {
		t.Fatalf("the edit reached the platform: %d calls", tp.calls)
	}
}

func TestAConfirmedTaskIsReturnedWithoutCallingThePlatformAgain(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	s := serviceWith(m)
	c := caller(withTasks(tp))
	first, _ := s.ConfirmTask(ctx, c, "rf-101", key1, draft())

	tp.failWith = model.Fail(503, "unavailable", "platform down") // the platform is down now
	again, err := s.ConfirmTask(ctx, c, "rf-101", key1, draft())
	if err != nil || again.Task.ID != first.Task.ID || !again.Replayed || tp.calls != 1 {
		t.Fatalf("%+v %v (calls %d)", again, err, tp.calls)
	}
	if again.Task.Title != first.Task.Title || again.Task.CreatedAt != first.Task.CreatedAt || again.Task.CreatedBy != first.Task.CreatedBy {
		t.Fatalf("the stored receipt differs from the original: %+v vs %+v", again.Task, first.Task)
	}
}

func TestAnotherReplicaReplaysTheSameReceipt(t *testing.T) {
	tp, shared := newTaskPlatform(), storetest.NewMemory()
	a, b := serviceWith(shared), serviceWith(shared)
	c := caller(withTasks(tp))

	first, err := a.ConfirmTask(ctx, c, "rf-101", key1, draft())
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.ConfirmTask(ctx, c, "rf-101", key1, draft())
	if err != nil || second.Task.ID != first.Task.ID || !second.Replayed || tp.created != 1 {
		t.Fatalf("%+v %v (created %d)", second, err, tp.created)
	}

	// A retry of an uncertain task through the other replica works the same way.
	tp.loseNext = 1
	if _, err := a.ConfirmTask(ctx, c, "rf-103", "key-00000002", draft()); model.Status(err) != 504 {
		t.Fatal(err)
	}
	retry, err := b.ConfirmTask(ctx, c, "rf-103", "key-00000002", draft())
	if err != nil || retry.Task.ID != "task-2" || tp.created != 2 {
		t.Fatalf("%+v %v (created %d)", retry, err, tp.created)
	}
}

func TestConcurrentRetriesOfOneKeyCreateOneTask(t *testing.T) {
	tp, shared := newTaskPlatform(), storetest.NewMemory()
	a, b := serviceWith(shared), serviceWith(shared)
	c := caller(withTasks(tp))

	var wg sync.WaitGroup
	ids := make(chan string, 20)
	for i := 0; i < 20; i++ {
		wg.Go(func() {
			s := a
			if i%2 == 1 {
				s = b
			}
			result, err := s.ConfirmTask(ctx, c, "rf-101", key1, draft())
			if err != nil {
				t.Errorf("caller %d: %v", i, err)
				return
			}
			ids <- result.Task.ID
		})
	}
	wg.Wait()
	close(ids)
	for id := range ids {
		if id != "task-1" {
			t.Errorf("a caller got %s", id)
		}
	}
	if tp.created != 1 {
		t.Fatalf("%d tasks were created", tp.created)
	}
}

func TestNothingIsSentWhenTheAttemptCannotBeRecorded(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	m.SetErr(errors.New("connection refused"))
	_, err := serviceWith(m).ConfirmTask(ctx, caller(withTasks(tp)), "rf-101", key1, draft())
	if model.Status(err) != 503 || err.(*model.Error).Code != "tasks_unavailable" || strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("got %v", err)
	}
	if tp.calls != 0 {
		t.Fatalf("the platform was called %d times with no record to recover from", tp.calls)
	}
}

// flakyStore fails to record a confirmation, as if the database dropped right after the platform answered.
type flakyStore struct {
	*storetest.Memory
	failConfirm bool
}

func (f *flakyStore) ConfirmTask(ctx context.Context, o store.TaskOperation, id, at string) error {
	if f.failConfirm {
		return errors.New("database dropped")
	}
	return f.Memory.ConfirmTask(ctx, o, id, at)
}

func TestAReceiptIsStillReturnedWhenRecordingItFailsAndTheNextRetryRecordsIt(t *testing.T) {
	tp := newTaskPlatform()
	st := &flakyStore{Memory: storetest.NewMemory(), failConfirm: true}
	s := New(st, storetest.NewMemoryCache(), testTTL, serviceWith(st.Memory).log)
	c := caller(withTasks(tp))

	result, err := s.ConfirmTask(ctx, c, "rf-101", key1, draft())
	if err != nil || result.Task.ID != "task-1" {
		t.Fatalf("the user has a receipt and must get it: %+v %v", result, err)
	}
	if ops := operationsOf(t, s, c, "rf-101"); ops[0].State != store.TaskPending {
		t.Fatalf("expected the operation to stay pending: %+v", ops)
	}

	st.failConfirm = false
	retry, err := s.ConfirmTask(ctx, c, "rf-101", key1, draft())
	if err != nil || retry.Task.ID != "task-1" || !retry.Replayed || tp.created != 1 {
		t.Fatalf("%+v %v (created %d)", retry, err, tp.created)
	}
	if ops := operationsOf(t, s, c, "rf-101"); ops[0].State != store.TaskConfirmed {
		t.Fatalf("after the retry: %+v", ops)
	}
}

func TestOnlyTheOwnerOfAnAttemptSeesItsKey(t *testing.T) {
	tp, m := newTaskPlatform(), storetest.NewMemory()
	s := serviceWith(m)
	platform := withTasks(tp)
	_, _ = s.ConfirmTask(ctx, caller(platform), "rf-101", key1, draft())

	for name, c := range map[string]Caller{"viewer": viewer(platform), "another coordinator": coordinator2(platform)} {
		ops := operationsOf(t, s, c, "rf-101")
		if len(ops) != 1 || ops[0].Mine || ops[0].IdempotencyKey != "" || ops[0].Task == nil || ops[0].Task.ID != "task-1" {
			t.Errorf("%s sees %+v", name, ops)
		}
	}
	if ops := operationsOf(t, s, hillview(platform), "rf-101"); len(ops) != 0 {
		t.Errorf("another clinic sees %+v", ops)
	}
}

func TestListingTaskOperationsNeedsAReferralInTheCallersClinicAndAWorkingStore(t *testing.T) {
	m := storetest.NewMemory()
	s := serviceWith(m)
	if _, err := s.TaskOperations(ctx, caller(samplePlatform()), "rf-111"); model.Status(err) != 404 {
		t.Errorf("other clinic's referral: %v", err)
	}
	if ops, err := s.TaskOperations(ctx, caller(samplePlatform()), "rf-101"); err != nil || ops == nil || len(ops) != 0 {
		t.Errorf("no operations should list as an empty slice: %#v %v", ops, err)
	}
	m.SetErr(errors.New("down"))
	if _, err := s.TaskOperations(ctx, caller(samplePlatform()), "rf-101"); model.Status(err) != 503 {
		t.Errorf("store down: %v", err)
	}
}

// ---------------------------------------------------------------- the worklist cache

const riversideKey = "worklist:riverside:v1"

// cachePlatform is the sample platform with a controllable first referral: reason is what rf-101 says, fetches counts
// how many full worklist fetches reached the platform, and patientsDown makes every patient lookup fail.
type cachePlatform struct {
	reason       atomic.Value
	fetches      atomic.Int32
	patientsDown atomic.Bool
}

func newCachePlatform() *cachePlatform {
	p := &cachePlatform{}
	p.reason.Store("first reason")
	return p
}

func (c *cachePlatform) platform() fake {
	p := samplePlatform()
	referrals, patient := p.referrals, p.patient
	p.referrals = func(cursor *string) (model.ReferralPage, error) {
		if cursor == nil {
			c.fetches.Add(1)
		}
		page, err := referrals(cursor)
		for i := range page.Items {
			if page.Items[i].ID == "rf-101" {
				page.Items[i].Reason = c.reason.Load().(string)
			}
		}
		return page, err
	}
	p.patient = func(id string) (model.Patient, error) {
		if c.patientsDown.Load() {
			return model.Patient{}, unavailable
		}
		return patient(id)
	}
	return p
}

func reasonOf(t *testing.T, w Worklist, id string) string {
	t.Helper()
	for _, item := range w.Items {
		if item.ID == id {
			return item.Reason
		}
	}
	t.Fatalf("%s is not in the worklist", id)
	return ""
}

func TestWorklistComesFromRedisWithinTheTTLAndFromThePlatformAfterIt(t *testing.T) {
	cache := storetest.NewMemoryCache()
	s := serviceWithCache(storetest.NewMemory(), cache)
	cp := newCachePlatform()
	c := caller(cp.platform())

	first, err := s.Worklist(ctx, c, "", false)
	if err != nil || first.Cache.Status != CacheMiss || reasonOf(t, first, "rf-101") != "first reason" || cp.fetches.Load() != 1 {
		t.Fatalf("first request: %+v %v (fetches %d)", first.Cache, err, cp.fetches.Load())
	}
	if !cache.Has(riversideKey) || first.Cache.TTLSeconds != 60 || first.Cache.FetchedAt.IsZero() {
		t.Fatalf("the entry was not stored with its lifetime: has=%v %+v", cache.Has(riversideKey), first.Cache)
	}

	// The platform changes, but a request inside the TTL is served the stored list: staleness is bounded, not zero.
	cp.reason.Store("second reason")
	second, _ := s.Worklist(ctx, c, "", false)
	if second.Cache.Status != CacheHit || reasonOf(t, second, "rf-101") != "first reason" || cp.fetches.Load() != 1 {
		t.Fatalf("second request: %+v reason %q fetches %d", second.Cache, reasonOf(t, second, "rf-101"), cp.fetches.Load())
	}
	if !second.Cache.FetchedAt.Equal(first.Cache.FetchedAt) {
		t.Fatalf("a hit should report when the data was fetched, not now: %v vs %v", second.Cache.FetchedAt, first.Cache.FetchedAt)
	}

	// One second before the TTL ends it is still served; once the TTL has passed the platform is asked again.
	cache.Advance(testTTL - time.Second)
	if w, _ := s.Worklist(ctx, c, "", false); w.Cache.Status != CacheHit {
		t.Fatalf("just inside the TTL: %+v", w.Cache)
	}
	cache.Advance(2 * time.Second)
	third, _ := s.Worklist(ctx, c, "", false)
	if third.Cache.Status != CacheMiss || reasonOf(t, third, "rf-101") != "second reason" || cp.fetches.Load() != 2 {
		t.Fatalf("after the TTL: %+v reason %q fetches %d", third.Cache, reasonOf(t, third, "rf-101"), cp.fetches.Load())
	}
}

func TestRefreshSkipsTheCacheAndReplacesTheEntry(t *testing.T) {
	cache := storetest.NewMemoryCache()
	s := serviceWithCache(storetest.NewMemory(), cache)
	cp := newCachePlatform()
	c := caller(cp.platform())
	_, _ = s.Worklist(ctx, c, "", false)

	cp.reason.Store("changed at the platform")
	refreshed, err := s.Worklist(ctx, c, "", true)
	if err != nil || refreshed.Cache.Status != CacheRefreshed || reasonOf(t, refreshed, "rf-101") != "changed at the platform" {
		t.Fatalf("%+v %v", refreshed.Cache, err)
	}
	// The refresh replaced the entry, so the next ordinary request is a hit that already has the new data.
	next, _ := s.Worklist(ctx, c, "", false)
	if next.Cache.Status != CacheHit || reasonOf(t, next, "rf-101") != "changed at the platform" || cp.fetches.Load() != 2 {
		t.Fatalf("after a refresh: %+v reason %q fetches %d", next.Cache, reasonOf(t, next, "rf-101"), cp.fetches.Load())
	}
}

func TestEachClinicHasItsOwnCacheEntry(t *testing.T) {
	cache := storetest.NewMemoryCache()
	s := serviceWithCache(storetest.NewMemory(), cache)
	cp := newCachePlatform()

	hillviewOnly := cp.platform()
	hillviewOnly.referrals = func(*string) (model.ReferralPage, error) {
		return model.ReferralPage{Items: []model.Referral{{ID: "rf-111", PatientID: "p1", Specialty: "General medicine"}}}, nil
	}

	_, _ = s.Worklist(ctx, caller(cp.platform()), "", false) // riverside fills its entry
	w, err := s.Worklist(ctx, hillview(hillviewOnly), "", false)
	if err != nil || w.Cache.Status != CacheMiss || ids(w) != "rf-111" {
		t.Fatalf("hillview must not be served riverside's list: %+v ids %q %v", w.Cache, ids(w), err)
	}
	if !cache.Has(riversideKey) || !cache.Has("worklist:hillview:v1") {
		t.Fatal("expected one entry per clinic")
	}
	if again, _ := s.Worklist(ctx, caller(cp.platform()), "", false); again.Cache.Status != CacheHit || strings.Contains(ids(again), "rf-111") {
		t.Fatalf("riverside's entry was disturbed: %+v ids %q", again.Cache, ids(again))
	}
}

// Review status and permissions are authoritative: a stored list must never decide either.
func TestReviewStatusAndPermissionsAreNeverServedFromTheCache(t *testing.T) {
	cache := storetest.NewMemoryCache()
	m := storetest.NewMemory()
	s := serviceWithCache(m, cache)
	cp := newCachePlatform()
	_, _ = s.Worklist(ctx, caller(cp.platform()), "", false) // fills the cache

	// A review saved now shows on the very next request even though that request is a cache hit.
	if _, err := s.SaveReview(ctx, caller(cp.platform()), "rf-101", ReviewInput{Status: store.StatusReviewed, Note: "done"}); err != nil {
		t.Fatal(err)
	}
	w, _ := s.Worklist(ctx, viewer(cp.platform()), "", false)
	if w.Cache.Status != CacheHit || statusOf(t, w, "rf-101") != store.StatusReviewed {
		t.Fatalf("%+v rf-101 is %q", w.Cache, statusOf(t, w, "rf-101"))
	}

	// What Redis holds has no review status in it at all.
	raw, found, _ := cache.Get(ctx, riversideKey)
	if !found || strings.Contains(string(raw), store.StatusReviewed) || strings.Contains(string(raw), ReviewNotStarted) {
		t.Fatalf("the cached entry carries review status: %s", raw)
	}

	// A list cached for a coordinator does not widen what a viewer may do.
	if _, err := s.SaveReview(ctx, viewer(cp.platform()), "rf-101", ReviewInput{Status: store.StatusInProgress}); model.Status(err) != 403 {
		t.Fatalf("a viewer saved a review after a cache hit: %v", err)
	}
}

func TestARedisOutageFallsBackToThePlatformAndSaysSo(t *testing.T) {
	cache := storetest.NewMemoryCache()
	s := serviceWithCache(storetest.NewMemory(), cache)
	cp := newCachePlatform()
	c := caller(cp.platform())
	cache.SetErr(errors.New("connection refused"))

	w, err := s.Worklist(ctx, c, "", false)
	if err != nil || w.Cache.Status != CacheUnavailable || w.Total != 3 || cp.fetches.Load() != 1 {
		t.Fatalf("%+v total %d fetches %d %v", w.Cache, w.Total, cp.fetches.Load(), err)
	}
	// The read failed, so the write is not attempted: an outage costs one bounded attempt per request.
	if gets, sets := cache.Calls(); gets != 1 || sets != 0 {
		t.Fatalf("redis calls during an outage: %d reads, %d writes", gets, sets)
	}
	if again, _ := s.Worklist(ctx, c, "", false); again.Cache.Status != CacheUnavailable || cp.fetches.Load() != 2 {
		t.Fatalf("every request is served by the platform while Redis is down: %+v fetches %d", again.Cache, cp.fetches.Load())
	}

	cache.SetErr(nil) // Redis returns
	if w, _ := s.Worklist(ctx, c, "", false); w.Cache.Status != CacheMiss {
		t.Fatalf("first request after recovery: %+v", w.Cache)
	}
	if w, _ := s.Worklist(ctx, c, "", false); w.Cache.Status != CacheHit {
		t.Fatalf("second request after recovery: %+v", w.Cache)
	}
}

func TestRefreshDuringARedisOutageStillReturnsFreshData(t *testing.T) {
	cache := storetest.NewMemoryCache()
	s := serviceWithCache(storetest.NewMemory(), cache)
	cp := newCachePlatform()
	cp.reason.Store("fresh")
	cache.SetErr(errors.New("down"))

	w, err := s.Worklist(ctx, caller(cp.platform()), "", true)
	if err != nil || w.Cache.Status != CacheUnavailable || reasonOf(t, w, "rf-101") != "fresh" {
		t.Fatalf("%+v %v", w.Cache, err)
	}
}

// Losing Redis (a restart, an eviction) costs one rebuild and nothing else.
func TestLosingRedisIsRebuiltAndLosesNothing(t *testing.T) {
	cache := storetest.NewMemoryCache()
	m := storetest.NewMemory()
	s := serviceWithCache(m, cache)
	cp := newCachePlatform()
	c := caller(cp.platform())
	if _, err := s.SaveReview(ctx, c, "rf-101", ReviewInput{Status: store.StatusReviewed, Note: "kept"}); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Worklist(ctx, c, "", false)

	cache.Flush()
	w, err := s.Worklist(ctx, c, "", false)
	if err != nil || w.Cache.Status != CacheMiss || statusOf(t, w, "rf-101") != store.StatusReviewed {
		t.Fatalf("%+v %v rf-101 %q", w.Cache, err, statusOf(t, w, "rf-101"))
	}
	if stored, found, _ := m.GetReview(ctx, "riverside", "rf-101"); !found || stored.Note != "kept" {
		t.Fatalf("a saved review was affected by losing Redis: %+v", stored)
	}
	if !cache.Has(riversideKey) {
		t.Fatal("the entry was not rebuilt")
	}
}

func TestAWorklistMissingAPatientIsNotCached(t *testing.T) {
	cache := storetest.NewMemoryCache()
	s := serviceWithCache(storetest.NewMemory(), cache)
	cp := newCachePlatform()
	c := caller(cp.platform())
	cp.patientsDown.Store(true)

	w, err := s.Worklist(ctx, c, "", false)
	if err != nil || w.Total != 3 || w.Items[0].Patient != nil {
		t.Fatalf("the degraded list should still be served: %+v %v", w, err)
	}
	if cache.Has(riversideKey) {
		t.Fatal("a list with missing patients was cached, which would hide the platform's recovery for a whole TTL")
	}

	cp.patientsDown.Store(false) // the platform recovers, and the very next request sees it
	if w, _ := s.Worklist(ctx, c, "", false); w.Items[0].Patient == nil || w.Cache.Status != CacheMiss || !cache.Has(riversideKey) {
		t.Fatalf("recovery: patient %v status %q cached %v", w.Items[0].Patient, w.Cache.Status, cache.Has(riversideKey))
	}
	if w, _ := s.Worklist(ctx, c, "", false); w.Cache.Status != CacheHit {
		t.Fatalf("%+v", w.Cache)
	}
}

func TestAnUnreadableCacheEntryIsReplacedInsteadOfFailingTheRequest(t *testing.T) {
	cache := storetest.NewMemoryCache()
	s := serviceWithCache(storetest.NewMemory(), cache)
	c := caller(newCachePlatform().platform())
	if err := cache.Set(ctx, riversideKey, []byte("this is not json"), time.Minute); err != nil {
		t.Fatal(err)
	}

	w, err := s.Worklist(ctx, c, "", false)
	if err != nil || w.Cache.Status != CacheMiss || w.Total != 3 {
		t.Fatalf("%+v %v", w.Cache, err)
	}
	if again, _ := s.Worklist(ctx, c, "", false); again.Cache.Status != CacheHit {
		t.Fatalf("the bad entry was not replaced: %+v", again.Cache)
	}
}

func TestSearchRunsOverTheCachedList(t *testing.T) {
	s := serviceWithCache(storetest.NewMemory(), storetest.NewMemoryCache())
	c := caller(newCachePlatform().platform())
	_, _ = s.Worklist(ctx, c, "", false)

	w, err := s.Worklist(ctx, c, "priya", false)
	if err != nil || w.Cache.Status != CacheHit || ids(w) != "rf-101,rf-102" || w.Total != 3 {
		t.Fatalf("%+v ids %q total %d %v", w.Cache, ids(w), w.Total, err)
	}
}

// Saved reviews are authoritative, so a Postgres outage fails the worklist even when Redis could have answered.
func TestAReviewOutageFailsTheWorklistEvenOnACacheHit(t *testing.T) {
	m := storetest.NewMemory()
	s := serviceWithCache(m, storetest.NewMemoryCache())
	c := caller(newCachePlatform().platform())
	_, _ = s.Worklist(ctx, c, "", false)

	m.SetErr(errors.New("connection refused"))
	if _, err := s.Worklist(ctx, c, "", false); model.Status(err) != 503 {
		t.Fatalf("got %v", err)
	}
}

func TestConcurrentWorklistRequestsShareOneCacheSafely(t *testing.T) {
	cache := storetest.NewMemoryCache()
	m := storetest.NewMemory()
	a, b := serviceWithCache(m, cache), serviceWithCache(m, cache) // two replicas
	cp := newCachePlatform()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Go(func() {
			s := a
			if i%2 == 1 {
				s = b
			}
			if w, err := s.Worklist(ctx, caller(cp.platform()), "", i%7 == 0); err != nil || w.Total != 3 {
				t.Errorf("request %d: total %d %v", i, w.Total, err)
			}
		})
	}
	wg.Wait()
	if !cache.Has(riversideKey) {
		t.Fatal("nothing was cached")
	}
}
