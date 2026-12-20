package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
)

func TestWorldSnapshotAndRestoreCLI(t *testing.T) {
	resources, server := resetFixture(t)
	createDrainWorkload(t, resources, "survival", 1)
	createRunningAllocation(t, resources, "survival-0", "survival", "node-01")
	dir := t.TempDir()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	poll := func(check func()) {
		go func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(25 * time.Millisecond):
					check()
				}
			}
		}()
	}

	snapshotWatcherDone := make(chan struct{})
	poll(func() {
		select {
		case <-snapshotWatcherDone:
			return
		default:
		}
		snapshot, err := resources.Get(t.Context(), v1.KindAllocation, "survival-0")
		if err != nil {
			return
		}
		if !snapshot.Object.(*v1.Allocation).Spec.Stop {
			return
		}
		worldSnapshot := &v1.WorldSnapshot{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorldSnapshot}}
		worldSnapshot.ObjectMeta.Name = "survival-0-snap"
		worldSnapshot.Spec = v1.WorldSnapshotSpec{
			WorkloadName: "survival",
			Ordinal:      0,
			SHA256:       strings.Repeat("a", 64),
			SizeBytes:    4,
			Format:       "tar",
			Reason:       "stop",
		}
		if _, err := resources.Create(t.Context(), worldSnapshot); err == nil {
			close(snapshotWatcherDone)
		}
	})
	out, err := runCLI(t, server, dir, "world", "snapshot", "survival", "--ordinal", "0", "--timeout", "5s")
	if err != nil || !strings.Contains(out, `stored snapshot "survival-0-snap" (4 bytes) for survival-0`) {
		t.Fatalf("world snapshot: err=%v out=%s", err, out)
	}

	restoreWatcherDone := make(chan struct{})
	poll(func() {
		select {
		case <-restoreWatcherDone:
			return
		default:
		}
		snapshot, err := resources.Get(t.Context(), v1.KindWorkload, "survival")
		if err != nil {
			return
		}
		workload := snapshot.Object.(*v1.Workload)
		if workload.ObjectMeta.Annotations[v1.AnnotationRestoreSnapshot] != "survival-0-snap" {
			return
		}
		delete(workload.ObjectMeta.Annotations, v1.AnnotationRestoreSnapshot)
		delete(workload.ObjectMeta.Annotations, v1.AnnotationRestoreOrdinal)
		if _, err := resources.Update(t.Context(), workload, workload.ObjectMeta.ResourceVersion); err == nil {
			close(restoreWatcherDone)
		}
	})
	out, err = runCLI(t, server, dir, "world", "restore", "survival-0-snap", "--timeout", "5s")
	if err != nil || !strings.Contains(out, `restored snapshot "survival-0-snap" into survival-0`) {
		t.Fatalf("world restore: err=%v out=%s", err, out)
	}
}
