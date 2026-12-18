// Command territory-extension-proxygroup is the example controller
// extension: it reconciles ProxyGroup objects (networking.io.github.sodinq.territory/v1) into one
// Workload each, and removes that Workload when the group is deleted.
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
	identity := controllerhost.Identity{
		Name:         id,
		Version:      version,
		Capabilities: []string{"controller.proxygroup"},
	}
	if err := controllerhost.Serve(ctx, identity, proxygroup.Reconcile, controllerhost.Options{}); err != nil {
		fmt.Fprintln(os.Stderr, "territory-extension-proxygroup:", err)
		os.Exit(1)
	}
}
