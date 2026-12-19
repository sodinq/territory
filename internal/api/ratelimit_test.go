package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func testServerWith(t *testing.T, mutate func(*Options)) (*Server, *resource.Client) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	opts := Options{Addr: "127.0.0.1:0", Resources: resources, Insecure: true}
	if mutate != nil {
		mutate(&opts)
	}
	server, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(server.Audit().Close)
	return server, resources
}

func TestRateLimitPerIdentityAndMetric(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	server, _ := testServerWith(t, func(opts *Options) {
		opts.RateLimit = &RateLimit{RequestsPerSecond: 1, Burst: 1}
		opts.Now = func() time.Time { return now }
	})
	handler := server.Handler()

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, certRequest(http.MethodGet, "/healthz", nil, "alice"))
	if rec.Code != http.StatusOK {
		t.Fatalf("first request = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, certRequest(http.MethodGet, "/healthz", nil, "alice"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request = %d, want 429: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Errorf("429 lacks Retry-After")
	}
	var status struct {
		Reason string `json:"reason"`
		Code   int    `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil || status.Reason != reasonTooManyRequests || status.Code != http.StatusTooManyRequests {
		t.Errorf("429 body = %s", rec.Body.String())
	}
	bob := httptest.NewRecorder()
	handler.ServeHTTP(bob, certRequest(http.MethodGet, "/healthz", nil, "bob"))
	if bob.Code != http.StatusOK {
		t.Fatalf("bob request = %d, want its own bucket", bob.Code)
	}
	now = now.Add(time.Second)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, certRequest(http.MethodGet, "/healthz", nil, "alice"))
	if rec.Code != http.StatusOK {
		t.Fatalf("alice after refill = %d", rec.Code)
	}
	metrics := do(t, handler, http.MethodGet, "/metrics", nil)
	if !strings.Contains(metrics.Body.String(), `territory_apiserver_rate_limited_total{endpoint="api"} 1`) {
		t.Errorf("rate-limit metric missing:\n%s", metrics.Body.String())
	}
}

func TestJoinHasSeparateRateLimitBucket(t *testing.T) {
	server, _ := testServerWith(t, func(opts *Options) {
		opts.RateLimit = &RateLimit{
			RequestsPerSecond:     100,
			Burst:                 100,
			JoinRequestsPerSecond: 1,
			JoinBurst:             1,
		}
	})
	handler := server.Handler()
	join := []byte(`{"token":"missing","nodeName":"node-01"}`)
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, certRequest(http.MethodPost, "/bootstrap/join", join, ""))
	if first.Code == http.StatusTooManyRequests {
		t.Fatalf("first join was rate limited")
	}
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, certRequest(http.MethodPost, "/bootstrap/join", join, ""))
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second join = %d, want 429: %s", second.Code, second.Body.String())
	}
	if second.Header().Get("Retry-After") == "" {
		t.Errorf("join 429 lacks Retry-After")
	}
	apiRec := httptest.NewRecorder()
	handler.ServeHTTP(apiRec, certRequest(http.MethodGet, "/healthz", nil, "alice"))
	if apiRec.Code != http.StatusOK {
		t.Fatalf("API bucket was affected by join bucket: %d", apiRec.Code)
	}
	metrics := do(t, handler, http.MethodGet, "/metrics", nil)
	if !strings.Contains(metrics.Body.String(), `territory_apiserver_rate_limited_total{endpoint="join"} 1`) {
		t.Errorf("join rate-limit metric missing:\n%s", metrics.Body.String())
	}
}
