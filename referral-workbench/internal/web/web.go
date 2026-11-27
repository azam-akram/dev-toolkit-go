// Package web holds the HTTP helpers shared by the application and the mock platform.
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"dev-toolkit-go/referral-workbench/internal/model"
)

const (
	maxBodyBytes   = 32 << 10
	maxInFlight    = 100
	requestTimeout = 10 * time.Second
)

// ListenAddr builds a listen address from HOST (default 127.0.0.1) and PORT (default defaultPort).
func ListenAddr(defaultPort int) (string, error) {
	host := os.Getenv("HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	port := defaultPort
	if value := os.Getenv("PORT"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 65535 {
			return "", fmt.Errorf("PORT must be a number between 1 and 65535, got %q", value)
		}
		port = parsed
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// BearerToken returns the credential from "Authorization: Bearer <token>", or "" if there is none.
func BearerToken(r *http.Request) string {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found {
		return ""
	}
	return token
}

// JSON writes value as the response. Responses are never cached, because they depend on who is asking.
func JSON(w http.ResponseWriter, status int, value any) {
	header := w.Header()
	header.Set("Content-Type", "application/json")
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Debug("could not write a response", "error", err)
	}
}

// Error writes err as a JSON error response. Only a *model.Error is shown to the caller; anything else is logged
// and answered with a generic 500, so internal details do not leak.
func Error(w http.ResponseWriter, err error) {
	var failure *model.Error
	if !errors.As(err, &failure) {
		slog.Error("unexpected request failure", "error", err)
		failure = &model.Error{Status: http.StatusInternalServerError, Code: "internal_error", Message: "Something went wrong."}
	}
	JSON(w, failure.Status, failure)
}

// ReadJSON reads a request body of at most 32 KiB that must contain valid JSON.
func ReadJSON(w http.ResponseWriter, r *http.Request) (json.RawMessage, error) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, model.Fail(http.StatusRequestEntityTooLarge, "too_large", "The request body is larger than 32 KiB.")
	case err != nil || !json.Valid(data):
		return nil, model.Fail(http.StatusBadRequest, "invalid_json", "The request body must be one JSON object.")
	}
	return data, nil
}

// DecodeStrict unmarshals exactly one JSON value into out and rejects fields that out does not declare.
func DecodeStrict(data []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

// Limit protects a handler from overload: it answers 503 once too many requests are in flight, and gives every
// request it lets through a deadline.
func Limit(next http.Handler) http.Handler {
	slots := make(chan struct{}, maxInFlight)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slots <- struct{}{}:
		default:
			Error(w, model.Fail(http.StatusServiceUnavailable, "busy", "The server is busy. Try again shortly."))
			return
		}
		defer func() { <-slots }()

		ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
