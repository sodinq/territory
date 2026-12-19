package controller

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// AuditPruner deletes AuditRecords older than the cluster's retention window.
// It runs on each new audit record so the trail stays bounded without a
// separate timer; Retention <= 0 disables pruning.
type AuditPruner struct {
	Resources *resource.Client
	Retention time.Duration
	Now       func() time.Time
	Logger    *zap.Logger
}

func NewAuditPruner(resources *resource.Client, retention time.Duration, logger *zap.Logger) *AuditPruner {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &AuditPruner{Resources: resources, Retention: retention, Logger: logger}
}

func (p *AuditPruner) Name() string { return "audit-retention" }

func (p *AuditPruner) Watches() []Watch {
	return []Watch{{Kind: v1.KindAuditRecord, Section: storage.SectionObject}}
}

func (p *AuditPruner) Reconcile(ctx context.Context, _ Request) (Result, error) {
	if p.Retention <= 0 {
		return Result{}, nil
	}
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	cutoff := now.Add(-p.Retention)
	snapshots, err := p.Resources.List(ctx, v1.KindAuditRecord, resource.ListOptions{})
	if err != nil {
		return Result{}, err
	}
	pruned := 0
	for _, snapshot := range snapshots {
		record, ok := snapshot.Object.(*v1.AuditRecord)
		if !ok {
			continue
		}
		if !record.Spec.Time.Time.Before(cutoff) {
			continue
		}
		if err := p.Resources.Delete(ctx, v1.KindAuditRecord, snapshot.Name(), 0); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return Result{}, err
		}
		pruned++
	}
	if pruned > 0 {
		p.Logger.Info("pruned expired audit records",
			zap.Int("count", pruned),
			zap.Duration("retention", p.Retention),
		)
	}
	return Result{}, nil
}
