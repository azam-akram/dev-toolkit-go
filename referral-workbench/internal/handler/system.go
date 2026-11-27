package handler

import (
	"context"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"time"

	"dev-toolkit-go/referral-workbench/internal/docs"
	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/platformapi"
	"dev-toolkit-go/referral-workbench/internal/web"
)

// checkLiveness answers the liveness probe: the process answers. It checks nothing external, so a failing dependency never
// makes Kubernetes restart the Pod.
func (h *Handler) checkLiveness(w http.ResponseWriter, r *http.Request) {
	web.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// checkReadiness answers the readiness probe: the dependencies this service cannot work without must be reachable.
// A failure returns 503 naming only the dependency, never its error. Redis is deliberately not checked.
func (h *Handler) checkReadiness(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	var failing []string
	if client, err := platformapi.NewClient(ctx, h.cfg.PlatformBaseURL, ""); err != nil || client.Ready() != nil {
		failing = append(failing, "platform")
	}
	if h.svc.Healthcheck(ctx) != nil {
		failing = append(failing, "database")
	}
	if len(failing) > 0 {
		web.JSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unavailable", "failing": failing})
		return
	}
	web.JSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// serveSpec serves the OpenAPI contract. serveDocs serves the Swagger UI page that renders it, where a tester can
// sign in with Authorize and try each call. Both are open, like the probes: they describe the API and hold no data.
func (h *Handler) serveSpec(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	_, _ = w.Write(docs.Spec)
}

func (h *Handler) serveDocs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(docs.UIPage)
}

// rejectRoute answers any /api/ route that has no handler: 404.
func (h *Handler) rejectRoute(w http.ResponseWriter, r *http.Request) {
	web.Error(w, model.Fail(http.StatusNotFound, "not_found", "No such API route."))
}

// serveFrontend serves the built frontend. Any path that is not a file gets index.html, so client routes work.
func (h *Handler) serveFrontend(w http.ResponseWriter, r *http.Request) {
	file := filepath.Join(h.cfg.StaticDir, filepath.Clean("/"+r.URL.Path))
	if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() {
		http.ServeFile(w, r, file)
		return
	}
	// A path that names a file (it has an extension) but does not exist is a missing file, not a client route.
	// Serving the HTML shell for it would hide a bad deploy and hand HTML to a <script> or <link> tag.
	if path.Ext(r.URL.Path) != "" {
		web.Error(w, model.Fail(http.StatusNotFound, "not_found", "No such file."))
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, filepath.Join(h.cfg.StaticDir, "index.html"))
}

// seedData handles POST /admin/seed: it loads the demo and test data.
func (h *Handler) seedData(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Seed(r.Context()); err != nil {
		web.Error(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// resetData handles POST /admin/reset: it removes all application data.
func (h *Handler) resetData(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Reset(r.Context()); err != nil {
		web.Error(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
