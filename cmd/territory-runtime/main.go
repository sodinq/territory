// Command territory-runtime is the runtime extension binary: one executable
// that serves minecraft.paper or minecraft.vanilla, chosen by the extension id
// the host passes in TERRITORY_EXTENSION_ID.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/runtime/paper"
	"github.com/sodinq/territory/internal/agent/runtime/vanilla"
	"github.com/sodinq/territory/internal/agent/runtime/velocity"
	"github.com/sodinq/territory/internal/host"
	"github.com/sodinq/territory/internal/runtimehost"
)

func main() {
	rt, capabilities, err := runtimeFor(os.Getenv(host.EnvID))
	if err != nil {
		fmt.Fprintln(os.Stderr, "territory-runtime:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runtimehost.Serve(ctx, rt, runtimehost.Options{Capabilities: capabilities}); err != nil {
		fmt.Fprintln(os.Stderr, "territory-runtime:", err)
		os.Exit(1)
	}
}

// runtimeFor picks the runtime and the capabilities this binary provides for
// an extension id. They must match the installed extension.hcl, or the host
// refuses the handshake.
func runtimeFor(id string) (agentruntime.Runtime, []string, error) {
	switch id {
	case "minecraft.paper":
		return &paper.Runtime{Downloader: paper.NewDownloader(), JavaLocator: paper.NewJavaLocator()}, []string{"runtime.minecraft.paper"}, nil
	case "minecraft.vanilla":
		return &vanilla.Runtime{JavaLocator: paper.NewJavaLocator()}, []string{"runtime.minecraft.vanilla"}, nil
	case "minecraft.velocity":
		return &velocity.Runtime{Downloader: velocity.NewDownloader(), JavaLocator: paper.NewJavaLocator()}, []string{"runtime.minecraft.velocity"}, nil
	default:
		return nil, nil, fmt.Errorf("unknown extension id %q: this binary serves minecraft.paper, minecraft.vanilla and minecraft.velocity (set %s)", id, host.EnvID)
	}
}
