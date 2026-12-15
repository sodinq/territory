package apiserver

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/resource"
)

type fakeLogs struct {
	tail   []byte
	chunks chan []byte
	closed bool
}

func (f *fakeLogs) Tail(string, int) []byte { return f.tail }
func (f *fakeLogs) Follow(string) (<-chan []byte, func()) {
	return f.chunks, func() { f.closed = true }
}

func TestLogsEndpointServesTail(t *testing.T) {
	server, client := testServer(t)
	logs := &fakeLogs{tail: []byte("line one\nline two\n")}
	server.opts.Logs = logs
	createAllocation(t, client, "survival-0")

	recorder := do(t, server.Handler(), http.MethodGet, apiPrefix+"/allocations/survival-0/logs?tail=2", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Body.String(); got != "line one\nline two\n" {
		t.Errorf("body = %q, want the tail", got)
	}
}

func TestLogsEndpointStreamsFollow(t *testing.T) {
	server, client := testServer(t)
	logs := &fakeLogs{chunks: make(chan []byte, 4)}
	server.opts.Logs = logs
	createAllocation(t, client, "survival-0")

	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, httpServer.URL+apiPrefix+"/allocations/survival-0/logs?follow=true", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("logs request: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}

	logs.chunks <- []byte("started\n")
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 64)
		n, _ := response.Body.Read(buf)
		got <- buf[:n]
	}()
	select {
	case chunk := <-got:
		if !bytes.Contains(chunk, []byte("started")) {
			t.Errorf("streamed %q, want the chunk", chunk)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no chunk streamed to the follower")
	}
	cancel()
}

func TestLogsEndpointRejectsNonAllocationsAndMissingBuffer(t *testing.T) {
	server, client := testServer(t)
	createAllocation(t, client, "survival-0")

	if rec := do(t, server.Handler(), http.MethodGet, apiPrefix+"/allocations/survival-0/logs", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("without a log buffer = %d, want 503", rec.Code)
	}
	server.opts.Logs = &fakeLogs{}
	if rec := do(t, server.Handler(), http.MethodGet, apiPrefix+"/workloads/survival/logs", nil); rec.Code != http.StatusNotFound {
		t.Errorf("logs on a workload = %d, want 404", rec.Code)
	}
	if rec := do(t, server.Handler(), http.MethodGet, apiPrefix+"/allocations/ghost/logs", nil); rec.Code != http.StatusNotFound {
		t.Errorf("logs of an unknown allocation = %d, want 404", rec.Code)
	}
}

// createAllocation stores an allocation directly; the handler reads it back
// for its 404 check.
func createAllocation(t *testing.T, client *resource.Client, name string) {
	t.Helper()
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = name
	allocation.Spec.WorkloadName = "survival"
	allocation.Spec.NodeName = "node-01"
	allocation.Spec.Runtime = "minecraft.paper"
	if _, err := client.Create(t.Context(), allocation); err != nil {
		t.Fatalf("create allocation: %v", err)
	}
}
