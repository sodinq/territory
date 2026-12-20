package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sodinq/territory/internal/controllerhost"
	"github.com/sodinq/territory/internal/host"
	"github.com/sodinq/territory/internal/modrinth"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	version := os.Getenv(host.EnvVersion)
	if version == "" {
		version = "0.1.0"
	}
	client := &http.Client{Timeout: 30 * time.Second}
	identity := controllerhost.Identity{
		Name:         modrinth.Provider,
		Version:      version,
		Capabilities: []string{"controller.content"},
	}
	reconcile := func(ctx context.Context, object controllerhost.Object) (controllerhost.Result, error) {
		return modrinth.Reconcile(ctx, object, modrinth.Options{Client: client})
	}
	if err := controllerhost.Serve(ctx, identity, reconcile, controllerhost.Options{}); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
