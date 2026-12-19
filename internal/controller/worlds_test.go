package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/worlds"
)

func TestWorldSnapshotPrunerKeepsNewestAndDeletesUnreferencedBlobs(t *testing.T) {
	f := newFixture(t)
	worldStore, err := worlds.New(t.TempDir())
	if err != nil {
		t.Fatalf("worlds.New: %v", err)
	}
	seed := func(name string, ordinal int32, payload string) string {
		sum := sha256.Sum256([]byte(payload))
		digest := hex.EncodeToString(sum[:])
		if _, err := worldStore.Put(t.Context(), digest, int64(len(payload)), strings.NewReader(payload)); err != nil {
			t.Fatalf("put blob %s: %v", name, err)
		}
		snapshot := &v1.WorldSnapshot{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorldSnapshot}}
		snapshot.ObjectMeta.Name = name
		snapshot.Spec = v1.WorldSnapshotSpec{WorkloadName: "survival", Ordinal: ordinal, SHA256: digest, SizeBytes: int64(len(payload))}
		if _, err := f.client.Create(t.Context(), snapshot); err != nil {
			t.Fatalf("create snapshot %s: %v", name, err)
		}
		return digest
	}
	sharedOldA := seed("snap-a", 0, "shared-old")
	_ = seed("snap-b", 0, "shared-old")
	keptBlobC := seed("snap-c", 0, "kept-c")
	keptBlobD := seed("snap-d", 0, "kept-d")
	other := seed("snap-other", 1, "other-ordinal")
	pruner := NewWorldSnapshotPruner(f.client, worldStore, 2, nil)
	if _, err := pruner.Reconcile(t.Context(), Request{Kind: v1.KindWorldSnapshot}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	snapshots, err := f.client.List(t.Context(), v1.KindWorldSnapshot, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list snapshots: %v", err)
	}
	names := map[string]bool{}
	for _, snapshot := range snapshots {
		names[snapshot.Name()] = true
	}
	for _, gone := range []string{"snap-a", "snap-b"} {
		if names[gone] {
			t.Errorf("expired snapshot %s survived", gone)
		}
	}
	for _, kept := range []string{"snap-c", "snap-d", "snap-other"} {
		if !names[kept] {
			t.Errorf("snapshot %s was pruned", kept)
		}
	}
	if worldStore.Contains(sharedOldA) {
		t.Error("unreferenced shared old blob survived")
	}
	for _, digest := range []string{keptBlobC, keptBlobD, other} {
		if !worldStore.Contains(digest) {
			t.Errorf("referenced blob %s deleted", digest)
		}
	}
}
