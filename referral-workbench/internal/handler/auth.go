package handler

import (
	"context"
	"net/http"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/platformapi"
	"dev-toolkit-go/referral-workbench/internal/service"
	"dev-toolkit-go/referral-workbench/internal/web"
)

type callerKey struct{}

// callerFrom returns the authenticated caller placed in the context by the authenticate middleware.
func callerFrom(ctx context.Context) (service.Caller, bool) {
	caller, ok := ctx.Value(callerKey{}).(service.Caller)
	return caller, ok
}

// authenticate requires Authorization: Bearer <credential> and resolves clinic, user and role through
// GET /v1/session on every request. No request field can override that scope.
// The credential is never logged.
func (h *Handler) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := web.BearerToken(r)
		if token == "" {
			web.Error(w, model.Fail(http.StatusUnauthorized, "unauthenticated", "Send an Authorization header with a Bearer credential."))
			return
		}

		// The client is immutable and tied to one request and one credential, so build a new one each time.
		platform, err := platformapi.NewClient(r.Context(), h.cfg.PlatformBaseURL, token)
		if err != nil {
			web.Error(w, err)
			return
		}

		session, err := platform.Session()
		if err != nil {
			web.Error(w, err)
			return
		}

		if session.UserID == "" || session.ClinicID == "" || session.Role == "" {
			web.Error(w, model.Fail(http.StatusBadGateway, "invalid_platform_response", "The platform returned an incomplete session."))
			return
		}

		// A standard library function that creates a copy of the parent context with a new key-value pair added to it.
		// Because contexts are immutable, this returns a new context object rather than modifying the old one in place.
		// takes an existing request context, attaches custom data (a service.Caller struct containing session and platform information
		ctx := context.WithValue(r.Context(), callerKey{}, service.Caller{Session: session, Platform: platform})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// sessionResponse is the platform session plus whether this user may change data. The UI uses canWrite to disable
// review and task controls, with an explanation, for read-only users. The server enforces the same rule on every
// write, so the flag is a convenience and never the only protection.
type sessionResponse struct {
	model.Session
	CanWrite bool `json:"canWrite"`
}

// listSessions returns the caller's user, clinic, role and whether they may write.
func (h *Handler) listSessions(w http.ResponseWriter, r *http.Request) {
	caller, _ := callerFrom(r.Context())
	web.JSON(w, http.StatusOK, sessionResponse{Session: caller.Session, CanWrite: caller.CanWrite()})
}
