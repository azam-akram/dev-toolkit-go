// Package testenv gives tests a running mock platform and a small helper for JSON requests.
package testenv

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"dev-toolkit-go/referral-workbench/internal/mockplatform"
	"dev-toolkit-go/referral-workbench/internal/platformapi"
)

// Env is a mock platform that lasts for one test.
type Env struct {
	Platform *httptest.Server
}

// Start runs a fresh mock platform and stops it when the test ends.
func Start(t *testing.T) *Env {
	t.Helper()
	platform := httptest.NewServer(mockplatform.NewHandler())
	t.Cleanup(platform.Close)
	return &Env{Platform: platform}
}

// Client returns a platform client signed in with token.
func (e *Env) Client(t *testing.T, token string) *platformapi.Client {
	t.Helper()
	client, err := platformapi.NewClient(context.Background(), e.Platform.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// Request sends a GET, or a POST when body is not nil, and returns the status. The response is decoded into out
// unless out is nil. An empty key sends no Idempotency-Key.
func Request(t *testing.T, origin, path, token, key string, body, out any) int {
	t.Helper()
	method, payload := http.MethodGet, io.Reader(nil)
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		method, payload = http.MethodPost, bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, origin+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if out != nil {
		if err := json.NewDecoder(response.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	return response.StatusCode
}
