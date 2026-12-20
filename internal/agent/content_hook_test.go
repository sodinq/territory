package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/agent/worldfiles"
	"github.com/sodinq/territory/internal/worlds"
)

func TestPrepareBeforeStartRestoresWorldThenStagesContent(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	if err := os.MkdirAll(filepath.Join(source, "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "world", "level.dat"), []byte("restored-level"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := v1.AllocationSpec{
		WorkloadName: "survival",
		Ordinal:      0,
		Server:       v1.ServerSpec{WorldName: "world"},
		Files:        []v1.ContentFile{{Path: "world/overlay.txt", Text: "from-content"}},
	}
	archive := filepath.Join(t.TempDir(), "world.tar")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	size, sha, err := worldfiles.Archive(ctx, source, spec, file)
	_ = file.Close()
	if err != nil {
		t.Fatalf("Archive: %v", err)
	}
	worldsDir := t.TempDir()
	store, err := worlds.New(worldsDir)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, sha, size, blob); err != nil {
		t.Fatalf("Put: %v", err)
	}
	_ = blob.Close()
	client := &restoreSnapshotClient{found: &agentv1.FindWorldSnapshotResponse{
		Found: true, Name: "snap-1", Sha256: sha, SizeBytes: size, Format: "tar", SourceNode: "node-01",
	}}
	agent := &Agent{cfg: Config{WorldsDir: worldsDir, DataDir: t.TempDir()}, log: zap.NewNop()}
	agent.setSessionClient(client)
	allocation := &v1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	allocation.Spec = spec
	target := t.TempDir()
	if err := agent.prepareBeforeStart(ctx, allocation, target); err != nil {
		t.Fatalf("prepareBeforeStart: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(target, "world", "level.dat")); err != nil || string(got) != "restored-level" {
		t.Fatalf("restored world = %q (err %v)", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(target, "world", "overlay.txt")); err != nil || string(got) != "from-content" {
		t.Fatalf("staged overlay = %q (err %v)", got, err)
	}
	if report := agent.worldReport("survival-0"); report.restoredSnapshot != "snap-1" || report.freshWorld {
		t.Fatalf("world report = %+v", report)
	}
}
