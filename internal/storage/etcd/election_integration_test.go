//go:build etcdtest

package etcd_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sodinq/territory/internal/storage/etcd"
)

func TestIntegrationElectionHandsLeadershipOver(t *testing.T) {
	store, err := etcd.New(etcd.Config{Endpoints: []string{endpoint(t)}})
	if err != nil {
		t.Fatalf("etcd.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	electorA, err := store.NewElector()
	if err != nil {
		t.Fatalf("NewElector A: %v", err)
	}
	electorB, err := store.NewElector()
	if err != nil {
		t.Fatalf("NewElector B: %v", err)
	}

	type lead struct {
		release func()
		lost    <-chan struct{}
	}
	ctx := t.Context()
	leadA := make(chan lead, 1)
	leadB := make(chan lead, 1)
	errCh := make(chan error, 2)
	campaign := func(elector interface {
		Acquire(context.Context) (func(), <-chan struct{}, error)
	}, out chan<- lead) {
		release, lost, err := elector.Acquire(ctx)
		if err != nil {
			errCh <- err
			return
		}
		out <- lead{release: release, lost: lost}
	}
	go campaign(electorA, leadA)
	go campaign(electorB, leadB)

	var first lead
	var otherCh chan lead
	select {
	case first = <-leadA:
		otherCh = leadB
	case first = <-leadB:
		otherCh = leadA
	case err := <-errCh:
		t.Fatalf("Acquire: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("nobody became leader")
	}

	// Only one replica leads at a time.
	select {
	case <-otherCh:
		t.Fatal("two replicas held leadership at once")
	case err := <-errCh:
		t.Fatalf("Acquire (follower): %v", err)
	case <-time.After(400 * time.Millisecond):
	}

	// Resigning hands leadership to the waiting replica.
	first.release()
	var second lead
	select {
	case second = <-otherCh:
	case err := <-errCh:
		t.Fatalf("Acquire after handover: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("leadership was not handed over after the leader resigned")
	}
	if second.lost == nil {
		t.Error("new leader has no lost channel")
	}
	second.release()

	// A cancelled campaign context does not leave a leader behind.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := electorA.Acquire(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("Acquire with cancelled context = %v, want context.Canceled", err)
	}
}
