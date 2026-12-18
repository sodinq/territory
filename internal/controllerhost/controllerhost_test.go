package controllerhost

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	controllerv1 "github.com/sodinq/territory/gen/go/territory/controller/v1"
	"github.com/sodinq/territory/internal/extension"
)

func serveStub(t *testing.T, reconcile Reconciler) *controllerv1.ControllerServiceClient {
	t.Helper()
	dir, err := os.MkdirTemp("", "ch")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "e.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, Identity{Name: "networking.proxy", Version: "0.1.0", Capabilities: []string{"controller.proxygroup"}}, reconcile, Options{Socket: socket})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve returned %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not stop")
		}
	})
	conn, err := grpc.NewClient("passthrough:///controllerhost-test",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		}))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := controllerv1.NewControllerServiceClient(conn)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := client.Describe(t.Context(), &controllerv1.DescribeRequest{}); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("controller service never answered")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return &client
}

func TestServeAnswersTheHostProtocol(t *testing.T) {
	var seen Object
	reconcile := func(_ context.Context, object Object) (Result, error) {
		seen = object
		if object.Deleted {
			return Result{Writes: []Write{{Operation: OperationDelete, Object: json.RawMessage(`{"kind":"Workload","metadata":{"name":"proxy-x"}}`)}}, Message: "removed"}, nil
		}
		return Result{
			Writes:  []Write{{Operation: OperationApply, Object: json.RawMessage(`{"kind":"Workload","metadata":{"name":"proxy-x"}}`)}},
			Message: "applied",
			Requeue: true,
		}, nil
	}
	client := serveStub(t, reconcile)
	ctx := t.Context()

	describe, err := (*client).Describe(ctx, &controllerv1.DescribeRequest{})
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if describe.GetName() != "networking.proxy" || describe.GetVersion() != "0.1.0" || describe.GetHostApiVersion() != extension.HostAPIVersion {
		t.Errorf("Describe = %+v", describe)
	}
	if len(describe.GetCapabilities()) != 1 || describe.GetCapabilities()[0] != "controller.proxygroup" {
		t.Errorf("capabilities = %v", describe.GetCapabilities())
	}

	objectJSON := []byte(`{"apiVersion":"networking.io.github.sodinq.territory/v1","kind":"ProxyGroup","metadata":{"name":"pvp"},"spec":{"members":["alice"]}}`)
	response, err := (*client).Reconcile(ctx, &controllerv1.ReconcileRequest{
		Kind: "ProxyGroup", Name: "pvp", ObjectJson: objectJSON, Generation: 3,
	})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if seen.Kind != "ProxyGroup" || seen.Name != "pvp" || seen.Generation != 3 || seen.Deleted || string(seen.Raw) != string(objectJSON) {
		t.Errorf("reconciler saw %+v", seen)
	}
	if len(response.GetWrites()) != 1 || response.GetWrites()[0].GetOperation() != controllerv1.ResourceWrite_OPERATION_APPLY {
		t.Errorf("writes = %+v", response.GetWrites())
	}
	if response.GetMessage() != "applied" || !response.GetRequeue() {
		t.Errorf("message/requeue = %q/%v", response.GetMessage(), response.GetRequeue())
	}

	// A deleted observation carries the last object state so the controller
	// can clean up after its children.
	response, err = (*client).Reconcile(ctx, &controllerv1.ReconcileRequest{Kind: "ProxyGroup", Name: "pvp", Deleted: true, ObjectJson: objectJSON})
	if err != nil {
		t.Fatalf("Reconcile deleted: %v", err)
	}
	if !seen.Deleted || string(seen.Raw) != string(objectJSON) || seen.Name != "pvp" {
		t.Errorf("reconciler saw deleted %+v", seen)
	}
	if len(response.GetWrites()) != 1 || response.GetWrites()[0].GetOperation() != controllerv1.ResourceWrite_OPERATION_DELETE {
		t.Errorf("deletes writes = %+v", response.GetWrites())
	}
}

func TestServeSurfacesErrors(t *testing.T) {
	client := serveStub(t, func(context.Context, Object) (Result, error) {
		return Result{}, errors.New("no thanks")
	})
	if _, err := (*client).Reconcile(t.Context(), &controllerv1.ReconcileRequest{Kind: "ProxyGroup", Name: "x"}); err == nil || !strings.Contains(err.Error(), "no thanks") {
		t.Errorf("Reconcile error = %v, want the reconciler's message", err)
	}

	unknownOp := serveStub(t, func(context.Context, Object) (Result, error) {
		return Result{Writes: []Write{{Operation: "FLY", Object: json.RawMessage(`{}`)}}}, nil
	})
	if _, err := (*unknownOp).Reconcile(t.Context(), &controllerv1.ReconcileRequest{Kind: "ProxyGroup", Name: "x"}); err == nil || !strings.Contains(err.Error(), `unknown write operation "FLY"`) {
		t.Errorf("unknown operation error = %v", err)
	}
}

func TestServeNeedsAReconcilerAndIdentity(t *testing.T) {
	if err := Serve(t.Context(), Identity{Name: "x"}, nil, Options{Socket: "/tmp/x"}); err == nil {
		t.Error("Serve accepted a nil reconciler")
	}
	if err := Serve(t.Context(), Identity{}, func(context.Context, Object) (Result, error) { return Result{}, nil }, Options{Socket: "/tmp/x"}); err == nil {
		t.Error("Serve accepted an empty identity")
	}
	reconciler := func(context.Context, Object) (Result, error) { return Result{}, nil }
	if err := Serve(t.Context(), Identity{Name: "x"}, reconciler, Options{}); err == nil {
		t.Error("Serve accepted an empty socket")
	}
}
