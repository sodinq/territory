package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/agent/worldfiles"
	"github.com/sodinq/territory/internal/worlds"
)

type restoreSnapshotClient struct {
	agentv1.AgentServiceClient
	requests []*agentv1.FindWorldSnapshotRequest
	found    *agentv1.FindWorldSnapshotResponse
}

func (c *restoreSnapshotClient) FindWorldSnapshot(_ context.Context, request *agentv1.FindWorldSnapshotRequest, _ ...grpc.CallOption) (*agentv1.FindWorldSnapshotResponse, error) {
	c.requests = append(c.requests, request)
	return c.found, nil
}

func TestRestoreBeforePrepareUsesRequestedSnapshotAndPurgesExistingWorld(t *testing.T) {
	ctx := context.Background()
	target := t.TempDir()
	worldsDir := t.TempDir()
	source := t.TempDir()
	spec := v1.AllocationSpec{WorkloadName: "survival", Ordinal: 0, Server: v1.ServerSpec{WorldName: "world"}}
	for name, body := range map[string]string{
		"world/level.dat":               "new-level",
		"world/playerdata/steve.dat":    "player-data",
		"world_nether/region/r.0.0.mca": "nether-region",
	} {
		path := filepath.Join(source, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir source: %v", err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write source: %v", err)
		}
	}
	archive := filepath.Join(t.TempDir(), "world.tar")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatalf("create archive: %v", err)
	}
	size, digest, err := worldfiles.Archive(ctx, source, spec, file)
	_ = file.Close()
	if err != nil {
		t.Fatalf("archive source world: %v", err)
	}
	store, err := worlds.New(worldsDir)
	if err != nil {
		t.Fatalf("worlds.New: %v", err)
	}
	blob, err := os.Open(archive)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	if _, err := store.Put(ctx, digest, size, blob); err != nil {
		t.Fatalf("store archive: %v", err)
	}
	_ = blob.Close()
	if err := os.MkdirAll(filepath.Join(target, "world", "region"), 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(target, "world", "level.dat"), []byte("stale-level"), 0o600); err != nil {
		t.Fatalf("write stale level: %v", err)
	}
	if err := os.WriteFile(filepath.Join(target, "world", "region", "old.mca"), []byte("stale-region"), 0o600); err != nil {
		t.Fatalf("write stale region: %v", err)
	}
	client := &restoreSnapshotClient{found: &agentv1.FindWorldSnapshotResponse{
		Found: true, Name: "snap-1", Sha256: digest, SizeBytes: size, Format: "tar", SourceNode: "node-01",
	}}
	agent := &Agent{cfg: Config{WorldsDir: worldsDir}, log: zap.NewNop()}
	agent.setSessionClient(client)
	allocation := &v1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	allocation.ObjectMeta.Annotations = map[string]string{v1.AnnotationRestoreSnapshot: "snap-1"}
	allocation.Spec = spec
	if err := agent.restoreBeforePrepare(ctx, allocation, target); err != nil {
		t.Fatalf("restoreBeforePrepare: %v", err)
	}
	if len(client.requests) != 1 || client.requests[0].GetName() != "snap-1" {
		t.Fatalf("find requests = %v, want exact name snap-1", client.requests)
	}
	report := agent.worldReport("survival-0")
	if report.restoredSnapshot != "snap-1" || report.restoredSnapshotSource != "node-01" || report.freshWorld {
		t.Fatalf("world report = %+v, want restored snap-1 from node-01", report)
	}
	if got, _ := os.ReadFile(filepath.Join(target, "world", "level.dat")); string(got) != "new-level" {
		t.Fatalf("restored level.dat = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(target, "world", "playerdata", "steve.dat")); string(got) != "player-data" {
		t.Fatalf("restored playerdata = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(target, "world_nether", "region", "r.0.0.mca")); string(got) != "nether-region" {
		t.Fatalf("restored nether region = %q", got)
	}
	if _, err := os.Stat(filepath.Join(target, "world", "region", "old.mca")); !os.IsNotExist(err) {
		t.Fatalf("stale world region still exists after restore: %v", err)
	}
}

func TestRestoreBeforePrepareRejectsMissingRequestedSnapshot(t *testing.T) {
	client := &restoreSnapshotClient{found: &agentv1.FindWorldSnapshotResponse{Found: false}}
	agent := &Agent{cfg: Config{}, log: zap.NewNop()}
	agent.setSessionClient(client)
	allocation := &v1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	allocation.ObjectMeta.Annotations = map[string]string{v1.AnnotationRestoreSnapshot: "gone-snap"}
	allocation.Spec = v1.AllocationSpec{WorkloadName: "survival", Ordinal: 0, Server: v1.ServerSpec{WorldName: "world"}}
	err := agent.restoreBeforePrepare(context.Background(), allocation, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "gone-snap") {
		t.Fatalf("restore error = %v, want missing snapshot name", err)
	}
}

func TestRestoreBeforePrepareRecordsFreshWorldWhenNoSnapshot(t *testing.T) {
	client := &restoreSnapshotClient{found: &agentv1.FindWorldSnapshotResponse{Found: false}}
	agent := &Agent{cfg: Config{}, log: zap.NewNop()}
	agent.setSessionClient(client)
	allocation := &v1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	allocation.Spec = v1.AllocationSpec{WorkloadName: "survival", Ordinal: 0, Server: v1.ServerSpec{WorldName: "world"}}
	if err := agent.restoreBeforePrepare(context.Background(), allocation, t.TempDir()); err != nil {
		t.Fatalf("restoreBeforePrepare: %v", err)
	}
	report := agent.worldReport("survival-0")
	if !report.freshWorld || report.restoredSnapshot != "" {
		t.Fatalf("world report = %+v, want fresh world", report)
	}
}
