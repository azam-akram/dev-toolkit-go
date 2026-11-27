package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"dev-toolkit-go/referral-workbench/internal/config"
	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/service"
	"dev-toolkit-go/referral-workbench/internal/storetest"
)

var riverside = model.Session{UserID: "coord-riverside", ClinicID: "riverside", ClinicName: "Riverside Clinic", Role: "coordinator"}

// harness puts the authenticate middleware in front of a recording handler, with a small stub standing in
// for the platform so each test controls exactly what the platform answers.
type harness struct {
	handler http.Handler
	reached int            // times the protected handler ran
	caller  service.Caller // caller the protected handler saw

	mu      sync.Mutex
	headers []string // Authorization header of every request the stub platform received
}

func (h *harness) platformCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.headers...)
}

// newHarness starts a stub platform running `platform` and points the app at it.
func newHarness(t *testing.T, platform http.HandlerFunc) *harness {
	t.Helper()
	h := &harness{}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.headers = append(h.headers, r.Header.Get("Authorization"))
		h.mu.Unlock()
		platform(w, r)
	}))
	t.Cleanup(stub.Close)
	h.useOrigin(stub.URL)
	return h
}

// useOrigin builds the middleware against a platform origin.
func (h *harness) useOrigin(origin string) {
	log := slog.New(slog.DiscardHandler)
	server := New(config.Config{PlatformBaseURL: origin}, service.New(storetest.NewMemory(), storetest.NewMemoryCache(), time.Minute, log), log)
	h.handler = server.authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.reached++
		h.caller, _ = callerFrom(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
}

func (h *harness) do(header string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
	if header != "" {
		request.Header.Set("Authorization", header)
	}
	for _, m := range mutate {
		m(request)
	}
	recorder := httptest.NewRecorder()
	h.handler.ServeHTTP(recorder, request)
	return recorder
}

// returns makes the stub platform answer /v1/session with a fixed session.
func returns(session model.Session) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(session) }
}

// fails makes the stub platform answer with an error in the platform's {code, error} format.
func fails(status int, code string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": "stub failure"})
	}
}

func TestAuthenticateRejectsMissingOrMalformedCredentialsWithoutCallingThePlatform(t *testing.T) {
	cases := map[string]string{
		"no header":        "",
		"wrong scheme":     "Basic dXNlcjpwYXNz",
		"bearer no token":  "Bearer ",
		"lowercase scheme": "bearer dev-riverside-coordinator",
		"token only":       "dev-riverside-coordinator",
	}
	for name, header := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, returns(riverside))
			response := h.do(header)
			if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"code":"unauthenticated"`) {
				t.Fatalf("got %d %s, want a 401 unauthenticated error", response.Code, response.Body.String())
			}
			if h.reached != 0 {
				t.Fatal("protected handler ran without a credential")
			}
			if calls := h.platformCalls(); len(calls) != 0 {
				t.Fatalf("platform was contacted without a credential: %v", calls)
			}
		})
	}
}

func TestAuthenticatePlacesThePlatformSessionInTheContext(t *testing.T) {
	h := newHarness(t, returns(riverside))
	response := h.do("Bearer dev-riverside-coordinator")
	if response.Code != http.StatusNoContent || h.reached != 1 {
		t.Fatalf("status %d, reached %d", response.Code, h.reached)
	}
	if h.caller.Session != riverside {
		t.Fatalf("identity = %+v, want %+v", h.caller.Session, riverside)
	}
	if h.caller.Platform == nil {
		t.Fatal("identity carries no platform client for the caller")
	}
	if calls := h.platformCalls(); len(calls) != 1 || calls[0] != "Bearer dev-riverside-coordinator" {
		t.Fatalf("platform received %v", calls)
	}
}

func TestAuthenticateResolvesTheSessionAgainOnEveryRequest(t *testing.T) {
	hillview := model.Session{UserID: "coord-hillview", ClinicID: "hillview", ClinicName: "Hillview Clinic", Role: "coordinator"}
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer hillview-token" {
			returns(hillview)(w, r)
			return
		}
		returns(riverside)(w, r)
	})
	h.do("Bearer riverside-token")
	if h.caller.Session.ClinicID != "riverside" {
		t.Fatalf("first request clinic = %q", h.caller.Session.ClinicID)
	}
	h.do("Bearer hillview-token")
	if h.caller.Session.ClinicID != "hillview" {
		t.Fatalf("identity change did not take effect: %q", h.caller.Session.ClinicID)
	}
	if calls := h.platformCalls(); len(calls) != 2 {
		t.Fatalf("platform consulted %d times for 2 requests", len(calls))
	}
}

func TestAuthenticateIgnoresCallerSuppliedScope(t *testing.T) {
	h := newHarness(t, returns(riverside))
	h.do("Bearer dev-riverside-coordinator", func(r *http.Request) {
		r.Header.Set("X-Clinic-Id", "hillview")
		r.Header.Set("X-Role", "admin")
		q := r.URL.Query()
		q.Set("clinicId", "hillview")
		q.Set("role", "admin")
		r.URL.RawQuery = q.Encode()
	})
	if h.caller.Session.ClinicID != "riverside" || h.caller.Session.Role != "coordinator" {
		t.Fatalf("request fields changed scope: %+v", h.caller.Session)
	}
}

func TestAuthenticateRejectsIncompleteSessions(t *testing.T) {
	cases := map[string]model.Session{
		"no user":   {ClinicID: "riverside", ClinicName: "Riverside Clinic", Role: "coordinator"},
		"no clinic": {UserID: "coord-riverside", ClinicName: "Riverside Clinic", Role: "coordinator"},
		"no role":   {UserID: "coord-riverside", ClinicID: "riverside", ClinicName: "Riverside Clinic"},
		"empty":     {},
	}
	for name, session := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, returns(session))
			if response := h.do("Bearer dev-riverside-coordinator"); response.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", response.Code)
			}
			if h.reached != 0 {
				t.Fatal("protected handler ran with an incomplete session")
			}
		})
	}
}

func TestAuthenticatePassesPlatformFailuresThrough(t *testing.T) {
	cases := map[string]struct {
		platform http.HandlerFunc
		want     int
	}{
		"unknown identity": {fails(401, "unauthenticated"), 401},
		"platform busy":    {fails(503, "busy"), 503},
		"outcome unknown":  {fails(504, "outcome_unknown"), 504},
		"garbage response": {func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500); _, _ = w.Write([]byte("<html>")) }, 502},
		"invalid JSON":     {func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not json")) }, 502},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, c.platform)
			if response := h.do("Bearer dev-riverside-coordinator"); response.Code != c.want {
				t.Fatalf("status = %d, want %d", response.Code, c.want)
			}
			if h.reached != 0 {
				t.Fatal("protected handler ran after a failed session lookup")
			}
		})
	}
}

func TestAuthenticateReturns504WhenThePlatformIsUnreachable(t *testing.T) {
	h := newHarness(t, returns(riverside))
	dead := httptest.NewServer(http.NotFoundHandler())
	origin := dead.URL
	dead.Close()
	h.useOrigin(origin)
	if response := h.do("Bearer dev-riverside-coordinator"); response.Code != http.StatusGatewayTimeout || h.reached != 0 {
		t.Fatalf("status %d, reached %d", response.Code, h.reached)
	}
}

func TestAuthenticateNeverEchoesTheCredentialInFailures(t *testing.T) {
	const secret = "super-secret-credential"
	h := newHarness(t, fails(401, "unauthenticated"))
	response := h.do("Bearer " + secret)
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("response leaks the credential: %s", response.Body.String())
	}
	for key, values := range response.Header() {
		for _, value := range values {
			if strings.Contains(value, secret) {
				t.Fatalf("header %s leaks the credential", key)
			}
		}
	}
}
