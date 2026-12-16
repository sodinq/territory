package apiserver

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func testServer(t *testing.T) (*Server, *resource.Client) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	client := resource.NewClient(store)
	server, err := New(Options{
		Addr:      "127.0.0.1:0",
		Resources: client,
		Insecure:  true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return server, client
}

func workloadBody(t *testing.T, name string) []byte {
	t.Helper()
	workload := &v1alpha1.Workload{TypeMeta: v1alpha1.TypeMeta{
		APIVersion: v1alpha1.GroupVersion,
		Kind:       v1alpha1.KindWorkload,
	}}
	workload.ObjectMeta.Name = name
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Replicas = 1
	workload.Spec.Server.Version = "1.21.11"
	workload.Spec.Server.EULA = true
	body, err := json.Marshal(workload)
	if err != nil {
		t.Fatalf("marshal workload: %v", err)
	}
	return body
}

func do(t *testing.T, handler http.Handler, method, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHealthAndReadiness(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()

	if rec := do(t, handler, http.MethodGet, "/healthz", nil); rec.Code != http.StatusOK {
		t.Errorf("/healthz = %d, want 200", rec.Code)
	}
	if rec := do(t, handler, http.MethodGet, "/readyz", nil); rec.Code != http.StatusOK {
		t.Errorf("/readyz = %d, want 200", rec.Code)
	}
	if rec := do(t, handler, http.MethodGet, "/version", nil); rec.Code != http.StatusOK {
		t.Errorf("/version = %d, want 200", rec.Code)
	}
}

func TestDiscoveryListsKinds(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()

	rec := do(t, handler, http.MethodGet, apiPrefix, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("discovery = %d, want 200", rec.Code)
	}
	var list apiResourceList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode discovery: %v", err)
	}
	names := map[string]bool{}
	for _, resource := range list.Resources {
		names[resource.Name] = true
	}
	for _, want := range []string{"nodes", "workloads", "allocations", "workloads/status"} {
		if !names[want] {
			t.Errorf("discovery is missing %q", want)
		}
	}
}

func TestResourceLifecycle(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()

	rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "survival"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	var created v1alpha1.Workload
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created workload: %v", err)
	}
	if created.ObjectMeta.UID == "" || created.ObjectMeta.ResourceVersion == 0 {
		t.Fatalf("created object lacks identity: %+v", created.ObjectMeta)
	}

	rec = do(t, handler, http.MethodGet, apiPrefix+"/workloads/survival", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d, want 200", rec.Code)
	}

	rec = do(t, handler, http.MethodGet, apiPrefix+"/workloads", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d, want 200", rec.Code)
	}
	var list listResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if list.Kind != "WorkloadList" || len(list.Items) != 1 {
		t.Fatalf("list = %+v, want one WorkloadList item", list)
	}

	updated := created.DeepCopy()
	updated.Spec.Replicas = 2
	body, err := json.Marshal(updated)
	if err != nil {
		t.Fatalf("marshal update: %v", err)
	}
	rec = do(t, handler, http.MethodPut, apiPrefix+"/workloads/survival", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var afterUpdate v1alpha1.Workload
	if err := json.Unmarshal(rec.Body.Bytes(), &afterUpdate); err != nil {
		t.Fatalf("decode updated workload: %v", err)
	}
	if afterUpdate.ObjectMeta.Generation != 2 {
		t.Errorf("generation = %d, want 2", afterUpdate.ObjectMeta.Generation)
	}
	if rec := do(t, handler, http.MethodPut, apiPrefix+"/workloads/survival", body); rec.Code != http.StatusConflict {
		t.Errorf("stale update = %d, want 409", rec.Code)
	}
	unversioned := created.DeepCopy()
	unversioned.ObjectMeta.ResourceVersion = 0
	unversionedBody, err := json.Marshal(unversioned)
	if err != nil {
		t.Fatalf("marshal unversioned update: %v", err)
	}
	if rec := do(t, handler, http.MethodPut, apiPrefix+"/workloads/survival", unversionedBody); rec.Code != http.StatusConflict {
		t.Errorf("unversioned update = %d, want 409", rec.Code)
	}

	if rec := do(t, handler, http.MethodDelete, apiPrefix+"/workloads/survival", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d, want 200", rec.Code)
	}
	if rec := do(t, handler, http.MethodGet, apiPrefix+"/workloads/survival", nil); rec.Code != http.StatusNotFound {
		t.Errorf("get after delete = %d, want 404", rec.Code)
	}
}

func TestStatusSubresource(t *testing.T) {
	server, client := testServer(t)
	handler := server.Handler()

	if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "survival")); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d, want 201", rec.Code)
	}

	snap, err := client.Get(t.Context(), v1alpha1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	workload := snap.Object.(*v1alpha1.Workload)
	workload.Status.Phase = v1alpha1.WorkloadPhaseRunning
	workload.Status.ReadyReplicas = 1
	body, err := json.Marshal(workload)
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}

	rec := do(t, handler, http.MethodPut, apiPrefix+"/workloads/survival/status", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("put status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	rec = do(t, handler, http.MethodGet, apiPrefix+"/workloads/survival", nil)
	var got v1alpha1.Workload
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Status.Phase != v1alpha1.WorkloadPhaseRunning {
		t.Errorf("status phase = %q, want Running", got.Status.Phase)
	}
	if got.Spec.Replicas != 1 {
		t.Errorf("status write clobbered the spec: replicas = %d", got.Spec.Replicas)
	}
}

func TestEventsFilterByInvolvedObject(t *testing.T) {
	server, client := testServer(t)
	handler := server.Handler()

	for _, event := range []*v1alpha1.Event{
		{InvolvedObject: v1alpha1.ObjectReference{Kind: "Workload", Name: "survival"}, Type: v1alpha1.EventNormal, Reason: "Scheduled", Message: "bound"},
		{InvolvedObject: v1alpha1.ObjectReference{Kind: "Workload", Name: "survival"}, Type: v1alpha1.EventWarning, Reason: "Unschedulable", Message: "no node"},
		{InvolvedObject: v1alpha1.ObjectReference{Kind: "Allocation", Name: "other-0"}, Type: v1alpha1.EventWarning, Reason: "Failed", Message: "boom"},
	} {
		event.ObjectMeta.Name = "event-" + strings.ToLower(event.Reason)
		if _, err := client.Create(t.Context(), event); err != nil {
			t.Fatalf("create event: %v", err)
		}
	}

	recorder := do(t, handler, http.MethodGet, apiPrefix+"/events?involvedObject=Workload/survival", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var list listResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("filtered to %d events, want 2", len(list.Items))
	}

	recorder = do(t, handler, http.MethodGet, apiPrefix+"/events?involvedObject=Workload/survival&reason=Unschedulable", nil)
	if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("filtered to %d events, want 1", len(list.Items))
	}
}

func TestRejectsInvalidAndUnknown(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()

	if rec := do(t, handler, http.MethodGet, apiPrefix+"/widgets", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown kind = %d, want 404", rec.Code)
	}
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", []byte(`{"metadata":{"name":"BAD NAME"},"spec":{}}`)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("invalid object = %d, want 422", rec.Code)
	}
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", []byte(`{"metadata":{"name":"ok"},"spec":{"unknownField":1}}`)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("unknown field = %d, want 422", rec.Code)
	}
}

func TestWatchStreamsEvents(t *testing.T) {
	server, _ := testServer(t)
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	ctx := t.Context()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, httpServer.URL+apiPrefix+"/workloads?watch=true", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("watch request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("watch status = %d, want 200", resp.StatusCode)
	}

	if _, err := http.Post(httpServer.URL+apiPrefix+"/workloads", "application/json", bytes.NewReader(workloadBody(t, "survival"))); err != nil {
		t.Fatalf("create: %v", err)
	}

	var event watchEvent
	decoder := json.NewDecoder(resp.Body)
	read := make(chan error, 1)
	go func() { read <- decoder.Decode(&event) }()
	select {
	case err := <-read:
		if err != nil {
			t.Fatalf("decode watch event: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for a watch event")
	}

	if event.Type != string(resource.EventAdded) {
		t.Errorf("event type = %q, want ADDED", event.Type)
	}
	var watched v1alpha1.Workload
	if err := json.Unmarshal(event.Object, &watched); err != nil {
		t.Fatalf("decode watched object: %v", err)
	}
	if watched.ObjectMeta.Name != "survival" {
		t.Errorf("watched object = %q, want survival", watched.ObjectMeta.Name)
	}
}
