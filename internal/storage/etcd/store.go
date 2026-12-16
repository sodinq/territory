// Package etcd implements storage.Store on etcd: transactions for optimistic
// concurrency, prefix watches that resume from a revision, and mTLS.
package etcd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"time"

	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/sodinq/territory/internal/storage"
)

type Config struct {
	Endpoints      []string
	DialTimeout    time.Duration
	RequestTimeout time.Duration
	Username       string
	Password       string
	// TLS, when set, enables TLS or mTLS to etcd. The control plane is the
	// only component that may connect to etcd, so this is normally mTLS
	// with a client certificate issued by the cluster CA.
	TLS *TLSConfig
}

type TLSConfig struct {
	CAFile     string
	CertFile   string
	KeyFile    string
	ServerName string
	// InsecureSkipVerify disables server verification. Dev mode only.
	InsecureSkipVerify bool
}

type Store struct {
	client         *clientv3.Client
	requestTimeout time.Duration
}

var _ storage.Store = (*Store)(nil)

// The connection is lazy: New succeeds without etcd and the first operation
// reports the failure, so a control plane can start before its storage.
func New(cfg Config) (*Store, error) {
	if len(cfg.Endpoints) == 0 {
		return nil, errors.New("etcd: at least one endpoint is required")
	}
	dialTimeout := cfg.DialTimeout
	if dialTimeout == 0 {
		dialTimeout = 5 * time.Second
	}
	requestTimeout := cfg.RequestTimeout
	if requestTimeout == 0 {
		requestTimeout = 10 * time.Second
	}
	tlsConfig, err := buildTLSConfig(cfg.TLS)
	if err != nil {
		return nil, err
	}
	client, err := clientv3.New(clientv3.Config{
		Endpoints:   cfg.Endpoints,
		DialTimeout: dialTimeout,
		Username:    cfg.Username,
		Password:    cfg.Password,
		TLS:         tlsConfig,
	})
	if err != nil {
		return nil, fmt.Errorf("etcd: connect: %w", err)
	}
	return &Store{client: client, requestTimeout: requestTimeout}, nil
}

func (s *Store) Get(ctx context.Context, ref storage.Ref) (*storage.Record, error) {
	key, err := ref.Key()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()
	resp, err := s.client.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("etcd: get %s: %w", key, err)
	}
	if len(resp.Kvs) == 0 {
		return nil, storage.ErrNotFound
	}
	return recordFromKV(resp.Kvs[0]), nil
}

func (s *Store) List(ctx context.Context, list storage.ListRef) ([]*storage.Record, error) {
	prefix, err := list.Prefix()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()
	resp, err := s.client.Get(ctx, prefix, clientv3.WithPrefix(), clientv3.WithSort(clientv3.SortByKey, clientv3.SortAscend))
	if err != nil {
		return nil, fmt.Errorf("etcd: list %s: %w", prefix, err)
	}
	out := make([]*storage.Record, 0, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		if _, section, ok := storage.ParseKey(prefix, string(kv.Key)); !ok || section != list.Section {
			continue
		}
		out = append(out, recordFromKV(kv))
	}
	return out, nil
}

func (s *Store) Put(ctx context.Context, ref storage.Ref, data []byte, opts storage.PutOptions) (*storage.Record, error) {
	key, err := ref.Key()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()

	putOpts := make([]clientv3.OpOption, 0, 1)
	var leaseID clientv3.LeaseID
	if opts.TTL > 0 {
		lease, err := s.client.Grant(ctx, int64(opts.TTL.Seconds()))
		if err != nil {
			return nil, fmt.Errorf("etcd: grant lease for %s: %w", key, err)
		}
		leaseID = lease.ID
		putOpts = append(putOpts, clientv3.WithLease(leaseID))
	}
	put := clientv3.OpPut(key, string(data), putOpts...)

	var cmp clientv3.Cmp
	switch {
	case opts.CreateOnly:
		cmp = clientv3.Compare(clientv3.Version(key), "=", 0)
	case opts.ExpectRevision != 0:
		cmp = clientv3.Compare(clientv3.ModRevision(key), "=", opts.ExpectRevision)
	default:
		resp, err := s.client.Put(ctx, key, string(data), putOpts...)
		if err != nil {
			return nil, fmt.Errorf("etcd: put %s: %w", key, err)
		}
		return &storage.Record{Key: key, Data: append([]byte(nil), data...), Revision: resp.Header.Revision}, nil
	}

	txn, err := s.client.Txn(ctx).If(cmp).Then(put).Commit()
	if err != nil {
		return nil, fmt.Errorf("etcd: put %s: %w", key, err)
	}
	if !txn.Succeeded {
		if opts.CreateOnly {
			return nil, storage.ErrAlreadyExists
		}
		return nil, storage.ErrConflict
	}
	return &storage.Record{Key: key, Data: append([]byte(nil), data...), Revision: txn.Header.Revision}, nil
}

func (s *Store) Delete(ctx context.Context, ref storage.Ref, opts storage.DeleteOptions) error {
	key, err := ref.Key()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()

	if opts.ExpectRevision == 0 {
		resp, err := s.client.Delete(ctx, key)
		if err != nil {
			return fmt.Errorf("etcd: delete %s: %w", key, err)
		}
		if resp.Deleted == 0 {
			return storage.ErrNotFound
		}
		return nil
	}
	txn, err := s.client.Txn(ctx).
		If(clientv3.Compare(clientv3.ModRevision(key), "=", opts.ExpectRevision)).
		Then(clientv3.OpDelete(key)).
		Commit()
	if err != nil {
		return fmt.Errorf("etcd: delete %s: %w", key, err)
	}
	if !txn.Succeeded {
		return storage.ErrConflict
	}
	return nil
}

// CreateAll writes a batch in one etcd transaction: every key must be absent
// and every put applies, or nothing changes. The batch size is capped by the
// caller to stay under etcd's operations-per-transaction limit.
func (s *Store) CreateAll(ctx context.Context, puts []storage.TxnPut) ([]*storage.Record, error) {
	if len(puts) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()

	comparisons := make([]clientv3.Cmp, 0, len(puts))
	operations := make([]clientv3.Op, 0, len(puts))
	keys := make([]string, 0, len(puts))
	for _, put := range puts {
		key, err := put.Ref.Key()
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
		comparisons = append(comparisons, clientv3.Compare(clientv3.Version(key), "=", 0))
		operations = append(operations, clientv3.OpPut(key, string(put.Data)))
	}
	txn, err := s.client.Txn(ctx).If(comparisons...).Then(operations...).Commit()
	if err != nil {
		return nil, fmt.Errorf("etcd: create batch: %w", err)
	}
	if !txn.Succeeded {
		return nil, storage.ErrAlreadyExists
	}
	records := make([]*storage.Record, 0, len(puts))
	for i := range puts {
		records = append(records, &storage.Record{
			Key:            keys[i],
			Data:           append([]byte(nil), puts[i].Data...),
			Revision:       txn.Header.Revision,
			CreateRevision: txn.Header.Revision,
		})
	}
	return records, nil
}

func (s *Store) Watch(ctx context.Context, list storage.ListRef, afterRevision int64) (storage.Watcher, error) {
	prefix, err := list.Prefix()
	if err != nil {
		return nil, err
	}
	// WithPrevKV makes a delete event carry the document as it was: without it
	// a controller cannot tell what disappeared, and the agent would never be
	// told which allocation to stop.
	opts := []clientv3.OpOption{clientv3.WithPrefix(), clientv3.WithPrevKV()}
	if afterRevision > 0 {
		opts = append(opts, clientv3.WithRev(afterRevision+1))
	}
	watchCtx, cancel := context.WithCancel(ctx)
	w := &watcher{
		events:  make(chan storage.Event, 256),
		cancel:  cancel,
		prefix:  prefix,
		section: list.Section,
		done:    make(chan struct{}),
	}
	w.watch = s.client.Watch(watchCtx, prefix, opts...)
	go w.run()
	return w, nil
}

func (s *Store) Close() error {
	return s.client.Close()
}

// Compact discards etcd history up to revision. Watches started from an older
// revision then close, which callers treat as "re-list and watch again".
func (s *Store) Compact(ctx context.Context, revision int64) error {
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()
	if _, err := s.client.Compact(ctx, revision); err != nil {
		return fmt.Errorf("etcd: compact to %d: %w", revision, err)
	}
	return nil
}

func (s *Store) KeyCount(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()
	resp, err := s.client.Get(ctx, storage.RootPrefix, clientv3.WithPrefix(), clientv3.WithCountOnly())
	if err != nil {
		return 0, fmt.Errorf("etcd: key count: %w", err)
	}
	return resp.Count, nil
}

func recordFromKV(kv *mvccpb.KeyValue) *storage.Record {
	return &storage.Record{
		Key:            string(kv.Key),
		Data:           append([]byte(nil), kv.Value...),
		Revision:       kv.ModRevision,
		CreateRevision: kv.CreateRevision,
	}
}

type watcher struct {
	watch   clientv3.WatchChan
	events  chan storage.Event
	cancel  context.CancelFunc
	prefix  string
	section storage.Section
	done    chan struct{}
}

var _ storage.Watcher = (*watcher)(nil)

func (w *watcher) Events() <-chan storage.Event { return w.events }

func (w *watcher) Stop() {
	w.cancel()
	<-w.done
}

func (w *watcher) run() {
	defer close(w.done)
	defer close(w.events)
	for resp := range w.watch {
		if err := resp.Err(); err != nil {
			w.cancel()
			return
		}
		for _, ev := range resp.Events {
			key := string(ev.Kv.Key)
			if _, section, ok := storage.ParseKey(w.prefix, key); !ok || section != w.section {
				continue
			}
			record := &storage.Record{
				Key:            key,
				Data:           append([]byte(nil), ev.Kv.Value...),
				Revision:       ev.Kv.ModRevision,
				CreateRevision: ev.Kv.CreateRevision,
			}
			out := storage.Event{Record: record}
			switch ev.Type {
			case clientv3.EventTypePut:
				if ev.IsCreate() {
					out.Type = storage.EventAdded
				} else {
					out.Type = storage.EventModified
				}
			case clientv3.EventTypeDelete:
				out.Type = storage.EventDeleted
				out.PrevData = append([]byte(nil), ev.PrevKv.GetValue()...)
			default:
				continue
			}
			select {
			case w.events <- out:
			case <-w.done:
				return
			}
		}
	}
}

func buildTLSConfig(cfg *TLSConfig) (*tls.Config, error) {
	if cfg == nil {
		return nil, nil
	}
	out := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		ServerName:         cfg.ServerName,
		InsecureSkipVerify: cfg.InsecureSkipVerify,
	}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("etcd: read CA %s: %w", cfg.CAFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("etcd: CA %s contains no certificates", cfg.CAFile)
		}
		out.RootCAs = pool
	}
	if cfg.CertFile != "" || cfg.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("etcd: load client certificate: %w", err)
		}
		out.Certificates = []tls.Certificate{cert}
	}
	return out, nil
}
