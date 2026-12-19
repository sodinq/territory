package election

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"
)

type Elector interface {
	// Acquire blocks until this replica leads.
	Acquire(ctx context.Context) (release func(), lost <-chan struct{}, err error)
}

// A store without it is single-replica, so the server uses Single.
type Provider interface {
	NewElector() (Elector, error)
}

type Options struct {
	Logger *zap.Logger
	// RetryDelay is how long to wait after a failed campaign; 2s when zero.
	RetryDelay time.Duration
}

// Drive campaigns until ctx ends.
func Drive(ctx context.Context, elector Elector, opts Options, onLead func(term context.Context)) error {
	if elector == nil {
		return errors.New("election: an elector is required")
	}
	if onLead == nil {
		return errors.New("election: onLead is required")
	}
	log := opts.Logger
	if log == nil {
		log = zap.NewNop()
	}
	retry := opts.RetryDelay
	if retry <= 0 {
		retry = 2 * time.Second
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		release, lost, err := elector.Acquire(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			log.Warn("leader election failed; retrying", zap.Error(err), zap.Duration("retryIn", retry))
			if !Sleep(ctx, retry) {
				return nil
			}
			continue
		}
		log.Info("acquired leadership")
		termCtx, cancel := context.WithCancel(ctx)
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			select {
			case <-lost:
				cancel()
			case <-termCtx.Done():
			}
		}()
		onLead(termCtx)
		cancel()
		<-watched
		release()
		if ctx.Err() != nil {
			return nil
		}
		log.Info("leadership ended; campaigning again")
	}
}

// Sleep waits for delay or until ctx ends, reporting whether the delay elapsed.
func Sleep(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

type Single struct{}

var _ Elector = Single{}

func (Single) Acquire(ctx context.Context) (func(), <-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return func() {}, make(chan struct{}), nil
}
