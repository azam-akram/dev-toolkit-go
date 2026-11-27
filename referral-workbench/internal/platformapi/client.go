// Package platformapi is the HTTP client for the platform: the system that owns identities, patient records,
// supporting letters and follow-up tasks.
package platformapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"dev-toolkit-go/referral-workbench/internal/model"
)

const (
	callTimeout      = 1500 * time.Millisecond
	maxResponseBytes = 4 << 20
)

// Redirects are not followed: a redirect could send the user's credential to another host.
var httpClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Client calls the platform on behalf of one credential, for the lifetime of one context.
type Client struct {
	ctx    context.Context
	origin *url.URL
	token  string
}

// NewClient checks that origin is a plain HTTP(S) origin (no credentials, path, query or fragment) and returns a
// client for it. Cancelling ctx cancels every call the client makes.
func NewClient(ctx context.Context, origin, token string) (*Client, error) {
	parsed, err := url.Parse(origin)
	valid := err == nil &&
		(parsed.Scheme == "http" || parsed.Scheme == "https") &&
		parsed.Host != "" && parsed.User == nil &&
		(parsed.Path == "" || parsed.Path == "/") &&
		parsed.RawQuery == "" && parsed.Fragment == ""
	if !valid {
		return nil, model.Fail(http.StatusInternalServerError, "invalid_platform_origin",
			"PLATFORM_BASE_URL must be an http or https origin, without credentials, path or query.")
	}
	parsed.Path = ""
	return &Client{ctx: ctx, origin: parsed, token: token}, nil
}

// Ready reports whether the platform says it can serve requests.
func (c *Client) Ready() error {
	var ignored json.RawMessage
	return c.get("/readyz", &ignored)
}

// Session returns who the client's credential belongs to.
func (c *Client) Session() (session model.Session, err error) {
	err = c.get("/v1/session", &session)
	return session, err
}

// Referrals returns one page of the clinic's referrals. A nil cursor asks for the first page.
func (c *Client) Referrals(cursor *string) (page model.ReferralPage, err error) {
	path := "/v1/referrals"
	if cursor != nil {
		path += "?" + url.Values{"cursor": {*cursor}}.Encode()
	}
	err = c.get(path, &page)
	return page, err
}

// Referral returns one referral.
func (c *Client) Referral(id string) (referral model.Referral, err error) {
	err = c.get("/v1/referrals/"+url.PathEscape(id), &referral)
	return referral, err
}

// Patient returns one patient.
func (c *Client) Patient(id string) (patient model.Patient, err error) {
	err = c.get("/v1/patients/"+url.PathEscape(id), &patient)
	return patient, err
}

// Documents returns the supporting letters of a referral.
func (c *Client) Documents(referralID string) (documents []model.Document, err error) {
	err = c.get("/v1/referrals/"+url.PathEscape(referralID)+"/documents", &documents)
	return documents, err
}

// Tasks returns the clinic's follow-up tasks.
func (c *Client) Tasks() (tasks []model.Task, err error) {
	err = c.get("/v1/tasks", &tasks)
	return tasks, err
}

// CreateTask creates a follow-up task. Repeating a call with the same key and content returns the first receipt.
func (c *Client) CreateTask(idempotencyKey string, input model.TaskInput) (result model.TaskResult, err error) {
	body, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	header := http.Header{"Idempotency-Key": {idempotencyKey}, "Content-Type": {"application/json"}}
	err = c.do(http.MethodPost, "/v1/tasks", header, bytes.NewReader(body), &result)
	return result, err
}

func (c *Client) get(path string, out any) error {
	return c.do(http.MethodGet, path, http.Header{}, nil, out)
}

// do sends one request and decodes the answer into out. Every failure is returned as a *model.Error: the
// platform's own error when it sent one, otherwise one describing what went wrong on the way.
func (c *Client) do(method, path string, header http.Header, body io.Reader, out any) error {
	ctx, cancel := context.WithTimeout(c.ctx, callTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, method, c.origin.String()+path, body)
	if err != nil {
		return err
	}
	header.Set("Authorization", "Bearer "+c.token)
	request.Header = header

	response, err := httpClient.Do(request)
	if err != nil {
		return model.Fail(http.StatusGatewayTimeout, "platform_unavailable", "The platform could not be reached.")
	}
	defer func() { _ = response.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return invalidResponse("The platform's answer could not be read or was too large.")
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		var failure model.Error
		if json.Unmarshal(data, &failure) != nil || failure.Code == "" {
			return invalidResponse("The platform answered with an unrecognised error.")
		}
		failure.Status = response.StatusCode
		return &failure
	}
	if err := json.Unmarshal(data, out); err != nil {
		return invalidResponse("The platform's answer was not valid JSON.")
	}
	return nil
}

func invalidResponse(message string) error {
	return model.Fail(http.StatusBadGateway, "invalid_platform_response", message)
}
