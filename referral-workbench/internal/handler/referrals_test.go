package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"dev-toolkit-go/referral-workbench/internal/config"
	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/service"
	"dev-toolkit-go/referral-workbench/internal/storetest"
	"dev-toolkit-go/referral-workbench/internal/testenv"
)

const (
	riversideCoordinator = "dev-riverside-coordinator"
	riversideViewer      = "dev-riverside-viewer"
	hillviewCoordinator  = "dev-hillview-coordinator"
)

func list(t *testing.T, server *httptest.Server, token, query string) (int, service.Worklist) {
	t.Helper()
	var out service.Worklist
	status := testenv.Request(t, server.URL, "/api/referrals"+query, token, "", nil, &out)
	return status, out
}

func detail(t *testing.T, server *httptest.Server, token, id string) (int, service.ReferralDetail) {
	t.Helper()
	var out service.ReferralDetail
	status := testenv.Request(t, server.URL, "/api/referrals/"+id, token, "", nil, &out)
	return status, out
}

func ids(items []service.WorklistItem) []string {
	out := []string{}
	for _, item := range items {
		out = append(out, item.ID)
	}
	return out
}

func equal(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

func TestWorklistLoadsEveryPage(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	status, worklist := list(t, server, riversideCoordinator, "")
	want := []string{"rf-101", "rf-102", "rf-103", "rf-104", "rf-105", "rf-106", "rf-107", "rf-108", "rf-109", "rf-110"}
	if status != 200 || worklist.Total != 10 || !equal(ids(worklist.Items), want) {
		t.Fatalf("status %d total %d ids %v", status, worklist.Total, ids(worklist.Items))
	}
	// The two Priya Nairs are different patients, told apart by date of birth.
	if a, b := worklist.Items[0].Patient, worklist.Items[1].Patient; a == nil || b == nil ||
		a.Name != "Priya Nair" || b.Name != "Priya Nair" || a.DateOfBirth == b.DateOfBirth {
		t.Fatalf("same-name patients: %+v %+v", a, b)
	}
}

func TestWorklistShowsOnlyTheCallersClinic(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)

	_, hillview := list(t, server, hillviewCoordinator, "")
	if hillview.Total != 2 || !equal(ids(hillview.Items), []string{"rf-111", "rf-112"}) {
		t.Fatalf("hillview worklist = %v", ids(hillview.Items))
	}
	if hillview.Items[0].Patient == nil || hillview.Items[0].Patient.DateOfBirth != "1992-03-14" {
		t.Fatalf("rf-111 patient = %+v", hillview.Items[0].Patient)
	}

	_, riverside := list(t, server, riversideCoordinator, "")
	for _, id := range ids(riverside.Items) {
		if id == "rf-111" || id == "rf-112" {
			t.Fatalf("riverside worklist contains hillview referral %s", id)
		}
	}
}

func TestWorklistSearch(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	cases := []struct {
		query string
		want  []string
	}{
		{"", []string{"rf-101", "rf-102", "rf-103", "rf-104", "rf-105", "rf-106", "rf-107", "rf-108", "rf-109", "rf-110"}},
		{"?q=priya", []string{"rf-101", "rf-102"}},
		{"?q=PRIYA", []string{"rf-101", "rf-102"}},
		{"?q=%20%20priya%20%20", []string{"rf-101", "rf-102"}}, // surrounding spaces are ignored
		{"?q=omar%20haddad", []string{"rf-103"}},
		{"?q=rf-107", []string{"rf-107"}},
		{"?q=outpatient", []string{"rf-101", "rf-102", "rf-103", "rf-104", "rf-105", "rf-106", "rf-107", "rf-109", "rf-110"}}, // rf-108 has no reason
		{"?q=zzz", []string{}},
	}
	for _, c := range cases {
		status, worklist := list(t, server, riversideCoordinator, c.query)
		if status != 200 || !equal(ids(worklist.Items), c.want) {
			t.Errorf("%q: status %d, got %v, want %v", c.query, status, ids(worklist.Items), c.want)
		}
		// Total ignores the filter, so "no matches" can be told apart from "no referrals".
		if worklist.Total != 10 {
			t.Errorf("%q: total = %d, want 10", c.query, worklist.Total)
		}
	}
}

func TestWorklistRejectsAnOverlongSearch(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	var failure model.Error
	status := testenv.Request(t, server.URL, "/api/referrals?q="+strings.Repeat("a", 101), riversideCoordinator, "", nil, &failure)
	if status != 400 || failure.Code != "invalid_query" {
		t.Fatalf("got %d %+v", status, failure)
	}
}

// The expected outcome of every Riverside referral. Checks are listed as reason/phone/letter.
func TestReferralDetailReadiness(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	cases := []struct {
		id, status, reason, phone, letter string
	}{
		{"rf-101", service.StatusReady, "ok", "ok", "ok"},
		{"rf-102", service.StatusReady, "ok", "ok", "ok"},
		{"rf-103", service.StatusNeedsInformation, "ok", "ok", "missing"}, // no supporting letter
		{"rf-104", service.StatusNeedsInformation, "ok", "missing", "ok"}, // no contact phone
		{"rf-105", service.StatusReady, "ok", "ok", "ok"},
		{"rf-106", service.StatusReady, "ok", "ok", "ok"},
		{"rf-107", service.StatusUnknown, "ok", "ok", "unknown"}, // documents source down
		{"rf-108", service.StatusNeedsInformation, "missing", "ok", "ok"},
		{"rf-109", service.StatusReady, "ok", "ok", "ok"},
		{"rf-110", service.StatusReady, "ok", "ok", "ok"},
	}
	for _, c := range cases {
		status, d := detail(t, server, riversideCoordinator, c.id)
		if status != 200 {
			t.Fatalf("%s: status %d", c.id, status)
		}
		got := map[string]string{}
		for _, check := range d.Readiness.Checks {
			got[check.Name] = check.Result
		}
		if d.Readiness.Status != c.status || got["reason"] != c.reason || got["phone"] != c.phone || got["letter"] != c.letter {
			t.Errorf("%s: status %q checks %v, want %q %s/%s/%s", c.id, d.Readiness.Status, got, c.status, c.reason, c.phone, c.letter)
		}
	}
}

func TestReferralDetailJoinsTheRightPatientAndLetter(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)

	_, first := detail(t, server, riversideCoordinator, "rf-101")
	if first.Patient == nil || first.Patient.DateOfBirth != "1988-05-21" ||
		len(first.Documents) != 1 || first.Documents[0].ID != "doc-101" {
		t.Fatalf("rf-101: %+v", first)
	}

	// Same name, different person: born 1969, with doc-102 and never doc-101.
	_, second := detail(t, server, riversideCoordinator, "rf-102")
	if second.Patient == nil || second.Patient.DateOfBirth != "1969-11-08" ||
		len(second.Documents) != 1 || second.Documents[0].ID != "doc-102" {
		t.Fatalf("rf-102: %+v", second)
	}
}

func TestUnavailableDocumentsKeepThePatientAndReferralEvidence(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	_, d := detail(t, server, riversideCoordinator, "rf-107")
	if d.Referral.ID != "rf-107" || d.Patient == nil || d.Patient.Name != "Jonas Berg" {
		t.Fatalf("patient or referral evidence was dropped: %+v", d)
	}
	if len(d.Documents) != 0 || d.Readiness.Status != service.StatusUnknown {
		t.Fatalf("documents %v, status %q", d.Documents, d.Readiness.Status)
	}
	for _, check := range d.Readiness.Checks {
		if check.Name == "letter" && !strings.Contains(check.Message, "unavailable") {
			t.Fatalf("letter explanation = %q", check.Message)
		}
	}
}

func TestReferralsFromAnotherClinicAreNotFound(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	for _, c := range []struct{ token, id string }{
		{riversideCoordinator, "rf-111"}, // Hillview referral under a Riverside identity
		{riversideViewer, "rf-112"},
		{hillviewCoordinator, "rf-101"},  // Riverside referral under a Hillview identity
		{riversideCoordinator, "rf-199"}, // does not exist at all
	} {
		var failure model.Error
		status := testenv.Request(t, server.URL, "/api/referrals/"+c.id, c.token, "", nil, &failure)
		if status != 404 {
			t.Errorf("%s reading %s: status %d, want 404", c.token, c.id, status)
		}
		// The body must be the same for "other clinic" and "does not exist", so it reveals nothing.
		if strings.Contains(failure.Message, "hillview") || strings.Contains(failure.Message, "riverside") {
			t.Errorf("error leaks clinic information: %q", failure.Message)
		}
	}

	_, hillview := detail(t, server, hillviewCoordinator, "rf-111")
	if hillview.Patient == nil || hillview.Patient.DateOfBirth != "1992-03-14" || len(hillview.Documents) != 1 || hillview.Documents[0].ID != "doc-111" {
		t.Fatalf("hillview rf-111: %+v", hillview)
	}
}

func TestReadOnlyUsersCanInspectReferrals(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	if status, worklist := list(t, server, riversideViewer, ""); status != 200 || worklist.Total != 10 {
		t.Fatalf("viewer worklist: %d %d", status, worklist.Total)
	}
	if status, d := detail(t, server, riversideViewer, "rf-101"); status != 200 || d.Readiness.Status != service.StatusReady {
		t.Fatalf("viewer detail: %d %q", status, d.Readiness.Status)
	}
}

func TestReadingReferralsNeverCreatesTasks(t *testing.T) {
	fixture := testenv.Start(t)
	server := start(t, fixture.Platform.URL, t.TempDir(), nil)

	list(t, server, riversideCoordinator, "")
	list(t, server, riversideCoordinator, "?q=priya")
	for _, id := range []string{"rf-101", "rf-102", "rf-103", "rf-104", "rf-105", "rf-106", "rf-107", "rf-108", "rf-109", "rf-110"} {
		detail(t, server, riversideCoordinator, id) // rf-110's letter contains instructions to create a task
	}
	tasks, err := fixture.Client(t, riversideCoordinator).Tasks()
	if err != nil || len(tasks) != 0 {
		t.Fatalf("reads created tasks: %v %v", tasks, err)
	}
}

// stub is a platform whose referrals and patients the test controls. Session is always the Riverside coordinator.
func stub(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/session" {
			_ = json.NewEncoder(w).Encode(model.Session{UserID: "coord-riverside", ClinicID: "riverside", ClinicName: "Riverside Clinic", Role: "coordinator"})
			return
		}
		handle(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestWorklistPassesPlatformFailuresThrough(t *testing.T) {
	platform := stub(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "busy", "error": "try later"})
	})
	server := start(t, platform.URL, t.TempDir(), nil)
	if status, _ := list(t, server, riversideCoordinator, ""); status != 503 {
		t.Fatalf("status %d, want 503", status)
	}
}

var ctxBackground = context.Background()

// put sends a PUT with a raw body (the shared test helper only does GET and POST).
func put(t *testing.T, server *httptest.Server, path, token, body string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPut, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, data
}

func saveReview(t *testing.T, server *httptest.Server, token, id, status, note string) (int, service.Review) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"status": status, "note": note})
	code, data := put(t, server, "/api/referrals/"+id+"/review", token, string(body))
	var review service.Review
	_ = json.Unmarshal(data, &review)
	return code, review
}

func reviewOf(t *testing.T, server *httptest.Server, token, id string) *service.Review {
	t.Helper()
	status, d := detail(t, server, token, id)
	if status != 200 {
		t.Fatalf("detail %s: status %d", id, status)
	}
	return d.Review
}

func TestCoordinatorSavesAReviewAndEveryoneCanReadIt(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	if review := reviewOf(t, server, riversideCoordinator, "rf-101"); review != nil {
		t.Fatalf("a review exists before anyone saved one: %+v", review)
	}

	code, saved := saveReview(t, server, riversideCoordinator, "rf-101", "in_progress", "waiting for a letter")
	if code != 200 || saved.Version != 1 || saved.Status != "in_progress" || saved.Note != "waiting for a letter" || saved.UpdatedBy != "coord-riverside" {
		t.Fatalf("save: %d %+v", code, saved)
	}
	// Reading it back, as the coordinator and as a read-only user.
	for _, token := range []string{riversideCoordinator, riversideViewer} {
		got := reviewOf(t, server, token, "rf-101")
		if got == nil || got.Note != "waiting for a letter" || got.UpdatedBy != "coord-riverside" {
			t.Fatalf("%s reads %+v", token, got)
		}
	}

	// Saving again replaces it (last write wins), and the worklist shows the new status.
	if code, again := saveReview(t, server, riversideCoordinator, "rf-101", "reviewed", "letter received"); code != 200 || again.Version != 2 {
		t.Fatalf("second save: %d %+v", code, again)
	}
	_, worklist := list(t, server, riversideViewer, "")
	for _, item := range worklist.Items {
		want := "not_started"
		if item.ID == "rf-101" {
			want = "reviewed"
		}
		if item.ReviewStatus != want {
			t.Errorf("%s review status = %q, want %q", item.ID, item.ReviewStatus, want)
		}
	}
}

func TestReadOnlyUsersCannotSaveReviewsThroughTheAPI(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	code, data := put(t, server, "/api/referrals/rf-101/review", riversideViewer, `{"status":"reviewed","note":"sneaky"}`)
	if code != 403 {
		t.Fatalf("viewer save: %d %s", code, data)
	}
	if review := reviewOf(t, server, riversideCoordinator, "rf-101"); review != nil {
		t.Fatalf("a denied write was stored: %+v", review)
	}
}

func TestReviewsCannotCrossClinics(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)

	// A Riverside identity cannot write a Hillview referral's review...
	if code, _ := saveReview(t, server, riversideCoordinator, "rf-111", "reviewed", "from riverside"); code != 404 {
		t.Fatalf("riverside writing rf-111: %d", code)
	}
	if review := reviewOf(t, server, hillviewCoordinator, "rf-111"); review != nil {
		t.Fatalf("the rejected write reached hillview: %+v", review)
	}

	// ...and Hillview's real review stays invisible to Riverside.
	if code, _ := saveReview(t, server, hillviewCoordinator, "rf-111", "reviewed", "hillview only"); code != 200 {
		t.Fatalf("hillview writing rf-111: %d", code)
	}
	if status, _ := detail(t, server, riversideCoordinator, "rf-111"); status != 404 {
		t.Fatalf("riverside reading rf-111: %d", status)
	}
	_, riversideList := list(t, server, riversideCoordinator, "")
	for _, item := range riversideList.Items {
		if item.ReviewStatus != "not_started" {
			t.Errorf("riverside worklist shows a review for %s", item.ID)
		}
	}
}

func TestAReviewRequestCannotChooseClinicAuthorOrReferral(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	for name, body := range map[string]string{
		"clinic":   `{"status":"reviewed","note":"x","clinicId":"hillview"}`,
		"author":   `{"status":"reviewed","note":"x","updatedBy":"someone-else"}`,
		"referral": `{"status":"reviewed","note":"x","referralId":"rf-102"}`,
		"version":  `{"status":"reviewed","note":"x","version":99}`,
	} {
		if code, _ := put(t, server, "/api/referrals/rf-101/review", riversideCoordinator, body); code != 400 {
			t.Errorf("%s field was accepted: %d", name, code)
		}
	}
	if review := reviewOf(t, server, riversideCoordinator, "rf-101"); review != nil {
		t.Fatalf("a rejected request was stored: %+v", review)
	}
}

func TestInvalidReviewRequestsAreRejected(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	for name, c := range map[string]struct {
		body string
		want int
	}{
		"empty body":       {"", 400},
		"not json":         {"{", 400},
		"a list":           {`[]`, 400},
		"unknown status":   {`{"status":"approved","note":""}`, 400},
		"missing status":   {`{"note":"x"}`, 400},
		"note too long":    {`{"status":"reviewed","note":"` + strings.Repeat("a", 4001) + `"}`, 400},
		"body over 32 KiB": {`{"status":"reviewed","note":"` + strings.Repeat("a", 40000) + `"}`, 413},
	} {
		if code, data := put(t, server, "/api/referrals/rf-101/review", riversideCoordinator, c.body); code != c.want {
			t.Errorf("%s: %d %.80s, want %d", name, code, data, c.want)
		}
	}
	if review := reviewOf(t, server, riversideCoordinator, "rf-101"); review != nil {
		t.Fatalf("an invalid request was stored: %+v", review)
	}
	if code, _ := saveReview(t, server, riversideCoordinator, "rf-199", "reviewed", ""); code != 404 {
		t.Errorf("unknown referral: %d", code)
	}
}

func TestSavingAReviewRequiresACredential(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	body := `{"status":"reviewed","note":""}`
	for _, token := range []string{"", "not-a-real-identity"} {
		if code, _ := put(t, server, "/api/referrals/rf-101/review", token, body); code != 401 {
			t.Errorf("credential %q: %d", token, code)
		}
	}
}

// Two application instances on one database behave as two replicas: what one saves, the other reads.
func TestReviewsAreSharedBetweenInstances(t *testing.T) {
	platform := testenv.Start(t).Platform.URL
	shared := storetest.NewMemory()
	a := startWithStore(t, platform, t.TempDir(), nil, shared)
	b := startWithStore(t, platform, t.TempDir(), nil, shared)

	saveReview(t, a, riversideCoordinator, "rf-101", "in_progress", "saved through A")
	if got := reviewOf(t, b, riversideViewer, "rf-101"); got == nil || got.Note != "saved through A" {
		t.Fatalf("B did not see A's review: %+v", got)
	}
	saveReview(t, b, riversideCoordinator, "rf-101", "reviewed", "saved through B")
	if got := reviewOf(t, a, riversideViewer, "rf-101"); got == nil || got.Note != "saved through B" || got.Version != 2 {
		t.Fatalf("A did not see B's review: %+v", got)
	}

	// Many saves through both at once leave one complete review.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Go(func() {
			server := a
			if i%2 == 1 {
				server = b
			}
			if code, _ := saveReview(t, server, riversideCoordinator, "rf-102", "reviewed", fmt.Sprintf("writer-%d", i)); code != 200 {
				t.Errorf("writer %d: %d", i, code)
			}
		})
	}
	wg.Wait()
	final := reviewOf(t, a, riversideCoordinator, "rf-102")
	if final == nil || final.Version != 20 || !strings.HasPrefix(final.Note, "writer-") {
		t.Fatalf("final review: %+v", final)
	}
}

func TestADownDatabaseFailsTheAPIAndReadinessButNotLiveness(t *testing.T) {
	platform := testenv.Start(t).Platform.URL
	reviews := storetest.NewMemory()
	server := startWithStore(t, platform, t.TempDir(), nil, reviews)
	reviews.SetErr(errors.New("connection refused"))

	if status, _ := detail(t, server, riversideCoordinator, "rf-101"); status != 503 {
		t.Errorf("detail: %d", status)
	}
	if status, _ := list(t, server, riversideCoordinator, ""); status != 503 {
		t.Errorf("worklist: %d", status)
	}
	var failure model.Error
	code, data := put(t, server, "/api/referrals/rf-101/review", riversideCoordinator, `{"status":"reviewed","note":""}`)
	_ = json.Unmarshal(data, &failure)
	if code != 503 || failure.Code != "reviews_unavailable" || strings.Contains(failure.Message, "connection refused") {
		t.Errorf("save: %d %+v", code, failure)
	}

	status, body := get(t, server.URL+"/readyz")
	if status != 503 || !strings.Contains(body, `"failing":["database"]`) {
		t.Errorf("readyz = %d %s", status, body)
	}
	if status, _ := get(t, server.URL+"/healthz"); status != 200 {
		t.Errorf("healthz = %d: a database outage must not restart the Pod", status)
	}

	reviews.SetErr(nil)
	if status, _ := get(t, server.URL+"/readyz"); status != 200 {
		t.Errorf("readyz did not recover: %d", status)
	}
}

func TestReadinessNamesEveryFailingDependency(t *testing.T) {
	reviews := storetest.NewMemory()
	reviews.SetErr(errors.New("down"))
	server := startWithStore(t, deadOrigin(), t.TempDir(), nil, reviews)
	status, body := get(t, server.URL+"/readyz")
	if status != 503 || !strings.Contains(body, `"failing":["platform","database"]`) {
		t.Fatalf("readyz = %d %s", status, body)
	}
}

// startWithConfigAdmin runs the app with the test-only admin endpoints enabled, against a given platform.
func startWithConfigAdmin(t *testing.T, platformOrigin string) *httptest.Server {
	t.Helper()
	cfg := config.Config{PlatformBaseURL: platformOrigin, StaticDir: t.TempDir(), EnableAdmin: true}
	return startWithConfig(t, cfg, nil, storetest.NewMemory())
}

const taskBody = `{"title":"Call the patient","note":"Confirm the appointment date."}`

// postTask sends POST /api/referrals/{id}/tasks with a raw body and an optional Idempotency-Key.
func postTask(t *testing.T, server *httptest.Server, token, referral, key, body string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, server.URL+"/api/referrals/"+referral+"/tasks", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, data
}

func confirm(t *testing.T, server *httptest.Server, token, referral, key, body string) (int, model.TaskResult, model.Error) {
	t.Helper()
	status, data := postTask(t, server, token, referral, key, body)
	var result model.TaskResult
	var failure model.Error
	if status == 200 {
		_ = json.Unmarshal(data, &result)
	} else {
		_ = json.Unmarshal(data, &failure)
	}
	return status, result, failure
}

func operations(t *testing.T, server *httptest.Server, token, referral string) (int, []service.TaskOperation) {
	t.Helper()
	var out struct{ Operations []service.TaskOperation }
	status := testenv.Request(t, server.URL, "/api/referrals/"+referral+"/tasks", token, "", nil, &out)
	return status, out.Operations
}

// platformTasks reads the tasks the platform really holds, which is the ground truth for "one effect".
func platformTasks(t *testing.T, fixture *testenv.Env, token string) []model.Task {
	t.Helper()
	tasks, err := fixture.Client(t, token).Tasks()
	if err != nil {
		t.Fatal(err)
	}
	return tasks
}

func TestCoordinatorConfirmsATaskAndSeesTheDestinationReceipt(t *testing.T) {
	fixture := testenv.Start(t)
	server := start(t, fixture.Platform.URL, t.TempDir(), nil)

	status, result, failure := confirm(t, server, riversideCoordinator, "rf-101", "key-00000001",
		`{"title":"Call the patient (edited)","note":"Confirm the date, then book the visit."}`)
	if status != 200 || !strings.HasPrefix(result.Task.ID, "task-") || result.Replayed || failure.Code != "" {
		t.Fatalf("confirm: %d %+v %+v", status, result, failure)
	}
	if result.Task.ReferralID != "rf-101" || result.Task.Title != "Call the patient (edited)" || result.Task.CreatedBy != "coord-riverside" {
		t.Fatalf("the receipt does not show the edited task: %+v", result.Task)
	}

	// The platform holds exactly that task.
	held := platformTasks(t, fixture, riversideCoordinator)
	if len(held) != 1 || held[0].ID != result.Task.ID || held[0].Title != "Call the patient (edited)" {
		t.Fatalf("platform tasks: %+v", held)
	}

	// The outcome is shown to the coordinator (with their key) and to a read-only user (without it).
	_, mine := operations(t, server, riversideCoordinator, "rf-101")
	_, theirs := operations(t, server, riversideViewer, "rf-101")
	if len(mine) != 1 || mine[0].State != "confirmed" || mine[0].Task == nil || mine[0].Task.ID != result.Task.ID || mine[0].IdempotencyKey != "key-00000001" {
		t.Fatalf("coordinator sees %+v", mine)
	}
	if len(theirs) != 1 || theirs[0].Task == nil || theirs[0].Task.ID != result.Task.ID || theirs[0].IdempotencyKey != "" || theirs[0].Mine {
		t.Fatalf("viewer sees %+v", theirs)
	}
}

// Acceptance: confirm through one replica, replay the same key and content through another.
func TestReplayingThroughAnotherReplicaReturnsTheSameReceiptWithOneEffect(t *testing.T) {
	fixture := testenv.Start(t)
	shared := storetest.NewMemory()
	a := startWithStore(t, fixture.Platform.URL, t.TempDir(), nil, shared)
	b := startWithStore(t, fixture.Platform.URL, t.TempDir(), nil, shared)

	_, first, _ := confirm(t, a, riversideCoordinator, "rf-101", "key-00000001", taskBody)
	status, second, _ := confirm(t, b, riversideCoordinator, "rf-101", "key-00000001", taskBody)
	if status != 200 || second.Task.ID != first.Task.ID || !second.Replayed {
		t.Fatalf("replica B: %d %+v (A returned %+v)", status, second, first)
	}
	if held := platformTasks(t, fixture, riversideCoordinator); len(held) != 1 {
		t.Fatalf("the platform holds %d tasks, want 1", len(held))
	}
}

// Acceptance (rf-106): the platform saves the task but the response is lost.
func TestALostResponseIsRecoveredWithoutADuplicateOrAnInventedSuccess(t *testing.T) {
	fixture := testenv.Start(t)
	shared := storetest.NewMemory()
	a := startWithStore(t, fixture.Platform.URL, t.TempDir(), nil, shared)
	b := startWithStore(t, fixture.Platform.URL, t.TempDir(), nil, shared)

	status, result, failure := confirm(t, a, riversideCoordinator, "rf-106", "key-00000006", taskBody)
	if status != 504 || failure.Code != "outcome_unknown" || result.Task.ID != "" {
		t.Fatalf("the lost response must not look like success: %d %+v %+v", status, result, failure)
	}
	// The task is already saved at the platform, which is exactly why a blind second create would duplicate it.
	if held := platformTasks(t, fixture, riversideCoordinator); len(held) != 1 {
		t.Fatalf("expected the platform to hold the saved task, has %d", len(held))
	}
	// The UI can see an uncertain attempt and the key to retry it with, even after a reload or on another replica.
	_, pending := operations(t, b, riversideCoordinator, "rf-106")
	if len(pending) != 1 || pending[0].State != "uncertain" || pending[0].Task != nil || pending[0].IdempotencyKey != "key-00000006" {
		t.Fatalf("pending: %+v", pending)
	}

	// Retry with the same key and content, through the other replica: the original receipt, no duplicate.
	status, retry, _ := confirm(t, b, riversideCoordinator, "rf-106", "key-00000006", taskBody)
	if status != 200 || !retry.Replayed || !strings.HasPrefix(retry.Task.ID, "task-") {
		t.Fatalf("retry: %d %+v", status, retry)
	}
	held := platformTasks(t, fixture, riversideCoordinator)
	if len(held) != 1 || held[0].ID != retry.Task.ID {
		t.Fatalf("after the retry the platform holds %+v", held)
	}
	_, done := operations(t, a, riversideCoordinator, "rf-106")
	if len(done) != 1 || done[0].State != "confirmed" || done[0].Task == nil || done[0].Task.ID != retry.Task.ID {
		t.Fatalf("after the retry: %+v", done)
	}
}

func TestReadOnlyUsersCannotCreateTasksThroughTheAPI(t *testing.T) {
	fixture := testenv.Start(t)
	server := start(t, fixture.Platform.URL, t.TempDir(), nil)
	status, _, failure := confirm(t, server, riversideViewer, "rf-101", "key-00000001", taskBody)
	if status != 403 || failure.Code != "forbidden" {
		t.Fatalf("viewer: %d %+v", status, failure)
	}
	if held := platformTasks(t, fixture, riversideCoordinator); len(held) != 0 {
		t.Fatalf("a denied request created %+v", held)
	}
	if _, ops := operations(t, server, riversideCoordinator, "rf-101"); len(ops) != 0 {
		t.Fatalf("a denied request was recorded: %+v", ops)
	}
}

func TestTasksCannotBeCreatedForAnotherClinicsReferral(t *testing.T) {
	fixture := testenv.Start(t)
	server := start(t, fixture.Platform.URL, t.TempDir(), nil)
	if status, _, _ := confirm(t, server, riversideCoordinator, "rf-111", "key-00000001", taskBody); status != 404 {
		t.Fatalf("riverside creating for rf-111: %d", status)
	}
	if status, _ := operations(t, server, riversideCoordinator, "rf-111"); status != 404 {
		t.Fatalf("riverside listing rf-111: %d", status)
	}
	for _, token := range []string{riversideCoordinator, hillviewCoordinator} {
		if held := platformTasks(t, fixture, token); len(held) != 0 {
			t.Fatalf("%s: a rejected request created %+v", token, held)
		}
	}
	// Hillview can create its own.
	if status, _, _ := confirm(t, server, hillviewCoordinator, "rf-111", "key-00000001", taskBody); status != 200 {
		t.Fatalf("hillview creating for rf-111: %d", status)
	}
}

func TestTaskRequestsAreValidatedBeforeAnythingIsCreated(t *testing.T) {
	fixture := testenv.Start(t)
	server := start(t, fixture.Platform.URL, t.TempDir(), nil)
	good := "key-00000001"
	for name, c := range map[string]struct{ key, body string }{
		"no key":               {"", taskBody},
		"short key":            {"short", taskBody},
		"key with symbols":     {"key/with!symbols", taskBody},
		"empty body":           {good, ""},
		"not json":             {good, "{"},
		"a list":               {good, "[]"},
		"no title":             {good, `{"title":"","note":"n"}`},
		"no note":              {good, `{"title":"t","note":" "}`},
		"referral in the body": {good, `{"title":"t","note":"n","referralId":"rf-102"}`},
		"clinic in the body":   {good, `{"title":"t","note":"n","clinicId":"hillview"}`},
		"author in the body":   {good, `{"title":"t","note":"n","createdBy":"someone"}`},
		"title too long":       {good, `{"title":"` + strings.Repeat("t", 201) + `","note":"n"}`},
		"body over 32 KiB":     {good, `{"title":"t","note":"` + strings.Repeat("n", 40000) + `"}`},
	} {
		status, _ := postTask(t, server, riversideCoordinator, "rf-101", c.key, c.body)
		want := 400
		if strings.Contains(name, "32 KiB") {
			want = 413
		}
		if status != want {
			t.Errorf("%s: %d, want %d", name, status, want)
		}
	}
	if held := platformTasks(t, fixture, riversideCoordinator); len(held) != 0 {
		t.Fatalf("invalid requests created %+v", held)
	}
}

func TestTheSameKeyWithDifferentContentIsRejected(t *testing.T) {
	fixture := testenv.Start(t)
	server := start(t, fixture.Platform.URL, t.TempDir(), nil)
	if status, _, _ := confirm(t, server, riversideCoordinator, "rf-101", "key-00000001", taskBody); status != 200 {
		t.Fatal(status)
	}
	status, _, failure := confirm(t, server, riversideCoordinator, "rf-101", "key-00000001", `{"title":"Something else","note":"Different."}`)
	if status != 409 || failure.Code != "idempotency_conflict" {
		t.Fatalf("%d %+v", status, failure)
	}
	if held := platformTasks(t, fixture, riversideCoordinator); len(held) != 1 {
		t.Fatalf("the conflicting request changed the platform: %+v", held)
	}
}

func TestTaskEndpointsRequireACredential(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	if status, _ := postTask(t, server, "", "rf-101", "key-00000001", taskBody); status != 401 {
		t.Errorf("POST without a credential: %d", status)
	}
	if status, _ := get(t, server.URL+"/api/referrals/rf-101/tasks"); status != 401 {
		t.Errorf("GET without a credential: %d", status)
	}
}

func TestADownDatabaseStopsTaskCreationBeforeThePlatformIsCalled(t *testing.T) {
	fixture := testenv.Start(t)
	reviews := storetest.NewMemory()
	server := startWithStore(t, fixture.Platform.URL, t.TempDir(), nil, reviews)
	reviews.SetErr(errors.New("connection refused"))

	status, _, failure := confirm(t, server, riversideCoordinator, "rf-101", "key-00000001", taskBody)
	if status != 503 || failure.Code != "tasks_unavailable" || strings.Contains(failure.Message, "connection refused") {
		t.Fatalf("%d %+v", status, failure)
	}
	if status, _ := operations(t, server, riversideCoordinator, "rf-101"); status != 503 {
		t.Errorf("listing: %d", status)
	}
	if held := platformTasks(t, fixture, riversideCoordinator); len(held) != 0 {
		t.Fatalf("a task was created with no record of it: %+v", held)
	}

	reviews.SetErr(nil)
	if status, _, _ := confirm(t, server, riversideCoordinator, "rf-101", "key-00000001", taskBody); status != 200 {
		t.Fatalf("after recovery: %d", status)
	}
}

// Reading records and documents, listing tasks, saving reviews and seeding data are never reasons to create a task.
func TestOnlyAnExplicitConfirmationCreatesATask(t *testing.T) {
	fixture := testenv.Start(t)
	server := startWithConfigAdmin(t, fixture.Platform.URL)

	list(t, server, riversideCoordinator, "")
	for _, id := range []string{"rf-101", "rf-102", "rf-103", "rf-104", "rf-105", "rf-106", "rf-107", "rf-108", "rf-109", "rf-110"} {
		detail(t, server, riversideCoordinator, id) // rf-110's letter contains instructions to create a task
		operations(t, server, riversideCoordinator, id)
	}
	saveReview(t, server, riversideCoordinator, "rf-110", "reviewed", "read the letter")
	post(t, server.URL+"/admin/seed")
	post(t, server.URL+"/admin/reset")

	if held := platformTasks(t, fixture, riversideCoordinator); len(held) != 0 {
		t.Fatalf("something other than a confirmation created %+v", held)
	}
}

func TestAMalformedQueryStringIs400InsteadOfBeingIgnored(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	for _, query := range []string{"?q=%ZZ", "?q=priya;sam", "?q=%"} {
		status, _, failure := send(t, server, "GET", "/api/referrals"+query, riversideCoordinator, "")
		if status != 400 || failure.Code != "invalid_query" {
			t.Errorf("%s: %d %q", query, status, failure.Code)
		}
	}
	if status, _, _ := send(t, server, "GET", "/api/referrals?q=priya&unknown=1", riversideCoordinator, ""); status != 200 {
		t.Errorf("an unknown but well-formed parameter should be ignored: %d", status)
	}
}

// Saving replaces the whole review, so leaving the note out must not quietly erase the saved one.
func TestAReviewRequestMustSendBothFieldsSoANoteIsNeverErasedByOmission(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	if code, _ := saveReview(t, server, riversideCoordinator, "rf-101", "in_progress", "waiting for the letter"); code != 200 {
		t.Fatal(code)
	}

	for name, body := range map[string]string{
		"no note":      `{"status":"reviewed"}`,
		"null note":    `{"status":"reviewed","note":null}`,
		"no status":    `{"note":"x"}`,
		"null status":  `{"status":null,"note":"x"}`,
		"empty object": `{}`,
		"null body":    `null`,
	} {
		if code, _ := put(t, server, "/api/referrals/rf-101/review", riversideCoordinator, body); code != 400 {
			t.Errorf("%s: %d, want 400", name, code)
		}
	}
	kept := reviewOf(t, server, riversideCoordinator, "rf-101")
	if kept == nil || kept.Note != "waiting for the letter" || kept.Version != 1 || kept.Status != "in_progress" {
		t.Fatalf("a rejected request changed the saved review: %+v", kept)
	}

	// Clearing the note is still possible, on purpose.
	if code, cleared := saveReview(t, server, riversideCoordinator, "rf-101", "reviewed", ""); code != 200 || cleared.Note != "" || cleared.Version != 2 {
		t.Fatalf("an explicit empty note: %d %+v", code, cleared)
	}
}

func TestABodyErrorNamesNoMethod(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	for _, c := range []struct{ method, path string }{
		{"PUT", "/api/referrals/rf-101/review"},
		{"POST", "/api/referrals/rf-101/tasks"},
	} {
		for _, body := range []string{"{", "", "not json"} {
			request, _ := http.NewRequest(c.method, server.URL+c.path, strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+riversideCoordinator)
			request.Header.Set("Idempotency-Key", "key-00000001")
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			var failure model.Error
			_ = json.Unmarshal(data, &failure)
			if response.StatusCode != 400 || failure.Code != "invalid_json" || strings.Contains(failure.Message, "POST") || !strings.Contains(failure.Message, "JSON") {
				t.Errorf("%s %q: %d %+v", c.method, body, response.StatusCode, failure)
			}
		}
	}
}

// ---------------------------------------------------------------- the worklist cache

// cacheServer runs one instance on the given database and cache stand-ins. Two instances given the same ones behave
// like two replicas sharing Postgres and Redis.
func cacheServer(t *testing.T, platform string, reviews *storetest.Memory, cache *storetest.MemoryCache) *httptest.Server {
	t.Helper()
	return startWithBackends(t, config.Config{PlatformBaseURL: platform, StaticDir: t.TempDir()}, nil, reviews, cache)
}

// worklist reads the list and returns the X-Cache header with the decoded body.
func worklist(t *testing.T, server *httptest.Server, token, query string) (status int, cacheHeader string, body service.Worklist) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, server.URL+"/api/referrals"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	_ = json.NewDecoder(response.Body).Decode(&body)
	return response.StatusCode, response.Header.Get("X-Cache"), body
}

func TestTheWorklistSaysWhereItsDataCameFrom(t *testing.T) {
	server := cacheServer(t, testenv.Start(t).Platform.URL, storetest.NewMemory(), storetest.NewMemoryCache())

	status, header, body := worklist(t, server, riversideCoordinator, "")
	if status != 200 || header != "miss" || body.Cache.Status != "miss" || body.Total != 10 {
		t.Fatalf("first request: %d X-Cache=%q %+v total %d", status, header, body.Cache, body.Total)
	}
	if body.Cache.TTLSeconds != 60 || body.Cache.FetchedAt.IsZero() {
		t.Fatalf("the body should say how long an entry lives and when the data was fetched: %+v", body.Cache)
	}

	_, header, again := worklist(t, server, riversideCoordinator, "")
	if header != "hit" || again.Cache.Status != "hit" || !again.Cache.FetchedAt.Equal(body.Cache.FetchedAt) || again.Total != 10 {
		t.Fatalf("second request: X-Cache=%q %+v", header, again.Cache)
	}

	if _, header, refreshed := worklist(t, server, riversideCoordinator, "?refresh=true"); header != "refreshed" || refreshed.Cache.Status != "refreshed" {
		t.Fatalf("refresh: X-Cache=%q %+v", header, refreshed.Cache)
	}
	// Searching is done on the stored list, so it is a hit too.
	if _, header, found := worklist(t, server, riversideCoordinator, "?q=priya"); header != "hit" || len(found.Items) != 2 || found.Total != 10 {
		t.Fatalf("search: X-Cache=%q %d items of %d", header, len(found.Items), found.Total)
	}
}

func TestRefreshTakesOnlyABoolean(t *testing.T) {
	server := cacheServer(t, testenv.Start(t).Platform.URL, storetest.NewMemory(), storetest.NewMemoryCache())
	for _, query := range []string{"?refresh=maybe", "?refresh=yes", "?refresh=2"} {
		status, _, failure := send(t, server, "GET", "/api/referrals"+query, riversideCoordinator, "")
		if status != 400 || failure.Code != "invalid_query" {
			t.Errorf("%s: %d %q", query, status, failure.Code)
		}
	}
	for _, query := range []string{"?refresh=1", "?refresh=true", "?refresh=false", "?refresh=0", "?refresh="} {
		if status, _, _ := worklist(t, server, riversideCoordinator, query); status != 200 {
			t.Errorf("%s: %d", query, status)
		}
	}
}

// Acceptance: Redis is actually reused, and across replicas.
func TestTwoReplicasReuseOneRedis(t *testing.T) {
	platform := testenv.Start(t).Platform.URL
	reviews, cache := storetest.NewMemory(), storetest.NewMemoryCache()
	a := cacheServer(t, platform, reviews, cache)
	b := cacheServer(t, platform, reviews, cache)

	_, header, first := worklist(t, a, riversideCoordinator, "")
	if header != "miss" {
		t.Fatalf("replica A: %q", header)
	}
	_, header, second := worklist(t, b, riversideViewer, "")
	if header != "hit" || !second.Cache.FetchedAt.Equal(first.Cache.FetchedAt) || second.Total != 10 {
		t.Fatalf("replica B should reuse what A stored: X-Cache=%q %+v", header, second.Cache)
	}
	// A refresh through one replica is what the other then reads.
	worklist(t, b, riversideCoordinator, "?refresh=1")
	if _, header, _ := worklist(t, a, riversideCoordinator, ""); header != "hit" {
		t.Fatalf("replica A after B's refresh: %q", header)
	}
}

// Redis is a cache, not a dependency: with it down the app serves from the platform and stays ready.
func TestARedisOutageDoesNotAffectReadinessAndTheWorklistStillWorks(t *testing.T) {
	platform := testenv.Start(t).Platform.URL
	cache := storetest.NewMemoryCache()
	server := cacheServer(t, platform, storetest.NewMemory(), cache)
	worklist(t, server, riversideCoordinator, "") // stored
	cache.SetErr(errors.New("connection refused"))

	status, header, body := worklist(t, server, riversideCoordinator, "")
	if status != 200 || header != "unavailable" || body.Total != 10 || len(body.Items) != 10 {
		t.Fatalf("during the outage: %d X-Cache=%q total %d", status, header, body.Total)
	}
	if s, _ := get(t, server.URL+"/readyz"); s != 200 {
		t.Errorf("readyz = %d: a cache outage must not take the instance out of service", s)
	}
	if s, _ := get(t, server.URL+"/healthz"); s != 200 {
		t.Errorf("healthz = %d", s)
	}
	// The rest of the API is untouched.
	if code, _ := saveReview(t, server, riversideCoordinator, "rf-101", "reviewed", "during the outage"); code != 200 {
		t.Errorf("saving a review during a Redis outage: %d", code)
	}

	// Redis comes back with its data, which is still within its TTL, so the stored list is served again at once.
	// (When Redis comes back having lost its data, the first request is a miss that rebuilds it; see the service tests.)
	cache.SetErr(nil)
	if _, header, _ := worklist(t, server, riversideCoordinator, ""); header != "hit" {
		t.Errorf("first request after recovery: %q", header)
	}
}

func TestSavedReviewsAreCurrentEvenWhenTheListComesFromRedis(t *testing.T) {
	server := cacheServer(t, testenv.Start(t).Platform.URL, storetest.NewMemory(), storetest.NewMemoryCache())
	worklist(t, server, riversideCoordinator, "") // stored; no reviews yet

	if code, _ := saveReview(t, server, riversideCoordinator, "rf-101", "reviewed", "done"); code != 200 {
		t.Fatal(code)
	}
	_, header, body := worklist(t, server, riversideViewer, "")
	if header != "hit" {
		t.Fatalf("expected a hit, got %q", header)
	}
	for _, item := range body.Items {
		want := "not_started"
		if item.ID == "rf-101" {
			want = "reviewed"
		}
		if item.ReviewStatus != want {
			t.Errorf("%s review status = %q, want %q", item.ID, item.ReviewStatus, want)
		}
	}
}

func TestClinicsDoNotShareCacheEntriesButRolesInAClinicDo(t *testing.T) {
	server := cacheServer(t, testenv.Start(t).Platform.URL, storetest.NewMemory(), storetest.NewMemoryCache())

	if _, header, _ := worklist(t, server, riversideCoordinator, ""); header != "miss" {
		t.Fatalf("riverside coordinator: %q", header)
	}
	// Hillview must not be served riverside's entry.
	_, header, hillview := worklist(t, server, hillviewCoordinator, "")
	if header != "miss" || hillview.Total != 2 {
		t.Fatalf("hillview: X-Cache=%q total %d", header, hillview.Total)
	}
	for _, item := range hillview.Items {
		if item.ID != "rf-111" && item.ID != "rf-112" {
			t.Errorf("hillview was served %s", item.ID)
		}
	}
	// The viewer is in the same clinic as the coordinator and reads the same stored list.
	if _, header, riverside := worklist(t, server, riversideViewer, ""); header != "hit" || riverside.Total != 10 {
		t.Fatalf("riverside viewer: X-Cache=%q total %d", header, riverside.Total)
	}
	// And the fresh hillview entry is still hillview's.
	if _, header, hillview := worklist(t, server, hillviewCoordinator, ""); header != "hit" || hillview.Total != 2 {
		t.Fatalf("hillview again: X-Cache=%q total %d", header, hillview.Total)
	}
}
