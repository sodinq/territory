package host

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	runtimev1 "github.com/sodinq/territory/gen/go/territory/runtime/v1"
	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/extension"
)

// Runtime adapts a running extension's gRPC service to the agent's runtime
// contract, so the supervisor launches extension-provided runtimes the same
// way it launches the compiled-in ones.
type Runtime struct {
	manifest *extension.Manifest
	describe *runtimev1.DescribeResponse
	client   runtimev1.RuntimeServiceClient
}

func (r *Runtime) Name() string {
	if name := r.describe.GetName(); name != "" {
		return name
	}
	return r.manifest.ID
}

func (r *Runtime) Version() string {
	if version := r.describe.GetVersion(); version != "" {
		return version
	}
	return r.manifest.Version
}

func (r *Runtime) Prepare(ctx context.Context, req agentruntime.PrepareRequest) (*agentruntime.LaunchSpec, error) {
	if req.Allocation == nil {
		return nil, fmt.Errorf("runtime %s: prepare called without an allocation", r.Name())
	}
	allocation, err := json.Marshal(req.Allocation)
	if err != nil {
		return nil, fmt.Errorf("runtime %s: encode allocation: %w", r.Name(), err)
	}
	response, err := r.client.Prepare(ctx, &runtimev1.PrepareRequest{
		AllocationJson: allocation,
		WorkDir:        req.WorkDir,
		ArtifactDir:    req.ArtifactDir,
		RuntimeDir:     req.RuntimeDir,
		NodeLabels:     req.NodeLabels,
	})
	if err != nil {
		return nil, fmt.Errorf("runtime %s: prepare %s: %w", r.Name(), req.Allocation.ObjectMeta.Name, err)
	}
	if len(response.GetCommand()) == 0 {
		return nil, fmt.Errorf("runtime %s: prepare returned no command", r.Name())
	}
	spec := &agentruntime.LaunchSpec{
		Command:      response.GetCommand(),
		Dir:          response.GetDir(),
		Env:          response.GetEnv(),
		ReadyAddress: response.GetReadyAddress(),
		ReadyTimeout: time.Duration(response.GetReadyTimeoutMillis()) * time.Millisecond,
		StopTimeout:  time.Duration(response.GetStopTimeoutMillis()) * time.Millisecond,
	}
	for _, artifact := range response.GetArtifacts() {
		spec.Artifacts = append(spec.Artifacts, agentruntime.Artifact{
			Path:      artifact.GetPath(),
			SHA256:    artifact.GetSha256(),
			SizeBytes: artifact.GetSizeBytes(),
		})
	}
	return spec, nil
}

func (r *Runtime) Stop(ctx context.Context, req agentruntime.StopRequest) error {
	allocation, err := encodeAllocation(r.Name(), "stop", req.Allocation)
	if err != nil {
		return err
	}
	if _, err := r.client.Stop(ctx, &runtimev1.StopRequest{
		AllocationJson: allocation,
		WorkDir:        req.WorkDir,
		Pid:            req.PID,
		Graceful:       req.Graceful,
	}); err != nil {
		return fmt.Errorf("runtime %s: stop %s: %w", r.Name(), req.Allocation.ObjectMeta.Name, err)
	}
	return nil
}

func (r *Runtime) Cleanup(ctx context.Context, req agentruntime.CleanupRequest) error {
	allocation, err := encodeAllocation(r.Name(), "cleanup", req.Allocation)
	if err != nil {
		return err
	}
	if _, err := r.client.Cleanup(ctx, &runtimev1.CleanupRequest{
		AllocationJson: allocation,
		WorkDir:        req.WorkDir,
		PurgeData:      req.PurgeData,
	}); err != nil {
		return fmt.Errorf("runtime %s: cleanup %s: %w", r.Name(), req.Allocation.ObjectMeta.Name, err)
	}
	return nil
}

func encodeAllocation(runtimeName, verb string, allocation *v1alpha1.Allocation) ([]byte, error) {
	if allocation == nil {
		return nil, fmt.Errorf("runtime %s: %s called without an allocation", runtimeName, verb)
	}
	data, err := json.Marshal(allocation)
	if err != nil {
		return nil, fmt.Errorf("runtime %s: encode allocation for %s: %w", runtimeName, verb, err)
	}
	return data, nil
}
