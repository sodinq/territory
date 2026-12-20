package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/agent/worldfiles"
	"github.com/sodinq/territory/internal/worlds"
)

func (a *Agent) setSessionClient(client agentv1.AgentServiceClient) {
	a.clientMu.Lock()
	a.session = client
	a.clientMu.Unlock()
}

func (a *Agent) sessionClient() agentv1.AgentServiceClient {
	a.clientMu.RLock()
	defer a.clientMu.RUnlock()
	return a.session
}

func (a *Agent) snapshotAfterStop(ctx context.Context, allocation *v1.Allocation, workDir string) error {
	if _, err := worldfiles.WorldDirs(workDir, allocation.Spec); err != nil {
		if errors.Is(err, worldfiles.ErrNoWorldDirs) {
			a.log.Info("no world data to snapshot", zap.String("allocation", allocation.ObjectMeta.Name))
			return nil
		}
		return err
	}
	client := a.sessionClient()
	if client == nil {
		return errors.New("agent: no control-plane session for world snapshot upload")
	}
	shared := a.cfg.WorldsDir != ""
	tempDir := filepath.Join(a.cfg.DataDir, "worlds-tmp")
	if shared {
		tempDir = a.cfg.WorldsDir
	}
	if err := os.MkdirAll(tempDir, 0o700); err != nil {
		return fmt.Errorf("agent: create snapshot temp directory: %w", err)
	}
	tempFile, err := os.CreateTemp(tempDir, ".snapshot-*")
	if err != nil {
		return fmt.Errorf("agent: create snapshot archive: %w", err)
	}
	tempName := tempFile.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := tempFile.Chmod(0o600); err != nil {
		_ = tempFile.Close()
		return err
	}
	hasher := sha256.New()
	counter := &byteCounter{}
	size, _, err := worldfiles.Archive(ctx, workDir, allocation.Spec, io.MultiWriter(tempFile, hasher, counter))
	if err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("agent: archive world %s: %w", allocation.ObjectMeta.Name, err)
	}
	if err := tempFile.Sync(); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("agent: sync snapshot archive: %w", err)
	}
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("agent: close snapshot archive: %w", err)
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if counter.n != size {
		return fmt.Errorf("agent: snapshot archive size mismatch: %d vs %d", counter.n, size)
	}
	header := &agentv1.WorldSnapshotHeader{
		WorkloadName: allocation.Spec.WorkloadName,
		Ordinal:      allocation.Spec.Ordinal,
		Sha256:       digest,
		SizeBytes:    size,
		Format:       "tar",
		Runtime:      allocation.Spec.Runtime,
		Reason:       "stop",
		Direct:       shared,
	}
	uploadPath := tempName
	if shared {
		blobPath := filepath.Join(a.cfg.WorldsDir, digest)
		if err := os.Rename(tempName, blobPath); err != nil {
			if _, statErr := os.Stat(blobPath); statErr != nil {
				return fmt.Errorf("agent: install shared snapshot blob: %w", err)
			}
		}
		uploadPath = blobPath
	}
	response, err := a.uploadWorldSnapshot(ctx, client, header, uploadPath, shared)
	if err != nil {
		return fmt.Errorf("agent: upload world snapshot: %w", err)
	}
	a.log.Info("world snapshot stored",
		zap.String("allocation", allocation.ObjectMeta.Name),
		zap.String("snapshot", response.GetName()),
		zap.Int64("bytes", response.GetSizeBytes()),
		zap.Bool("direct", shared),
	)
	return nil
}

func (a *Agent) uploadWorldSnapshot(ctx context.Context, client agentv1.AgentServiceClient, header *agentv1.WorldSnapshotHeader, archivePath string, shared bool) (*agentv1.PutWorldSnapshotResponse, error) {
	stream, err := client.PutWorldSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	if err := stream.Send(&agentv1.PutWorldSnapshotRequest{Header: header}); err != nil {
		return nil, err
	}
	if !shared {
		file, err := os.Open(archivePath)
		if err != nil {
			return nil, err
		}
		defer func() { _ = file.Close() }()
		buf := make([]byte, 1<<20)
		for {
			n, readErr := file.Read(buf)
			if n > 0 {
				if err := stream.Send(&agentv1.PutWorldSnapshotRequest{Chunk: buf[:n]}); err != nil {
					return nil, err
				}
			}
			if errors.Is(readErr, io.EOF) {
				break
			}
			if readErr != nil {
				return nil, readErr
			}
		}
	}
	return stream.CloseAndRecv()
}

func (a *Agent) restoreBeforePrepare(ctx context.Context, allocation *v1.Allocation, workDir string) error {
	a.setWorldReport(allocation.ObjectMeta.Name, allocationWorldReport{})
	requested := allocation.ObjectMeta.Annotations[v1.AnnotationRestoreSnapshot]
	exists, err := worldfiles.HasWorldData(workDir, allocation.Spec)
	if err != nil {
		return err
	}
	if requested == "" && exists {
		a.log.Info("world data already present; restore skipped", zap.String("allocation", allocation.ObjectMeta.Name))
		return nil
	}
	client := a.sessionClient()
	if client == nil {
		return errors.New("agent: no control-plane session to look up world snapshot")
	}
	findRequest := &agentv1.FindWorldSnapshotRequest{
		WorkloadName: allocation.Spec.WorkloadName,
		Ordinal:      allocation.Spec.Ordinal,
	}
	if requested != "" {
		findRequest.Name = requested
	}
	found, err := client.FindWorldSnapshot(ctx, findRequest)
	if err != nil {
		return fmt.Errorf("find world snapshot: %w", err)
	}
	if !found.GetFound() {
		if requested != "" {
			return fmt.Errorf("restore snapshot %q: not found", requested)
		}
		a.log.Info("no world snapshot found; starting with a fresh world", zap.String("allocation", allocation.ObjectMeta.Name))
		a.setWorldReport(allocation.ObjectMeta.Name, allocationWorldReport{freshWorld: true})
		return nil
	}
	if requested != "" && exists {
		if err := purgeWorldDirs(workDir, allocation.Spec); err != nil {
			return fmt.Errorf("remove existing world before restore: %w", err)
		}
	}
	if a.cfg.WorldsDir != "" {
		store, err := worlds.New(a.cfg.WorldsDir)
		if err != nil {
			return fmt.Errorf("open shared world store: %w", err)
		}
		if size, statErr := store.Stat(found.GetSha256()); statErr == nil && size == found.GetSizeBytes() {
			file, _, openErr := store.Open(found.GetSha256())
			if openErr != nil {
				return fmt.Errorf("open shared snapshot: %w", openErr)
			}
			restoreErr := worldfiles.Restore(ctx, workDir, allocation.Spec, file, found.GetSha256(), found.GetSizeBytes())
			_ = file.Close()
			if restoreErr != nil {
				return fmt.Errorf("restore shared snapshot %q: %w", found.GetName(), restoreErr)
			}
			a.log.Info("world restored from shared snapshot", zap.String("allocation", allocation.ObjectMeta.Name), zap.String("snapshot", found.GetName()))
			a.setWorldReport(allocation.ObjectMeta.Name, allocationWorldReport{restoredSnapshot: found.GetName(), restoredSnapshotSource: found.GetSourceNode()})
			return nil
		}
	}
	stream, err := client.GetWorldSnapshot(ctx, &agentv1.GetWorldSnapshotRequest{Name: found.GetName()})
	if err != nil {
		return fmt.Errorf("download world snapshot %q: %w", found.GetName(), err)
	}
	reader := &snapshotDownloadReader{stream: stream}
	if err := worldfiles.Restore(ctx, workDir, allocation.Spec, reader, found.GetSha256(), found.GetSizeBytes()); err != nil {
		return fmt.Errorf("restore snapshot %q: %w", found.GetName(), err)
	}
	a.log.Info("world restored from snapshot", zap.String("allocation", allocation.ObjectMeta.Name), zap.String("snapshot", found.GetName()))
	a.setWorldReport(allocation.ObjectMeta.Name, allocationWorldReport{restoredSnapshot: found.GetName(), restoredSnapshotSource: found.GetSourceNode()})
	return nil
}

type snapshotDownloadReader struct {
	stream  agentv1.AgentService_GetWorldSnapshotClient
	pending []byte
	done    bool
}

func (r *snapshotDownloadReader) Read(p []byte) (int, error) {
	for len(r.pending) == 0 {
		if r.done {
			return 0, io.EOF
		}
		chunk, err := r.stream.Recv()
		if errors.Is(err, io.EOF) {
			r.done = true
			return 0, io.EOF
		}
		if err != nil {
			if status.Code(err) != codes.Unknown {
				return 0, err
			}
			return 0, err
		}
		r.pending = chunk.GetChunk()
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

type byteCounter struct{ n int64 }

func (c *byteCounter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}

func purgeWorldDirs(workDir string, spec v1.AllocationSpec) error {
	dirs, err := worldfiles.WorldDirs(workDir, spec)
	if err != nil {
		if errors.Is(err, worldfiles.ErrNoWorldDirs) {
			return nil
		}
		return err
	}
	for _, dir := range dirs {
		if err := os.RemoveAll(filepath.Join(workDir, dir)); err != nil {
			return err
		}
	}
	return nil
}

func (a *Agent) setWorldReport(allocationName string, report allocationWorldReport) {
	a.worldMu.Lock()
	defer a.worldMu.Unlock()
	if a.worldReports == nil {
		a.worldReports = map[string]allocationWorldReport{}
	}
	a.worldReports[allocationName] = report
}

func (a *Agent) worldReport(allocationName string) allocationWorldReport {
	a.worldMu.Lock()
	defer a.worldMu.Unlock()
	return a.worldReports[allocationName]
}
