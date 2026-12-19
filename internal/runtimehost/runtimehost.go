package runtimehost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"time"

	"github.com/sodinq/territory/api/v1"
	runtimev1 "github.com/sodinq/territory/gen/go/territory/runtime/v1"
	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/host"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Options struct {
	Socket       string
	Capabilities []string
}

func Serve(ctx context.Context, rt agentruntime.Runtime, opts Options) error {
	if rt == nil {
		return errors.New("runtimehost: a runtime is required")
	}
	socket := opts.Socket
	if socket == "" {
		socket = os.Getenv(host.EnvSocket)
	}
	if socket == "" {
		return fmt.Errorf("runtimehost: no socket: pass Options.Socket or set %s", host.EnvSocket)
	}
	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return fmt.Errorf("runtimehost: listen %s: %w", socket, err)
	}
	server := grpc.NewServer()
	runtimev1.RegisterRuntimeServiceServer(server, &service{
		runtime:      rt,
		capabilities: slices.Clone(opts.Capabilities),
	})
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
		stopped := make(chan struct{})
		go func() {
			server.GracefulStop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			server.Stop()
		}
		_ = os.Remove(socket)
		return nil
	case err := <-serveErr:
		_ = os.Remove(socket)
		if err != nil {
			return fmt.Errorf("runtimehost: serve: %w", err)
		}
		return nil
	}
}

type service struct {
	runtimev1.UnimplementedRuntimeServiceServer
	runtime      agentruntime.Runtime
	capabilities []string
}

func (s *service) Describe(context.Context, *runtimev1.DescribeRequest) (*runtimev1.DescribeResponse, error) {
	return &runtimev1.DescribeResponse{
		Name:           s.runtime.Name(),
		Version:        s.runtime.Version(),
		Capabilities:   s.capabilities,
		HostApiVersion: extension.HostAPIVersion,
	}, nil
}

func (s *service) Prepare(ctx context.Context, req *runtimev1.PrepareRequest) (*runtimev1.PrepareResponse, error) {
	allocation := &v1.Allocation{}
	if err := json.Unmarshal(req.GetAllocationJson(), allocation); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "decode allocation: %v", err)
	}
	spec, err := s.runtime.Prepare(ctx, agentruntime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     req.GetWorkDir(),
		ArtifactDir: req.GetArtifactDir(),
		RuntimeDir:  req.GetRuntimeDir(),
		NodeLabels:  req.GetNodeLabels(),
	})
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	response := &runtimev1.PrepareResponse{
		Command:            spec.Command,
		Dir:                spec.Dir,
		Env:                spec.Env,
		ReadyAddress:       spec.ReadyAddress,
		ReadyTimeoutMillis: spec.ReadyTimeout.Milliseconds(),
		StopTimeoutMillis:  spec.StopTimeout.Milliseconds(),
	}
	for _, artifact := range spec.Artifacts {
		response.Artifacts = append(response.Artifacts, &runtimev1.Artifact{
			Path:      artifact.Path,
			Sha256:    artifact.SHA256,
			SizeBytes: artifact.SizeBytes,
		})
	}
	return response, nil
}

func (s *service) Stop(ctx context.Context, req *runtimev1.StopRequest) (*runtimev1.StopResponse, error) {
	allocation := &v1.Allocation{}
	if err := json.Unmarshal(req.GetAllocationJson(), allocation); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "decode allocation: %v", err)
	}
	if err := s.runtime.Stop(ctx, agentruntime.StopRequest{
		Allocation: allocation,
		WorkDir:    req.GetWorkDir(),
		PID:        req.GetPid(),
		Graceful:   req.GetGraceful(),
	}); err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	return &runtimev1.StopResponse{}, nil
}

func (s *service) Cleanup(ctx context.Context, req *runtimev1.CleanupRequest) (*runtimev1.CleanupResponse, error) {
	allocation := &v1.Allocation{}
	if err := json.Unmarshal(req.GetAllocationJson(), allocation); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "decode allocation: %v", err)
	}
	if err := s.runtime.Cleanup(ctx, agentruntime.CleanupRequest{
		Allocation: allocation,
		WorkDir:    req.GetWorkDir(),
		PurgeData:  req.GetPurgeData(),
	}); err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	return &runtimev1.CleanupResponse{}, nil
}
