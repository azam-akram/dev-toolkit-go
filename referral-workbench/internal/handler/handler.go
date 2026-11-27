// Package handler is the HTTP layer: routes, authentication, JSON and the frontend. It turns requests into
// service calls and results into responses, and holds no business rules.
package handler

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"dev-toolkit-go/referral-workbench/internal/config"
	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/service"
	"dev-toolkit-go/referral-workbench/internal/web"
)

// statusRecorder remembers the response status for the access log.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Service is interface the handlers need from the business layer.
type Service interface {
	Worklist(ctx context.Context, caller service.Caller, query string, refresh bool) (service.Worklist, error)
	Referral(ctx context.Context, caller service.Caller, id string) (service.ReferralDetail, error)
	SaveReview(ctx context.Context, caller service.Caller, referralID string, input service.ReviewInput) (service.Review, error)
	ConfirmTask(ctx context.Context, caller service.Caller, referralID, key string, draft service.TaskDraft) (model.TaskResult, error)
	TaskOperations(ctx context.Context, caller service.Caller, referralID string) ([]service.TaskOperation, error)
	Healthcheck(ctx context.Context) error
	Seed(ctx context.Context) error
	Reset(ctx context.Context) error
}

type Handler struct {
	cfg config.Config
	svc Service
	log *slog.Logger
}

func New(c config.Config, s Service, l *slog.Logger) *Handler {
	return &Handler{
		cfg: c,
		svc: s,
		log: l,
	}
}

func (h *Handler) Routes() http.Handler {
	// One entry per path, listing the methods it supports. Any other method on that path gets 405..
	api := http.NewServeMux()
	api.Handle("/api/session", methods{http.MethodGet: h.listSessions})
	api.Handle("/api/referrals", methods{http.MethodGet: h.listReferrals})
	api.Handle("/api/referrals/{id}", methods{http.MethodGet: h.listReferral})
	api.Handle("/api/referrals/{id}/review", methods{http.MethodPut: h.saveReview})
	api.Handle("/api/referrals/{id}/tasks", methods{http.MethodGet: h.listTasks, http.MethodPost: h.confirmTask})
	api.HandleFunc("/api/", h.rejectRoute)

	root := http.NewServeMux()
	root.Handle("/healthz", methods{http.MethodGet: h.checkLiveness})
	root.Handle("/readyz", methods{http.MethodGet: h.checkReadiness})
	root.Handle("/openapi.yaml", methods{http.MethodGet: h.serveSpec})
	root.Handle("/docs", methods{http.MethodGet: h.serveDocs})

	// Every /api/ route requires a credential: authenticate wraps the whole api mux,
	// so a route added there is protected automatically. Probes and static files stay open because
	// they cannot send one. Bounded caps concurrent API requests and limits each to 10 seconds.
	root.Handle("/api/", web.Limit(h.authenticate(api)))

	if h.cfg.EnableAdmin {
		root.Handle("/admin/seed", methods{http.MethodPost: h.seedData})
		root.Handle("/admin/reset", methods{http.MethodPost: h.resetData})
	}

	root.Handle("/", methods{http.MethodGet: h.serveFrontend})
	return h.logRequests(root)
}

// methods routes one path to a handler per HTTP method. A method that is not listed gets 405 with an Allow header
// built from the methods that are listed, so the header always matches the routes. A HEAD request is answered by the
// GET handler, as net/http does for a "GET" route pattern.
type methods map[string]http.HandlerFunc

func (m methods) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	if handle, ok := m[method]; ok {
		handle(w, r)
		return
	}

	allowed := make([]string, 0, len(m)+1)
	for name := range m {
		allowed = append(allowed, name)
	}
	if _, ok := m[http.MethodGet]; ok {
		allowed = append(allowed, http.MethodHead)
	}
	slices.Sort(allowed)
	allow := strings.Join(allowed, ", ")
	w.Header().Set("Allow", allow)
	web.Error(w, model.Fail(http.StatusMethodNotAllowed, "method_not_allowed", "This route does not support that method. Allowed: "+allow+"."))
}

// logRequests writes one line per request: method, path, status and duration.
func (h *Handler) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{
			ResponseWriter: w,
			status:         http.StatusOK,
		}
		next.ServeHTTP(recorder, r)

		level := slog.LevelInfo
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			level = slog.LevelDebug
		}

		h.log.Log(r.Context(), level, "request",
			"method", r.Method, "path", r.URL.Path, "status", recorder.status,
			"duration_ms", time.Since(started).Milliseconds())
	})
}
