package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dev-toolkit-go/referral-workbench/internal/config"
	"dev-toolkit-go/referral-workbench/internal/handler"
	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/service"
	"dev-toolkit-go/referral-workbench/internal/storetest"
	"dev-toolkit-go/referral-workbench/internal/testenv"
)

// start runs the app against a platform origin on a fresh in-memory store. A nil logger discards logs.
func start(t *testing.T, platformOrigin, staticDir string, log *slog.Logger) *httptest.Server {
	t.Helper()
	return startWithStore(t, platformOrigin, staticDir, log, storetest.NewMemory())
}

// startWithStore runs one application instance on the given store. Two instances on one store behave like
// two replicas sharing a database.
func startWithStore(t *testing.T, platformOrigin, staticDir string, log *slog.Logger, reviews *storetest.Memory) *httptest.Server {
	t.Helper()
	return startWithConfig(t, config.Config{PlatformBaseURL: platformOrigin, StaticDir: staticDir}, log, reviews)
}

// startWithConfig runs one application instance with an exact configuration.
func startWithConfig(t *testing.T, cfg config.Config, log *slog.Logger, reviews *storetest.Memory) *httptest.Server {
	t.Helper()
	return startWithBackends(t, cfg, log, reviews, storetest.NewMemoryCache())
}

// startWithBackends runs one application instance on the given database and cache stand-ins. Two instances given the
// same ones behave like two replicas sharing Postgres and Redis.
func startWithBackends(t *testing.T, cfg config.Config, log *slog.Logger, reviews *storetest.Memory, cache *storetest.MemoryCache) *httptest.Server {
	t.Helper()
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	server := httptest.NewServer(handler.New(cfg, service.New(reviews, cache, time.Minute, log), log).Routes())
	t.Cleanup(server.Close)
	return server
}

// deadOrigin is a platform address that refuses connections.
func deadOrigin() string {
	dead := httptest.NewServer(http.NotFoundHandler())
	origin := dead.URL
	dead.Close()
	return origin
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

func TestSessionComesFromThePlatformForEachCredential(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	for _, c := range []struct{ token, clinic, role string }{
		{"dev-riverside-coordinator", "riverside", "coordinator"},
		{"dev-riverside-viewer", "riverside", "viewer"},
		{"dev-hillview-coordinator", "hillview", "coordinator"},
	} {
		var session model.Session
		if status := testenv.Request(t, server.URL, "/api/session", c.token, "", nil, &session); status != 200 {
			t.Fatalf("%s: status %d", c.token, status)
		}
		if session.ClinicID != c.clinic || session.Role != c.role {
			t.Fatalf("%s: got %+v", c.token, session)
		}
	}
}

func TestAPIRequiresAKnownCredential(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	// No header: every /api/ route, including unknown ones, is 401.
	for _, path := range []string{"/api/session", "/api/referrals", "/api/does-not-exist"} {
		if status, _ := get(t, server.URL+path); status != 401 {
			t.Fatalf("%s without credential = %d", path, status)
		}
	}
	if status := testenv.Request(t, server.URL, "/api/session", "not-a-real-identity", "", nil, nil); status != 401 {
		t.Fatalf("unknown credential = %d", status)
	}
}

func TestUnknownAPIRouteIsJSON404ForAnAuthenticatedCaller(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	var failure model.Error
	if status := testenv.Request(t, server.URL, "/api/does-not-exist", "dev-riverside-coordinator", "", nil, &failure); status != 404 || failure.Code != "not_found" {
		t.Fatalf("got %d %+v", status, failure)
	}
}

func TestAccessLogRecordsRequestsWithoutSecrets(t *testing.T) {
	var logs bytes.Buffer
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), slog.New(slog.NewTextHandler(&logs, nil)))

	req, _ := http.NewRequest("GET", server.URL+"/api/session?q=priya-nair", nil)
	req.Header.Set("Authorization", "Bearer dev-riverside-coordinator")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()

	line := logs.String()
	for _, want := range []string{"method=GET", "path=/api/session", "status=200", "duration_ms="} {
		if !strings.Contains(line, want) {
			t.Errorf("access log missing %q: %s", want, line)
		}
	}
	for _, secret := range []string{"dev-riverside-coordinator", "Bearer", "priya-nair"} {
		if strings.Contains(line, secret) {
			t.Errorf("access log leaks %q: %s", secret, line)
		}
	}
}

func TestSessionTellsTheUIWhetherItMayWrite(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	for token, want := range map[string]bool{riversideCoordinator: true, riversideViewer: false, hillviewCoordinator: true} {
		var session map[string]any
		if status := testenv.Request(t, server.URL, "/api/session", token, "", nil, &session); status != 200 {
			t.Fatalf("%s: status %d", token, status)
		}
		// The flag is always present (false is a value, not an omission), next to the platform's own fields.
		got, present := session["canWrite"].(bool)
		if !present || got != want {
			t.Errorf("%s: canWrite = %v (present %v), want %v", token, session["canWrite"], present, want)
		}
		for _, field := range []string{"userId", "clinicId", "clinicName", "role"} {
			if _, ok := session[field]; !ok {
				t.Errorf("%s: session lacks %q", token, field)
			}
		}
	}
}

// The flag must match what the server really allows: a user told canWrite=true can save a review and create a
// task, and a user told canWrite=false is refused both, with 403.
func TestCanWriteMatchesWhatTheServerEnforces(t *testing.T) {
	fixture := testenv.Start(t)
	server := start(t, fixture.Platform.URL, t.TempDir(), nil)
	for _, c := range []struct{ token, referral, key string }{
		{riversideCoordinator, "rf-101", "key-0000001"},
		{riversideViewer, "rf-101", "key-0000002"},
		{hillviewCoordinator, "rf-111", "key-0000003"},
	} {
		var session struct{ CanWrite bool }
		testenv.Request(t, server.URL, "/api/session", c.token, "", nil, &session)

		reviewCode, _ := saveReview(t, server, c.token, c.referral, "reviewed", "check")
		taskCode, _, _ := confirm(t, server, c.token, c.referral, c.key, taskBody)

		if session.CanWrite {
			if reviewCode != 200 || taskCode != 200 {
				t.Errorf("%s was told canWrite=true but got review %d and task %d", c.token, reviewCode, taskCode)
			}
		} else if reviewCode != 403 || taskCode != 403 {
			t.Errorf("%s was told canWrite=false but got review %d and task %d, want 403 for both", c.token, reviewCode, taskCode)
		}
	}
}

// send makes any request and returns the status, headers and decoded error (if the body is a {code, error}).
func send(t *testing.T, server *httptest.Server, method, path, token, body string) (int, http.Header, model.Error) {
	t.Helper()
	request, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, _ := io.ReadAll(response.Body)
	var failure model.Error
	_ = json.Unmarshal(data, &failure)
	return response.StatusCode, response.Header, failure
}

func TestAKnownRouteWithTheWrongMethodIs405WithAnAllowHeader(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	for _, c := range []struct{ method, path, allow string }{
		{"POST", "/api/session", "GET, HEAD"},
		{"DELETE", "/api/referrals", "GET, HEAD"},
		{"PUT", "/api/referrals/rf-101", "GET, HEAD"},
		{"GET", "/api/referrals/rf-101/review", "PUT"},
		{"DELETE", "/api/referrals/rf-101/review", "PUT"},
		{"PUT", "/api/referrals/rf-101/tasks", "GET, HEAD, POST"},
		{"OPTIONS", "/api/referrals", "GET, HEAD"},
		{"POST", "/healthz", "GET, HEAD"},
		{"DELETE", "/readyz", "GET, HEAD"},
		{"DELETE", "/api/referrals/rf-101/tasks", "GET, HEAD, POST"},
		{"POST", "/", "GET, HEAD"},
		{"PUT", "/referrals/rf-101", "GET, HEAD"},
	} {
		status, header, failure := send(t, server, c.method, c.path, riversideCoordinator, "")
		if status != 405 || failure.Code != "method_not_allowed" || header.Get("Allow") != c.allow {
			t.Errorf("%s %s: %d %q Allow=%q, want 405 Allow=%q", c.method, c.path, status, failure.Code, header.Get("Allow"), c.allow)
		}
	}

	// The right methods still work, an unknown route is still a 404, and nothing is revealed without a credential.
	if status, _, _ := send(t, server, "GET", "/api/session", riversideCoordinator, ""); status != 200 {
		t.Errorf("GET /api/session: %d", status)
	}
	if status, _, failure := send(t, server, "GET", "/api/nope", riversideCoordinator, ""); status != 404 || failure.Code != "not_found" {
		t.Errorf("unknown route: %d %q", status, failure.Code)
	}
	for _, path := range []string{"/api/session", "/api/referrals/rf-101/review", "/api/nope"} {
		if status, _, _ := send(t, server, "DELETE", path, "", ""); status != 401 {
			t.Errorf("DELETE %s without a credential: %d, want 401", path, status)
		}
	}
}

func TestUnauthenticatedErrorsReadCleanlyInRawJSON(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	response, err := http.Get(server.URL + "/api/session")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(response.Body)
	// Go's JSON encoder would show "<" and ">" as < and >, which is hard to read in curl and logs.
	if response.StatusCode != 401 || strings.Contains(string(raw), `\u00`) || !strings.Contains(string(raw), "Authorization") {
		t.Fatalf("%d %s", response.StatusCode, raw)
	}
}

// fakeService stands in for the business layer, so these tests cover only what the handler itself does:
// pass the caller and request values to the service, and turn results and errors into HTTP responses.
type fakeService struct {
	worklist func(caller service.Caller, query string, refresh bool) (service.Worklist, error)
	referral func(caller service.Caller, id string) (service.ReferralDetail, error)
	save     func(caller service.Caller, id string, input service.ReviewInput) (service.Review, error)
	confirm  func(caller service.Caller, id, key string, draft service.TaskDraft) (model.TaskResult, error)
	tasks    func(caller service.Caller, id string) ([]service.TaskOperation, error)
	dbErr    error
	adminErr error
}

func (f fakeService) Worklist(_ context.Context, c service.Caller, q string, refresh bool) (service.Worklist, error) {
	return f.worklist(c, q, refresh)
}

func (f fakeService) Referral(_ context.Context, c service.Caller, id string) (service.ReferralDetail, error) {
	return f.referral(c, id)
}

func (f fakeService) SaveReview(_ context.Context, c service.Caller, id string, in service.ReviewInput) (service.Review, error) {
	return f.save(c, id, in)
}

func (f fakeService) ConfirmTask(_ context.Context, c service.Caller, id, key string, d service.TaskDraft) (model.TaskResult, error) {
	return f.confirm(c, id, key, d)
}

func (f fakeService) TaskOperations(_ context.Context, c service.Caller, id string) ([]service.TaskOperation, error) {
	return f.tasks(c, id)
}

func (f fakeService) Healthcheck(context.Context) error { return f.dbErr }

func (f fakeService) Seed(context.Context) error { return f.adminErr }

func (f fakeService) Reset(context.Context) error { return f.adminErr }

// startWithService runs the handler against a fake service. The platform only answers the session lookup
// that authentication needs.
func startWithService(t *testing.T, svc handler.Service) *httptest.Server {
	t.Helper()
	platform := stub(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("unexpected platform call %s", r.URL.Path) })
	cfg := config.Config{PlatformBaseURL: platform.URL, StaticDir: t.TempDir()}
	server := httptest.NewServer(handler.New(cfg, svc, slog.New(slog.DiscardHandler)).Routes())
	t.Cleanup(server.Close)
	return server
}

func TestWorklistHandlerPassesTheCallerAndSearchTextToTheService(t *testing.T) {
	var gotCaller service.Caller
	var gotQuery string
	server := startWithService(t, fakeService{worklist: func(c service.Caller, q string, _ bool) (service.Worklist, error) {
		gotCaller, gotQuery = c, q
		return service.Worklist{Items: []service.WorklistItem{{ID: "rf-101"}}, Total: 7}, nil
	}})

	var out service.Worklist
	if status := testenv.Request(t, server.URL, "/api/referrals?q=priya", riversideCoordinator, "", nil, &out); status != 200 {
		t.Fatalf("status %d", status)
	}
	if gotQuery != "priya" {
		t.Errorf("service got query %q", gotQuery)
	}
	// The caller's scope comes from the platform session, not from anything in the request.
	if gotCaller.Session.ClinicID != "riverside" || gotCaller.Session.Role != "coordinator" || gotCaller.Platform == nil {
		t.Errorf("service got caller %+v", gotCaller)
	}
	if out.Total != 7 || len(out.Items) != 1 || out.Items[0].ID != "rf-101" {
		t.Errorf("response = %+v", out)
	}
}

func TestReferralHandlerPassesTheIDAndMapsServiceErrors(t *testing.T) {
	var gotID string
	var result error
	server := startWithService(t, fakeService{referral: func(c service.Caller, id string) (service.ReferralDetail, error) {
		gotID = id
		return service.ReferralDetail{}, result
	}})

	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"not found", model.Fail(404, "not_found", "Referral not found in this clinic."), 404, "not_found"},
		{"platform busy", model.Fail(503, "busy", "try later"), 503, "busy"},
		{"unexpected error", errors.New("database password is hunter2"), 500, "internal_error"},
	}
	for _, c := range cases {
		result = c.err
		var failure model.Error
		status := testenv.Request(t, server.URL, "/api/referrals/rf-142", riversideCoordinator, "", nil, &failure)
		if status != c.status || failure.Code != c.code {
			t.Errorf("%s: got %d %+v, want %d %s", c.name, status, failure, c.status, c.code)
		}
		if gotID != "rf-142" {
			t.Errorf("%s: service got id %q", c.name, gotID)
		}
		// An unexpected error must not leak its text to the client.
		if strings.Contains(failure.Message, "hunter2") {
			t.Errorf("%s: internal error text leaked: %q", c.name, failure.Message)
		}
	}
}

func TestHEADIsAnsweredByTheGETHandlerOnlyWhereThereIsOne(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)
	if status, _, _ := send(t, server, "HEAD", "/api/session", riversideCoordinator, ""); status != 200 {
		t.Errorf("HEAD /api/session: %d, want 200", status)
	}
	if status, _, _ := send(t, server, "HEAD", "/healthz", "", ""); status != 200 {
		t.Errorf("HEAD /healthz: %d, want 200", status)
	}
	// The review route only supports PUT, so HEAD must not be offered or answered there.
	status, header, _ := send(t, server, "HEAD", "/api/referrals/rf-101/review", riversideCoordinator, "")
	if status != 405 || header.Get("Allow") != "PUT" {
		t.Errorf("HEAD on a PUT-only route: %d Allow=%q, want 405 Allow=PUT", status, header.Get("Allow"))
	}
}
