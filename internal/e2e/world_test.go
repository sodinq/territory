package e2e

import (
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
)

func TestWorldListCLI(t *testing.T) {
	resources, server := resetFixture(t)
	snapshot := &v1.WorldSnapshot{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorldSnapshot}}
	snapshot.ObjectMeta.Name = "survival-0-snap"
	snapshot.Spec = v1.WorldSnapshotSpec{
		WorkloadName: "survival",
		Ordinal:      0,
		SHA256:       "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		SizeBytes:    5 * 1024 * 1024,
		Format:       "tar",
		SourceNode:   "node-01",
		Reason:       "stop",
	}
	if _, err := resources.Create(t.Context(), snapshot); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"world", "list"}, {"world", "ls"}, {"get", "worldsnapshots"}} {
		out, err := runCLI(t, server, dir, args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		for _, want := range []string{"survival-0-snap", "survival", "5MiB", "tar", "node-01", "stop"} {
			if !strings.Contains(out, want) {
				t.Errorf("%v output lacks %q:\n%s", args, want, out)
			}
		}
	}
}
