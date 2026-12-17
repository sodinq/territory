package election

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// stubElector hands out leadership terms on demand; a test decides when the
// current term is lost by closing the channel returned from lose.
type stubElector struct {
	mu        sync.Mutex
	calls     int
	failCalls int
	released  int
	lastLost  chan struct{}
	acquired  chan struct{}
}

func newStubElector(failCalls int) *stubElector {
	return &stubElector{failCalls: failCalls, acquired: make(chan struct{}, 8)}
}

func (s *stubElector) Acquire(ctx context.Context) (func(), <-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	s.calls++
	call := s.calls
	fail := call <= s.failCalls
	s.mu.Unlock()
	if fail {
		return nil, nil, errors.New("etcd unreachable")
	}
	lost := make(chan struct{})
	s.mu.Lock()
	s.lastLost = lost
	s.mu.Unlock()
	select {
	case s.acquired <- struct{}{}:
	default:
	}
	return func() {
		s.mu.Lock()
		s.released++
		s.mu.Unlock()
	}, lost, nil
}

func (s *stubElector) lose() {
	s.mu.Lock()
	lost := s.lastLost
	s.mu.Unlock()
	if lost != nil {
		close(lost)
	}
}

func (s *stubElector) counts() (calls, released int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.released
}

func TestDriveCampaignsRetriesAndReCampaigns(t *testing.T) {
	elector := newStubElector(1) // the first campaign fails
	terms := make(chan context.Context, 4)
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		done <- Drive(ctx, elector, Options{RetryDelay: 5 * time.Millisecond}, func(term context.Context) {
			terms <- term
			<-term.Done()
		})
	}()

	// First campaign fails; the retry wins the first term.
	select {
	case term := <-terms:
		if term.Err() != nil {
			t.Fatalf("fresh term already cancelled: %v", term.Err())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no leadership term after the failed campaign")
	}
	if calls, _ := elector.counts(); calls != 2 {
		t.Errorf("Acquire calls = %d, want 2 (one failure, one win)", calls)
	}

	// Losing the lease cancels the term and drives a new campaign.
	elector.lose()
	select {
	case term := <-terms:
		if term.Err() != nil {
			t.Fatalf("second term already cancelled: %v", term.Err())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no second term after losing the lease")
	}

	// Cancelling the parent ends the current term and Drive itself.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Drive returned %v, want nil after cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Drive did not stop after cancellation")
	}
	calls, released := elector.counts()
	if calls != 3 {
		t.Errorf("Acquire calls = %d, want 3 (fail, term 1, term 2)", calls)
	}
	if released != 2 {
		t.Errorf("released = %d, want 2 (once per term)", released)
	}
}

func TestDriveCancelsTheTermOnLeaseLoss(t *testing.T) {
	elector := newStubElector(0)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	terms := make(chan context.Context, 2)
	go func() {
		_ = Drive(ctx, elector, Options{RetryDelay: 2 * time.Millisecond}, func(term context.Context) {
			terms <- term
			<-term.Done()
		})
	}()
	var term context.Context
	select {
	case term = <-terms:
	case <-time.After(5 * time.Second):
		t.Fatal("no term")
	}
	elector.lose()
	select {
	case <-term.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("term context was not cancelled when the lease was lost")
	}
	if term.Err() == nil {
		t.Error("term context reports no error after lease loss")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, released := elector.counts()
		if released >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("term was not released after lease loss (released=%d)", released)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
}
func TestDriveCancelBeforeCampaign(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	elector := newStubElector(0)
	if err := Drive(ctx, elector, Options{RetryDelay: time.Millisecond}, func(context.Context) { t.Error("onLead called after cancel") }); err != nil {
		t.Fatalf("Drive = %v, want nil", err)
	}
	if calls, _ := elector.counts(); calls != 0 {
		t.Errorf("Acquire calls = %d, want 0", calls)
	}
}

func TestDriveValidatesInputs(t *testing.T) {
	if err := Drive(t.Context(), nil, Options{}, func(context.Context) {}); err == nil {
		t.Error("Drive accepted a nil elector")
	}
	if err := Drive(t.Context(), Single{}, Options{}, nil); err == nil {
		t.Error("Drive accepted a nil onLead")
	}
	if _, _, err := (Single{}).Acquire(canceledContext(t)); err == nil {
		t.Error("Single.Acquire accepted a cancelled context")
	}
}

func canceledContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func TestSingleAlwaysLeads(t *testing.T) {
	terms := make(chan context.Context, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Drive(ctx, Single{}, Options{}, func(term context.Context) {
			terms <- term
			<-term.Done()
		})
	}()
	var term context.Context
	select {
	case term = <-terms:
	case <-time.After(5 * time.Second):
		t.Fatal("Single never led")
	}
	if term.Err() != nil {
		t.Fatal("Single term started cancelled")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Drive = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Drive did not stop")
	}
}
