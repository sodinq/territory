// Command territory-extension-proxygroup reconciles ProxyGroups into member
// Workloads plus a Velocity proxy across nodes.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/sodinq/territory/internal/controllerhost"
	"github.com/sodinq/territory/internal/proxygroup"
)

const version = "0.1.0"

func main() {
	id := os.Getenv("TERRITORY_EXTENSION_ID")
	if id == "" {
		id = "networking.proxy"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	host, err := controllerhost.OpenHost()
	if err != nil {
		fmt.Fprintln(os.Stderr, "territory-extension-proxygroup:", err)
		os.Exit(1)
	}
	defer host.Close()
	identity := controllerhost.Identity{
		Name:         id,
		Version:      version,
		Capabilities: []string{"controller.proxygroup"},
	}
	reconcile := func(ctx context.Context, object controllerhost.Object) (controllerhost.Result, error) {
		return proxygroup.ReconcileWithHost(ctx, object, host)
	}
	if err := controllerhost.Serve(ctx, identity, reconcile, controllerhost.Options{}); err != nil {
		fmt.Fprintln(os.Stderr, "territory-extension-proxygroup:", err)
		os.Exit(1)
	}
}
