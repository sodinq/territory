package controllerhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	controllerv1 "github.com/sodinq/territory/gen/go/territory/controller/v1"
	"github.com/sodinq/territory/internal/extension"
)

// EnvHostSocket names the socket the control plane's host serves
// ControllerHostService on; it is set for controller extensions.
const EnvHostSocket = extension.EnvHostSocket

// HostClient talks to the control plane's ControllerHostService so a
// reconciler can read, list and watch objects within its manifest's kinds and
// resources.read / resources.watch grants.
type HostClient struct {
	conn   *grpc.ClientConn
	client controllerv1.ControllerHostServiceClient
}

// WatchEvent is one watch observation delivered by the host.
type WatchEvent struct {
	Type     string
	Object   json.RawMessage
	Revision int64
}

// OpenHost dials the host socket from $TERRITORY_EXTENSION_HOST_SOCKET.
func OpenHost() (*HostClient, error) {
	socket := os.Getenv(EnvHostSocket)
	if socket == "" {
		return nil, fmt.Errorf("controllerhost: no host socket: set %s (the control plane sets it for controller extensions)", EnvHostSocket)
	}
	conn, err := grpc.NewClient("passthrough:///controller-host",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("controllerhost: dial host socket %s: %w", socket, err)
	}
	return &HostClient{conn: conn, client: controllerv1.NewControllerHostServiceClient(conn)}, nil
}

func (c *HostClient) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// Read fetches one object by kind and name.
func (c *HostClient) Read(ctx context.Context, kind, name string) (json.RawMessage, int64, error) {
	response, err := c.client.Read(ctx, &controllerv1.ReadRequest{Kind: kind, Name: name})
	if err != nil {
		return nil, 0, err
	}
	return json.RawMessage(response.GetObjectJson()), response.GetRevision(), nil
}

// List fetches every object of a kind matching the optional key=value selector.
func (c *HostClient) List(ctx context.Context, kind, labelSelector string) ([]json.RawMessage, error) {
	response, err := c.client.List(ctx, &controllerv1.ListRequest{Kind: kind, LabelSelector: labelSelector})
	if err != nil {
		return nil, err
	}
	out := make([]json.RawMessage, 0, len(response.GetObjectsJson()))
	for _, raw := range response.GetObjectsJson() {
		out = append(out, json.RawMessage(raw))
	}
	return out, nil
}

// Watch streams events for a kind until ctx is cancelled, the stream ends or
// fn returns an error (which is returned).
func (c *HostClient) Watch(ctx context.Context, kind, labelSelector string, afterRevision int64, fn func(WatchEvent) error) error {
	if fn == nil {
		return errors.New("controllerhost: Watch requires a callback")
	}
	stream, err := c.client.Watch(ctx, &controllerv1.WatchRequest{
		Kind:          kind,
		LabelSelector: labelSelector,
		AfterRevision: afterRevision,
	})
	if err != nil {
		return err
	}
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := fn(WatchEvent{
			Type:     event.GetType(),
			Object:   json.RawMessage(event.GetObjectJson()),
			Revision: event.GetRevision(),
		}); err != nil {
			return err
		}
	}
}
