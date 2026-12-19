package etcd

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/sodinq/territory/internal/election"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"
)

const (
	electionKey = "/territory/election/control-plane"
	electionTTL = 15
)

func (s *Store) NewElector() (election.Elector, error) {
	if s.client == nil {
		return nil, fmt.Errorf("etcd: store is not connected")
	}
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		hostname = "control-plane"
	}
	identity := fmt.Sprintf("%s-%d-%d", hostname, os.Getpid(), time.Now().UnixNano())
	return &sessionElector{client: s.client, identity: identity}, nil
}

var _ election.Provider = (*Store)(nil)

type sessionElector struct {
	client   *clientv3.Client
	identity string
}

func (e *sessionElector) Acquire(ctx context.Context) (func(), <-chan struct{}, error) {
	session, err := concurrency.NewSession(e.client, concurrency.WithTTL(electionTTL), concurrency.WithContext(ctx))
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("etcd election: open session: %w", err)
	}
	campaign := concurrency.NewElection(session, electionKey)
	if err := campaign.Campaign(ctx, e.identity); err != nil {
		_ = session.Close()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("etcd election: campaign: %w", err)
	}
	lost := make(chan struct{})
	go func() {
		<-session.Done()
		close(lost)
	}()
	var once sync.Once
	release := func() {
		once.Do(func() {
			resignCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = campaign.Resign(resignCtx)
			_ = session.Close()
		})
	}
	return release, lost, nil
}
