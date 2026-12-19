package controller

import (
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/audit"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func TestAuditPrunerRemovesExpiredRecords(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	for _, age := range []time.Duration{48 * time.Hour, time.Hour, 0} {
		record := audit.NewRecord(now.Add(-age), "ops", "create", v1.KindWorkload, "survival", 201, "", "", "")
		if _, err := resources.Create(t.Context(), record); err != nil {
			t.Fatalf("seed audit record: %v", err)
		}
	}
	pruner := NewAuditPruner(resources, 24*time.Hour, nil)
	pruner.Now = func() time.Time { return now }
	if _, err := pruner.Reconcile(t.Context(), Request{Kind: v1.KindAuditRecord}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	remaining, err := resources.List(t.Context(), v1.KindAuditRecord, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list remaining: %v", err)
	}
	if len(remaining) != 2 {
		t.Fatalf("remaining audit records = %d, want 2", len(remaining))
	}
	for _, snap := range remaining {
		record := snap.Object.(*v1.AuditRecord)
		if record.Spec.Time.Time.Before(now.Add(-24 * time.Hour)) {
			t.Errorf("expired record survived: %v", record.Spec.Time.Time)
		}
	}
	// Disabled retention never prunes.
	disabled := NewAuditPruner(resources, 0, nil)
	disabled.Now = func() time.Time { return now.Add(1000 * time.Hour) }
	if _, err := disabled.Reconcile(t.Context(), Request{Kind: v1.KindAuditRecord}); err != nil {
		t.Fatalf("disabled Reconcile: %v", err)
	}
	remaining, _ = resources.List(t.Context(), v1.KindAuditRecord, resource.ListOptions{})
	if len(remaining) != 2 {
		t.Fatalf("disabled pruner removed records: %d left", len(remaining))
	}
}
