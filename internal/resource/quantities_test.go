package resource

import (
	"context"
	"errors"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/storage"
)

func TestWorkloadQuantitiesAreValidated(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*v1alpha1.Workload)
		wantErr bool
	}{
		{
			name:   "valid",
			mutate: func(w *v1alpha1.Workload) {},
		},
		{
			name:    "heap larger than the replica memory limit",
			mutate:  func(w *v1alpha1.Workload) { w.Spec.Java.Memory = "16Gi" },
			wantErr: true,
		},
		{
			name:    "unparseable cpu",
			mutate:  func(w *v1alpha1.Workload) { w.Spec.Resources.CPU = "four" },
			wantErr: true,
		},
		{
			name:    "negative disk",
			mutate:  func(w *v1alpha1.Workload) { w.Spec.Resources.Disk = "-20Gi" },
			wantErr: true,
		},
		{
			name: "heap equal to the limit is fine",
			mutate: func(w *v1alpha1.Workload) {
				w.Spec.Java.Memory = "8Gi"
				w.Spec.Resources.Memory = "8Gi"
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := storage.NewMemStore()
			t.Cleanup(func() { _ = store.Close() })
			client := NewClient(store)

			workload := testWorkload("survival")
			workload.Spec.Java.Memory = "4Gi"
			workload.Spec.Resources = v1alpha1.ResourceRequirements{CPU: "4", Memory: "8Gi", Disk: "20Gi"}
			tc.mutate(workload)

			_, err := client.Create(context.Background(), workload)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("Create error = %v, want ErrInvalid", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
		})
	}
}
