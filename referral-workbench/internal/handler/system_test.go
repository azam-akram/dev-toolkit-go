package handler_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dev-toolkit-go/referral-workbench/internal/config"
	"dev-toolkit-go/referral-workbench/internal/docs"
	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/storetest"
	"dev-toolkit-go/referral-workbench/internal/testenv"
)

func TestHealthzStaysUpWhenThePlatformIsDown(t *testing.T) {
	server := start(t, deadOrigin(), t.TempDir(), nil)
	if status, body := get(t, server.URL+"/healthz"); status != 200 || !strings.Contains(body, "ok") {
		t.Fatalf("healthz = %d %s", status, body)
	}
}

func TestReadyzReflectsPlatformAvailability(t *testing.T) {
	fixture := testenv.Start(t)
	if status, _ := get(t, start(t, fixture.Platform.URL, t.TempDir(), nil).URL+"/readyz"); status != 200 {
		t.Fatalf("readyz with platform up = %d", status)
	}
	status, body := get(t, start(t, deadOrigin(), t.TempDir(), nil).URL+"/readyz")
	if status != 503 || !strings.Contains(body, `"failing":["platform"]`) {
		t.Fatalf("readyz with platform down = %d %s", status, body)
	}
}

func TestStaticServesFilesAndFallsBackToIndex(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"index.html": "<html>shell</html>", "assets/app.js": "console.log(1)"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	server := start(t, testenv.Start(t).Platform.URL, dir, nil)

	for path, want := range map[string]string{
		"/":                  "shell",
		"/assets/app.js":     "console",
		"/some/client/route": "shell", // not a file, so the app shell is served
	} {
		if status, body := get(t, server.URL+path); status != 200 || !strings.Contains(body, want) {
			t.Fatalf("%s = %d %q", path, status, body)
		}
	}
	// A path trying to climb out of the static directory must not read other files.
	if _, body := get(t, server.URL+"/../../etc/passwd"); strings.Contains(body, "root:") {
		t.Fatal("path traversal leaked a file")
	}
}

func post(t *testing.T, url string) (int, string) {
	t.Helper()
	response, err := http.Post(url, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var body strings.Builder
	buf := make([]byte, 512)
	for {
		n, err := response.Body.Read(buf)
		body.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return response.StatusCode, body.String()
}

func TestAdminEndpointsDoNotExistUnlessEnabled(t *testing.T) {
	reviews := storetest.NewMemory()
	server := startWithStore(t, testenv.Start(t).Platform.URL, t.TempDir(), nil, reviews)
	for _, path := range []string{"/admin/seed", "/admin/reset"} {
		if status, _ := post(t, server.URL+path); status < 400 {
			t.Errorf("POST %s answered %d while admin is off", path, status)
		}
	}
	if list, _ := reviews.ListReviews(ctxBackground, "riverside"); len(list) != 0 {
		t.Fatalf("a disabled admin endpoint changed data: %+v", list)
	}
}

func adminServer(t *testing.T, reviews *storetest.Memory) (url string) {
	t.Helper()
	cfg := config.Config{PlatformBaseURL: testenv.Start(t).Platform.URL, StaticDir: t.TempDir(), EnableAdmin: true}
	return startWithConfig(t, cfg, nil, reviews).URL
}

func TestSeedLoadsTheDemoDataAndResetClearsIt(t *testing.T) {
	url := adminServer(t, storetest.NewMemory())
	// These calls carry no credential: the endpoints are for test environments only.
	if status, body := post(t, url+"/admin/seed"); status != 201 || body != "" {
		t.Fatalf("seed: %d %q", status, body)
	}
	if status, _ := post(t, url+"/admin/seed"); status != 201 {
		t.Fatalf("seeding twice: %d", status)
	}

	statuses := func(token string) map[string]string {
		var out struct {
			Items []struct{ ID, ReviewStatus string }
		}
		testenv.Request(t, url, "/api/referrals", token, "", nil, &out)
		m := map[string]string{}
		for _, item := range out.Items {
			m[item.ID] = item.ReviewStatus
		}
		return m
	}
	riverside := statuses(riversideCoordinator)
	if riverside["rf-101"] != "reviewed" || riverside["rf-102"] != "in_progress" || riverside["rf-105"] != "not_started" {
		t.Fatalf("riverside after seed: %v", riverside)
	}
	if hillview := statuses(hillviewCoordinator); hillview["rf-111"] != "reviewed" || hillview["rf-112"] != "not_started" {
		t.Fatalf("hillview after seed: %v", hillview)
	}

	if status, body := post(t, url+"/admin/reset"); status != 204 || body != "" {
		t.Fatalf("reset: %d %q", status, body)
	}
	if status, _ := post(t, url+"/admin/reset"); status != 204 {
		t.Fatalf("resetting twice: %d", status)
	}
	for id, status := range statuses(riversideCoordinator) {
		if status != "not_started" {
			t.Errorf("%s is %q after reset", id, status)
		}
	}
}

func TestOnlyPOSTRunsTheAdminEndpoints(t *testing.T) {
	reviews := storetest.NewMemory()
	url := adminServer(t, reviews)
	for _, path := range []string{"/admin/seed", "/admin/reset"} {
		status, body := get(t, url+path)
		if status != 405 || !strings.Contains(body, "method_not_allowed") {
			t.Errorf("GET %s answered %d %q, want 405 method_not_allowed", path, status, body)
		}
	}
	if list, _ := reviews.ListReviews(ctxBackground, "riverside"); len(list) != 0 {
		t.Fatalf("a GET changed data: %+v", list)
	}
}

func TestAdminEndpointsReportADownDatabase(t *testing.T) {
	reviews := storetest.NewMemory()
	url := adminServer(t, reviews)
	reviews.SetErr(errors.New("connection refused"))
	for _, path := range []string{"/admin/seed", "/admin/reset"} {
		status, body := post(t, url+path)
		var failure model.Error
		_ = json.Unmarshal([]byte(body), &failure)
		if status != 503 || failure.Code != "reviews_unavailable" || strings.Contains(body, "connection refused") {
			t.Errorf("POST %s: %d %s", path, status, body)
		}
	}
}

func TestAMissingFileIs404ButClientRoutesFallBackToTheAppShell(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>shell</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	server := start(t, testenv.Start(t).Platform.URL, dir, nil)

	for _, path := range []string{"/assets/missing.js", "/assets/missing.css", "/favicon.ico", "/robots.txt"} {
		status, _, failure := send(t, server, "GET", path, "", "")
		if status != 404 || failure.Code != "not_found" {
			t.Errorf("%s: %d %q, want a 404 not_found instead of the app shell", path, status, failure.Code)
		}
	}
	for _, path := range []string{"/", "/referrals/rf-101", "/some.dir/route"} {
		if status, body := get(t, server.URL+path); status != 200 || !strings.Contains(body, "shell") {
			t.Errorf("%s: %d %q, want the app shell", path, status, body)
		}
	}
}

// The documentation is open (it holds no data) and describes the routes the server really has.
func TestTheDocumentationIsServedWithoutACredential(t *testing.T) {
	server := start(t, testenv.Start(t).Platform.URL, t.TempDir(), nil)

	for path, want := range map[string]string{"/openapi.yaml": "openapi: 3.0.3", "/docs": "swagger-ui"} {
		status, body := get(t, server.URL+path)
		if status != 200 || !strings.Contains(body, want) {
			t.Errorf("%s = %d, want 200 containing %q", path, status, want)
		}
	}
	if response, err := http.Get(server.URL + "/docs"); err != nil || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/html") {
		t.Errorf("/docs content type: %v", err)
	}
	if status, _, _ := send(t, server, "POST", "/docs", "", ""); status != 405 {
		t.Errorf("POST /docs = %d, want 405", status)
	}
}

// If a route is added or removed without updating openapi.yaml, this fails.
func TestEveryRouteIsDescribedInTheSpec(t *testing.T) {
	spec := string(docs.Spec)
	for path, methods := range map[string][]string{
		"/api/session":               {"get"},
		"/api/referrals":             {"get"},
		"/api/referrals/{id}":        {"get"},
		"/api/referrals/{id}/review": {"put"},
		"/api/referrals/{id}/tasks":  {"get", "post"},
		"/healthz":                   {"get"},
		"/readyz":                    {"get"},
		"/admin/seed":                {"post"},
		"/admin/reset":               {"post"},
	} {
		start := strings.Index(spec, "\n  "+path+":\n")
		if start < 0 {
			t.Errorf("%s is not in openapi.yaml", path)
			continue
		}
		block := spec[start+1:]
		if end := strings.Index(block[1:], "\n  /"); end >= 0 {
			block = block[:end+1]
		} else if end := strings.Index(block, "\ncomponents:"); end >= 0 {
			block = block[:end]
		}
		for _, method := range methods {
			if !strings.Contains(block, "\n    "+method+":\n") {
				t.Errorf("%s %s is not in openapi.yaml", strings.ToUpper(method), path)
			}
		}
	}
}
