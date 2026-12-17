package host

import (
	"context"
	"fmt"

	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/extension"
)

// Proxy is the runtime.Runtime an agent registers for an extension package.
// Its identity comes from the manifest, so the node reports the runtime before
// the process is up; calls fail clearly until the handshake has succeeded and
// again once the host has stopped.
type Proxy struct {
	host     *Host
	manifest *extension.Manifest
}

func (h *Host) Proxy() *Proxy {
	return &Proxy{host: h, manifest: h.opts.Manifest}
}

func (p *Proxy) Name() string { return p.manifest.ID }

func (p *Proxy) Version() string { return p.manifest.Version }

func (p *Proxy) Prepare(ctx context.Context, req agentruntime.PrepareRequest) (*agentruntime.LaunchSpec, error) {
	runtime, err := p.current()
	if err != nil {
		return nil, err
	}
	return runtime.Prepare(ctx, req)
}

func (p *Proxy) Stop(ctx context.Context, req agentruntime.StopRequest) error {
	runtime, err := p.current()
	if err != nil {
		return err
	}
	return runtime.Stop(ctx, req)
}

func (p *Proxy) Cleanup(ctx context.Context, req agentruntime.CleanupRequest) error {
	runtime, err := p.current()
	if err != nil {
		return err
	}
	return runtime.Cleanup(ctx, req)
}

func (p *Proxy) current() (agentruntime.Runtime, error) {
	runtime, ok := p.host.Runtime()
	if !ok {
		return nil, fmt.Errorf("runtime %s: extension %s %s is not running", p.Name(), p.manifest.ID, p.manifest.Version)
	}
	return runtime, nil
}
