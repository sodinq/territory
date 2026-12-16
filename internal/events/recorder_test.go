package events

import (
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func newRecorder(t *testing.T) (*Recorder, *resource.Client) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	client := resource.NewClient(store)
	return NewRecorder(client, nil), client
}

func workloadObject() *v1alpha1.Workload {
	workload := &v1alpha1.Workload{}
	workload.TypeMeta.Kind = v1alpha1.KindWorkload
	workload.ObjectMeta.Name = "survival"
	return workload
}

func TestNormalRecordsOneEvent(t *testing.T) {
	recorder, client := newRecorder(t)
	recorder.Normal(t.Context(), "workload-controller", workloadObject(), "Scheduled", "bound 2 replicas as survival-0, survival-1")

	snapshot, err := client.Get(t.Context(), v1alpha1.KindEvent, "survival.scheduled")
	if err != nil {
		t.Fatalf("event not created: %v", err)
	}
	event := snapshot.Object.(*v1alpha1.Event)
	if event.Type != v1alpha1.EventNormal || event.Reason != "Scheduled" || event.Count != 1 {
		t.Errorf("event = %+v", event)
	}
	if event.InvolvedObject.Kind != "Workload" || event.InvolvedObject.Name != "survival" {
		t.Errorf("involvedObject = %+v", event.InvolvedObject)
	}
	if event.FirstTimestamp == nil || event.LastTimestamp == nil {
		t.Error("event has no timestamps")
	}
}

func TestRepeatsCoalesceIntoOneEvent(t *testing.T) {
	recorder, client := newRecorder(t)
	object := workloadObject()
	recorder.Warning(t.Context(), "workload-controller", object, "Unschedulable", "first")
	recorder.Warning(t.Context(), "workload-controller", object, "Unschedulable", "second")

	snapshot, err := client.Get(t.Context(), v1alpha1.KindEvent, "survival.unschedulable")
	if err != nil {
		t.Fatalf("event not found: %v", err)
	}
	event := snapshot.Object.(*v1alpha1.Event)
	if event.Count != 2 {
		t.Errorf("count = %d, want 2", event.Count)
	}
	if event.Message != "second" {
		t.Errorf("message = %q, want the latest", event.Message)
	}
	if event.Type != v1alpha1.EventWarning {
		t.Errorf("type = %q, want Warning", event.Type)
	}
	all, err := client.List(t.Context(), v1alpha1.KindEvent, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 1 {
		t.Errorf("stored %d events, want 1", len(all))
	}
}

func TestDifferentCausesAreDifferentEvents(t *testing.T) {
	recorder, client := newRecorder(t)
	object := workloadObject()
	recorder.Normal(t.Context(), "workload-controller", object, "Scheduled", "bound")
	recorder.Warning(t.Context(), "workload-controller", object, "Unschedulable", "no node fits")

	all, err := client.List(t.Context(), v1alpha1.KindEvent, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 2 {
		t.Errorf("stored %d events, want 2 (one per reason)", len(all))
	}
}

func TestEventNameIsAValidResourceName(t *testing.T) {
	tests := map[string]string{
		"Scheduled":     "survival.scheduled",
		"Node Lost":     "survival.node-lost",
		"phase=Running": "survival.phase-running",
	}
	for reason, want := range tests {
		if got := EventName("survival", reason); got != want {
			t.Errorf("EventName(survival, %q) = %q, want %q", reason, got, want)
		}
	}
}

func TestNilRecorderIsSafe(t *testing.T) {
	var recorder *Recorder
	recorder.Normal(t.Context(), "x", workloadObject(), "Scheduled", "message")
}
