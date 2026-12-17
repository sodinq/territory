package etcd

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/sodinq/territory/internal/storage"
)

var _ storage.BackupStore = (*Store)(nil)

// Dump returns every record under the territory root, ordered by key.
func (s *Store) Dump(ctx context.Context) ([]storage.Record, error) {
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()
	resp, err := s.client.Get(ctx, storage.RootPrefix+"/", clientv3.WithPrefix())
	if err != nil {
		return nil, fmt.Errorf("etcd: dump: %w", err)
	}
	out := make([]storage.Record, 0, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		out = append(out, *recordFromKV(kv))
	}
	slices.SortFunc(out, func(a, b storage.Record) int { return cmp.Compare(a.Key, b.Key) })
	return out, nil
}

// PutRaw restores one record at a full key, replacing what is there. The
// revision is etcd's own: a restored record is a new write, not the old one.
func (s *Store) PutRaw(ctx context.Context, key string, data []byte) error {
	if err := storage.ValidateRawKey(key); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()
	if _, err := s.client.Put(ctx, key, string(data)); err != nil {
		return fmt.Errorf("etcd: restore %s: %w", key, err)
	}
	return nil
}

// DeleteAll removes every record under the territory root.
func (s *Store) DeleteAll(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()
	resp, err := s.client.Delete(ctx, storage.RootPrefix+"/", clientv3.WithPrefix())
	if err != nil {
		return 0, fmt.Errorf("etcd: delete all: %w", err)
	}
	return resp.Deleted, nil
}
