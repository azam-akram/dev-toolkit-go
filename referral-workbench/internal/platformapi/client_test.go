package platformapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"dev-toolkit-go/referral-workbench/internal/model"
	"dev-toolkit-go/referral-workbench/internal/platformapi"
)

func client(t *testing.T, handler http.HandlerFunc) *platformapi.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c, err := platformapi.NewClient(context.Background(), server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewClientAcceptsOnlyAPlainOrigin(t *testing.T) {
	for _, origin := range []string{"", "platform:4000", "ftp://platform", "http://user:pw@platform", "http://platform/v1", "http://platform?x=1"} {
		if _, err := platformapi.NewClient(context.Background(), origin, ""); err == nil {
			t.Errorf("%q was accepted", origin)
		}
	}
	if _, err := platformapi.NewClient(context.Background(), "https://platform:4000/", ""); err != nil {
		t.Errorf("a plain origin was rejected: %v", err)
	}
}

func TestPlatformErrorsKeepTheirStatusAndCode(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"operation_conflict","error":"used"}`))
	})
	_, err := c.Session()
	failure, ok := err.(*model.Error)
	if !ok || failure.Status != http.StatusConflict || failure.Code != "operation_conflict" {
		t.Fatalf("got %#v", err)
	}
}

func TestUnreadableAnswersAreReportedAsInvalid(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		c := client(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("<html>"))
		})
		if _, err := c.Session(); model.Status(err) != http.StatusBadGateway {
			t.Errorf("upstream %d: %v", status, err)
		}
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var forwarded atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { forwarded.Add(1) }))
	t.Cleanup(other.Close)
	c := client(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) })
	if _, err := c.Session(); err == nil || forwarded.Load() != 0 {
		t.Fatalf("err %v, forwarded %d", err, forwarded.Load())
	}
}

func TestAnUnreachablePlatformIsAGatewayTimeout(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	c, err := platformapi.NewClient(context.Background(), server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Ready(); model.Status(err) != http.StatusGatewayTimeout {
		t.Fatalf("got %v", err)
	}
}
