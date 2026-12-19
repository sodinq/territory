package controller

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/worlds"
)

type WorldSnapshotPruner struct {
	Resources *resource.Client
	Worlds    *worlds.Store
	Keep      int
	Logger    *zap.Logger
}

func NewWorldSnapshotPruner(resources *resource.Client, store *worlds.Store, keep int, logger *zap.Logger) *WorldSnapshotPruner {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &WorldSnapshotPruner{Resources: resources, Worlds: store, Keep: keep, Logger: logger}
}

func (p *WorldSnapshotPruner) Name() string { return "world-snapshots" }

func (p *WorldSnapshotPruner) Watches() []Watch {
	return []Watch{{Kind: v1.KindWorldSnapshot, Section: storage.SectionObject}}
}

func (p *WorldSnapshotPruner) Reconcile(ctx context.Context, _ Request) (Result, error) {
	if p.Keep <= 0 {
		return Result{}, nil
	}
	snapshots, err := p.Resources.List(ctx, v1.KindWorldSnapshot, resource.ListOptions{})
	if err != nil {
		return Result{}, err
	}
	groups := map[string][]*v1.WorldSnapshot{}
	for _, snapshot := range snapshots {
		object, ok := snapshot.Object.(*v1.WorldSnapshot)
		if !ok {
			continue
		}
		key := fmt.Sprintf("%s/%d", object.Spec.WorkloadName, object.Spec.Ordinal)
		groups[key] = append(groups[key], object)
	}
	deletedHashes := map[string]bool{}
	deleted := 0
	for _, group := range groups {
		if len(group) <= p.Keep {
			continue
		}
		sort.SliceStable(group, func(i, j int) bool { return newerWorldSnapshot(group[i], group[j]) })
		for _, object := range group[p.Keep:] {
			if err := p.Resources.Delete(ctx, v1.KindWorldSnapshot, object.ObjectMeta.Name, 0); err != nil && !errors.Is(err, storage.ErrNotFound) {
				return Result{}, err
			}
			deletedHashes[object.Spec.SHA256] = true
			deleted++
		}
	}
	if deleted == 0 {
		return Result{}, nil
	}
	if p.Worlds != nil && len(deletedHashes) > 0 {
		remaining, err := p.Resources.List(ctx, v1.KindWorldSnapshot, resource.ListOptions{})
		if err != nil {
			return Result{}, err
		}
		referenced := map[string]bool{}
		for _, snapshot := range remaining {
			if object, ok := snapshot.Object.(*v1.WorldSnapshot); ok {
				referenced[object.Spec.SHA256] = true
			}
		}
		for hash := range deletedHashes {
			if referenced[hash] {
				continue
			}
			if err := p.Worlds.Delete(hash); err != nil {
				p.Logger.Warn("delete unreferenced world blob", zap.String("sha256", hash), zap.Error(err))
			}
		}
	}
	p.Logger.Info("pruned world snapshots", zap.Int("removed", deleted), zap.Int("keep", p.Keep))
	return Result{}, nil
}

func newerWorldSnapshot(candidate, current *v1.WorldSnapshot) bool {
	candidateTime := candidate.ObjectMeta.CreationTimestamp
	currentTime := current.ObjectMeta.CreationTimestamp
	if candidateTime != nil && currentTime != nil && !candidateTime.Time.Equal(currentTime.Time) {
		return candidateTime.Time.After(currentTime.Time)
	}
	return candidate.ObjectMeta.Name > current.ObjectMeta.Name
}

var _ = time.Unix
