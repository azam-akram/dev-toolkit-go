// Package mockplatform is a stand-in for the platform, for local development and tests. It serves made-up
// records, scopes them by clinic, and simulates the failures the workbench has to cope with. Tasks are held in
// memory, so they are lost when it restarts.
package mockplatform

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/web"
)

// pageSize is deliberately small so that clients have to follow the cursor.
const pageSize = 4

var idempotencyKey = regexp.MustCompile(`^[A-Za-z0-9_-]{8,100}$`)

type server struct {
	clinics map[string]clinic
	tasks   taskLog
}

type sessionKey struct{}

// NewHandler returns the mock platform's HTTP API.
func NewHandler() http.Handler {
	s := &server{clinics: loadClinics()}

	api := http.NewServeMux()
	api.HandleFunc("GET /v1/session", s.session)
	api.HandleFunc("GET /v1/referrals", s.listReferrals)
	api.HandleFunc("GET /v1/referrals/{id}", s.getReferral)
	api.HandleFunc("GET /v1/referrals/{id}/documents", s.listDocuments)
	api.HandleFunc("GET /v1/patients/{id}", s.getPatient)
	api.HandleFunc("GET /v1/tasks", s.listTasks)
	api.HandleFunc("POST /v1/tasks", s.createTask)
	api.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		web.Error(w, notFound("No such route."))
	})

	root := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) {
		web.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
	root.HandleFunc("GET /healthz", ok)
	root.HandleFunc("GET /readyz", ok)
	root.Handle("/v1/", authenticate(api))
	return root
}

func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, known := sessions[web.BearerToken(r)]
		if !known {
			web.Error(w, model.Fail(http.StatusUnauthorized, "unauthenticated", "Unknown credential."))
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, session)))
	})
}

func sessionOf(r *http.Request) model.Session {
	session, _ := r.Context().Value(sessionKey{}).(model.Session)
	return session
}

func notFound(message string) error {
	return model.Fail(http.StatusNotFound, "not_found", message)
}

// referral finds a referral in the caller's own clinic.
func (s *server) referral(r *http.Request, id string) (model.Referral, error) {
	referrals := s.clinics[sessionOf(r).ClinicID].referrals
	i := slices.IndexFunc(referrals, func(referral model.Referral) bool { return referral.ID == id })
	if i < 0 {
		return model.Referral{}, notFound("Referral not found.")
	}
	return referrals[i], nil
}

func (s *server) session(w http.ResponseWriter, r *http.Request) {
	web.JSON(w, http.StatusOK, sessionOf(r))
}

func (s *server) listReferrals(w http.ResponseWriter, r *http.Request) {
	referrals := s.clinics[sessionOf(r).ClinicID].referrals
	start := 0
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 || n > len(referrals) {
			web.Error(w, model.Fail(http.StatusBadRequest, "invalid_cursor", "Invalid cursor."))
			return
		}
		start = n
	}
	end := min(start+pageSize, len(referrals))
	page := model.ReferralPage{Items: referrals[start:end]}
	if end < len(referrals) {
		next := strconv.Itoa(end)
		page.NextCursor = &next
	}
	web.JSON(w, http.StatusOK, page)
}

func (s *server) getReferral(w http.ResponseWriter, r *http.Request) {
	referral, err := s.referral(r, r.PathValue("id"))
	if err != nil {
		web.Error(w, err)
		return
	}
	web.JSON(w, http.StatusOK, referral)
}

func (s *server) listDocuments(w http.ResponseWriter, r *http.Request) {
	referral, err := s.referral(r, r.PathValue("id"))
	if err != nil {
		web.Error(w, err)
		return
	}
	c := s.clinics[sessionOf(r).ClinicID]
	if c.faults[referral.ID].documentsDown {
		web.Error(w, model.Fail(http.StatusServiceUnavailable, "documents_unavailable", "Documents are temporarily unavailable."))
		return
	}
	web.JSON(w, http.StatusOK, c.documents[referral.ID])
}

func (s *server) getPatient(w http.ResponseWriter, r *http.Request) {
	patient, found := s.clinics[sessionOf(r).ClinicID].patients[r.PathValue("id")]
	if !found {
		web.Error(w, notFound("Patient not found."))
		return
	}
	web.JSON(w, http.StatusOK, patient)
}

func (s *server) listTasks(w http.ResponseWriter, r *http.Request) {
	web.JSON(w, http.StatusOK, s.tasks.list(sessionOf(r).ClinicID))
}

func (s *server) createTask(w http.ResponseWriter, r *http.Request) {
	session := sessionOf(r)
	if session.Role != "coordinator" {
		web.Error(w, model.Fail(http.StatusForbidden, "forbidden", "This identity cannot create tasks."))
		return
	}
	input, err := readTask(w, r)
	if err != nil {
		web.Error(w, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		web.Error(w, model.Fail(http.StatusBadRequest, "invalid_task", "Send an Idempotency-Key of 8 to 100 letters, digits, hyphens or underscores."))
		return
	}
	referral, err := s.referral(r, input.ReferralID)
	if err != nil {
		web.Error(w, err)
		return
	}
	result, err := s.tasks.create(session, key, input)
	if err != nil {
		web.Error(w, err)
		return
	}
	// The task is already stored: only the answer is "lost". A retry with the same key returns the receipt.
	if s.clinics[session.ClinicID].faults[referral.ID].loseResponse && !result.Replayed {
		web.Error(w, model.Fail(http.StatusGatewayTimeout, "outcome_unknown", "The response was lost."))
		return
	}
	web.JSON(w, http.StatusOK, result)
}

func readTask(w http.ResponseWriter, r *http.Request) (model.TaskInput, error) {
	var input model.TaskInput
	body, err := web.ReadJSON(w, r)
	if err != nil {
		return input, err
	}
	invalid := model.Fail(http.StatusBadRequest, "invalid_task", "A task needs a referral, a title (up to 200 characters) and a note (up to 2000).")
	if web.DecodeStrict(body, &input) != nil {
		return input, invalid
	}
	input.Title, input.Note = strings.TrimSpace(input.Title), strings.TrimSpace(input.Note)
	within := func(value string, limit int) bool { return value != "" && utf8.RuneCountInString(value) <= limit }
	if !within(input.ReferralID, 80) || !within(input.Title, 200) || !within(input.Note, 2000) {
		return input, invalid
	}
	return input, nil
}
