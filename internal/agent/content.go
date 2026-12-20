package agent

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/sodinq/territory/api/v1"
	agentcontent "github.com/sodinq/territory/internal/agent/content"
)

func (a *Agent) prepareBeforeStart(ctx context.Context, allocation *v1.Allocation, workDir string) error {
	if err := a.restoreBeforePrepare(ctx, allocation, workDir); err != nil {
		return err
	}
	if len(allocation.Spec.Files) == 0 && len(allocation.Spec.Plugins) == 0 {
		return nil
	}
	stager := a.content
	if stager == nil {
		stager = agentcontent.New()
	}
	artifactDir := filepath.Join(a.cfg.DataDir, "artifacts")
	if err := stager.Stage(ctx, artifactDir, workDir, allocation.Spec.Files, allocation.Spec.Plugins); err != nil {
		return fmt.Errorf("stage content: %w", err)
	}
	return nil
}
