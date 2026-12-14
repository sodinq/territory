package resource

import (
	"fmt"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/quantity"
)

func validateWorkloadQuantities(workload *v1alpha1.Workload) error {
	spec := workload.Spec
	heap, err := parseOptionalBytes(spec.Java.Memory, "spec.java.memory")
	if err != nil {
		return err
	}
	limit, err := parseOptionalBytes(spec.Resources.Memory, "spec.resources.memory")
	if err != nil {
		return err
	}
	if heap > 0 && limit > 0 && heap > limit {
		return fmt.Errorf("spec.java.memory (%s) exceeds spec.resources.memory (%s); the heap cannot be larger than the replica's memory limit", spec.Java.Memory, spec.Resources.Memory)
	}
	for field, value := range map[string]v1alpha1.Quantity{
		"spec.resources.disk": spec.Resources.Disk,
	} {
		if _, err := parseOptionalBytes(value, field); err != nil {
			return err
		}
	}
	if _, err := parseOptionalMilliCPU(spec.Resources.CPU, "spec.resources.cpu"); err != nil {
		return err
	}
	return nil
}

func parseOptionalBytes(value v1alpha1.Quantity, field string) (int64, error) {
	if value.IsZero() {
		return 0, nil
	}
	parsed, err := quantity.ParseBytes(string(value))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", field, err)
	}
	return parsed, nil
}

func parseOptionalMilliCPU(value v1alpha1.Quantity, field string) (int64, error) {
	if value.IsZero() {
		return 0, nil
	}
	parsed, err := quantity.ParseMilliCPU(string(value))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", field, err)
	}
	return parsed, nil
}
