package handler

import (
	"net/http"
	"net/url"
	"strconv"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/service"
	"dev-toolkit-go/referral-workbench/internal/web"
)

// listReferrals returns the worklist, optionally filtered by ?q=. The referral data may come from the Redis cache, at
// most one TTL old (60s);
// ?refresh=true skips the cache and replaces its entry. The X-Cache header and the "cache" field
// say which it was: hit, miss, refreshed, or unavailable (Redis failed and the platform was used instead).
func (h *Handler) listReferrals(w http.ResponseWriter, r *http.Request) {
	caller, _ := callerFrom(r.Context())
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		web.Error(w, model.Fail(http.StatusBadRequest, "invalid_query", "The query string is not valid."))
		return
	}

	refresh := false
	if value := query.Get("refresh"); value != "" {
		if refresh, err = strconv.ParseBool(value); err != nil {
			web.Error(w, model.Fail(http.StatusBadRequest, "invalid_query", "refresh must be true or false."))
			return
		}
	}

	worklist, err := h.svc.Worklist(r.Context(), caller, query.Get("q"), refresh)
	if err != nil {
		web.Error(w, err)
		return
	}

	w.Header().Set("X-Cache", worklist.Cache.Status)
	web.JSON(w, http.StatusOK, worklist)
}

// listReferral returns one referral with its patient, letters and readiness.
func (h *Handler) listReferral(w http.ResponseWriter, r *http.Request) {
	caller, _ := callerFrom(r.Context())
	detail, err := h.svc.Referral(r.Context(), caller, r.PathValue("id"))
	if err != nil {
		web.Error(w, err)
		return
	}
	web.JSON(w, http.StatusOK, detail)
}

// saveReview saves the caller's review of a referral. The body holds only status and note; any other field,
// such as a clinic, is rejected, so a request can never choose whose data it writes.
func (h *Handler) saveReview(w http.ResponseWriter, r *http.Request) {
	caller, _ := callerFrom(r.Context())
	body, err := web.ReadJSON(w, r)
	if err != nil {
		web.Error(w, err)
		return
	}
	// Saving replaces the whole review, so both fields must be present. A request that leaves out the note
	// must not silently erase the one that is saved; an empty note has to be sent on purpose.
	var fields struct {
		Status *string `json:"status"`
		Note   *string `json:"note"`
	}
	if err := web.DecodeStrict(body, &fields); err != nil || fields.Status == nil || fields.Note == nil {
		web.Error(w, model.Fail(http.StatusBadRequest, "invalid_review", "Send a status and a note (the note may be empty), and nothing else."))
		return
	}
	input := service.ReviewInput{Status: *fields.Status, Note: *fields.Note}
	review, err := h.svc.SaveReview(r.Context(), caller, r.PathValue("id"), input)
	if err != nil {
		web.Error(w, err)
		return
	}
	web.JSON(w, http.StatusOK, review)
}

// confirmTask handles POST /api/referrals/{id}/tasks. It runs only when a coordinator explicitly confirms an
// edited draft, and it needs an Idempotency-Key header. The body holds only a title and a note: the referral
// comes from the URL and the clinic and user from the platform session.
//
//	200  {task, replayed}      the platform returned a receipt (replayed is true when this key was used before)
//	504  outcome_unknown       the platform did not say; retry with the same key and the same content
//	409  idempotency_conflict  the key was already used with different content
func (h *Handler) confirmTask(w http.ResponseWriter, r *http.Request) {
	caller, _ := callerFrom(r.Context())
	body, err := web.ReadJSON(w, r)
	if err != nil {
		web.Error(w, err)
		return
	}
	var draft service.TaskDraft
	if err := web.DecodeStrict(body, &draft); err != nil {
		web.Error(w, model.Fail(http.StatusBadRequest, "invalid_task", "Send only a title and a note."))
		return
	}
	result, err := h.svc.ConfirmTask(r.Context(), caller, r.PathValue("id"), r.Header.Get("Idempotency-Key"), draft)
	if err != nil {
		web.Error(w, err)
		return
	}
	web.JSON(w, http.StatusOK, result)
}

// listTasks handles GET /api/referrals/{id}/tasks: the task attempts for a referral, so the UI can show
// confirmed tasks and offer a retry for an uncertain one.
func (h *Handler) listTasks(w http.ResponseWriter, r *http.Request) {
	caller, _ := callerFrom(r.Context())
	operations, err := h.svc.TaskOperations(r.Context(), caller, r.PathValue("id"))
	if err != nil {
		web.Error(w, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"operations": operations})
}
