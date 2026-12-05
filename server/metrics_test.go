package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMetricsRejectsForwardedLoopbackWithoutAuth(t *testing.T) {
	a := &app{cfg: config{}, sessions: make(map[string]*session), obs: newObservability()}

	forwarded := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
	forwarded.RemoteAddr = "127.0.0.1:52344"
	forwarded.Header.Set("X-Forwarded-For", "203.0.113.9")
	recorder := httptest.NewRecorder()
	a.handleMetrics(recorder, forwarded)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("forwarded loopback request status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}

	local := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
	local.RemoteAddr = "127.0.0.1:52345"
	recorder = httptest.NewRecorder()
	a.handleMetrics(recorder, local)
	if recorder.Code != http.StatusOK {
		t.Fatalf("direct local request status = %d, want %d", recorder.Code, http.StatusOK)
	}
}
