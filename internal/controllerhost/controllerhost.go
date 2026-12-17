// Package controllerhost serves a reconcile function as a controller
// extension: it is the extension side of territory.controller.v1, the mirror
// image of the control plane's controller loop.
package controllerhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	controllerv1 "github.com/sodinq/territory/gen/go/territory/controller/v1"
	"github.com/sodinq/territory/internal/extension"
)

// EnvSocket is the socket variable the host sets; kept in step with
// host.EnvSocket without importing the host package.
const EnvSocket = "TERRITORY_EXTENSION_SOCKET"

// The write operations a reconciler may answer with.
const (
	OperationApply        = "APPLY"
	OperationUpdateStatus = "UPDATE_STATUS"
	OperationDelete       = "DELETE"
)

// Object is one change the extension is asked to reconcile.
type Object struct {
	Kind       string
	Name       string
	Generation int64
	// Raw is the complete object as JSON; nil when Deleted is true.
	Raw     json.RawMessage
	Deleted bool
}

// Write is one change the extension wants the host to perform.
type Write struct {
	Operation string
	Object    json.RawMessage
}

// Result is the reconciler's answer.
type Result struct {
	Writes  []Write
	Message string
	Requeue bool
}

// Reconciler answers one object change.
type Reconciler func(ctx context.Context, object Object) (Result, error)

type Options struct {
	// Socket is the Unix socket to listen on. Empty uses $TERRITORY_EXTENSION_SOCKET.
	Socket string
}

// Identity is what Describe reports to the host; it must match the installed
// manifest.
type Identity struct {
	Name         string
	Version      string
	Capabilities []string
}

// Serve listens on the extension socket and answers ControllerService until
// ctx is cancelled, then removes the socket.
func Serve(ctx context.Context, identity Identity, reconcile Reconciler, opts Options) error {
	if reconcile == nil {
		return errors.New("controllerhost: a reconciler is required")
	}
	if identity.Name == "" {
		return errors.New("controllerhost: Identity.Name is required")
	}
	socket := opts.Socket
	if socket == "" {
		socket = os.Getenv(EnvSocket)
	}
	if socket == "" {
		return fmt.Errorf("controllerhost: no socket: pass Options.Socket or set %s", EnvSocket)
	}
	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return fmt.Errorf("controllerhost: listen %s: %w", socket, err)
	}
	server := grpc.NewServer()
	controllerv1.RegisterControllerServiceServer(server, &service{
		identity:  identity,
		reconcile: reconcile,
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
			return fmt.Errorf("controllerhost: serve: %w", err)
		}
		return nil
	}
}

type service struct {
	controllerv1.UnimplementedControllerServiceServer
	identity  Identity
	reconcile Reconciler
}

func (s *service) Describe(context.Context, *controllerv1.DescribeRequest) (*controllerv1.DescribeResponse, error) {
	return &controllerv1.DescribeResponse{
		Name:           s.identity.Name,
		Version:        s.identity.Version,
		Capabilities:   slices.Clone(s.identity.Capabilities),
		HostApiVersion: extension.HostAPIVersion,
	}, nil
}

func (s *service) Reconcile(ctx context.Context, request *controllerv1.ReconcileRequest) (*controllerv1.ReconcileResponse, error) {
	object := Object{
		Kind:       request.GetKind(),
		Name:       request.GetName(),
		Generation: request.GetGeneration(),
		Deleted:    request.GetDeleted(),
	}
	if !object.Deleted {
		object.Raw = request.GetObjectJson()
	}
	result, err := s.reconcile(ctx, object)
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	response := &controllerv1.ReconcileResponse{
		Message: result.Message,
		Requeue: result.Requeue,
	}
	for _, write := range result.Writes {
		operation, err := operationFromString(write.Operation)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		response.Writes = append(response.Writes, &controllerv1.ResourceWrite{
			Operation:  operation,
			ObjectJson: write.Object,
		})
	}
	return response, nil
}

func operationFromString(operation string) (controllerv1.ResourceWrite_Operation, error) {
	switch operation {
	case OperationApply:
		return controllerv1.ResourceWrite_OPERATION_APPLY, nil
	case OperationUpdateStatus:
		return controllerv1.ResourceWrite_OPERATION_UPDATE_STATUS, nil
	case OperationDelete:
		return controllerv1.ResourceWrite_OPERATION_DELETE, nil
	default:
		return controllerv1.ResourceWrite_OPERATION_UNSPECIFIED, fmt.Errorf("unknown write operation %q", operation)
	}
}
