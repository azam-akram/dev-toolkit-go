package web_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/web"
)

func TestReadJSON(t *testing.T) {
	cases := map[string]struct {
		body   string
		status int // 0 means accepted
	}{
		"object":   {`{"a":1}`, 0},
		"empty":    {"", http.StatusBadRequest},
		"not json": {"{", http.StatusBadRequest},
		"too big":  {`"` + strings.Repeat("a", 40000) + `"`, http.StatusRequestEntityTooLarge},
	}
	for name, c := range cases {
		request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.body))
		_, err := web.ReadJSON(httptest.NewRecorder(), request)
		if got := model.Status(err); got != c.status {
			t.Errorf("%s: status %d, want %d", name, got, c.status)
		}
	}
}

func TestDecodeStrict(t *testing.T) {
	var out struct {
		Title string `json:"title"`
	}
	if err := web.DecodeStrict([]byte(`{"title":"ok"}`), &out); err != nil || out.Title != "ok" {
		t.Fatalf("valid input: %v %+v", err, out)
	}
	for _, body := range []string{`{"title":"x","extra":1}`, `{"title":"x"} {}`, `{"title":"x"}]`, `[]`} {
		if web.DecodeStrict([]byte(body), &out) == nil {
			t.Errorf("%s was accepted", body)
		}
	}
}

func TestErrorHidesInternalDetails(t *testing.T) {
	recorder := httptest.NewRecorder()
	web.Error(recorder, errors.New("password=hunter2"))
	if recorder.Code != http.StatusInternalServerError || strings.Contains(recorder.Body.String(), "hunter2") {
		t.Fatalf("got %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestBearerToken(t *testing.T) {
	for header, want := range map[string]string{"Bearer abc": "abc", "bearer abc": "", "abc": "", "": ""} {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Header.Set("Authorization", header)
		if got := web.BearerToken(request); got != want {
			t.Errorf("%q: got %q, want %q", header, got, want)
		}
	}
}

func TestListenAddrRejectsABadPort(t *testing.T) {
	t.Setenv("HOST", "")
	t.Setenv("PORT", "70000")
	if _, err := web.ListenAddr(3000); err == nil {
		t.Fatal("port 70000 was accepted")
	}
	t.Setenv("PORT", "")
	if addr, err := web.ListenAddr(3000); err != nil || addr != "127.0.0.1:3000" {
		t.Fatalf("default address: %q %v", addr, err)
	}
}
