package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/audit"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/worlds"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const snapshotChunkBytes = 1 << 20

func (s *Service) PutWorldSnapshot(stream agentv1.AgentService_PutWorldSnapshotServer) error {
	sourceNode, err := identityNodeName(stream.Context())
	if err != nil {
		return err
	}
	if s.opts.Worlds == nil {
		return status.Error(codes.Unavailable, "this control plane has no world store configured")
	}
	first, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return status.Error(codes.InvalidArgument, "snapshot upload is empty: send a header first")
	}
	if err != nil {
		return err
	}
	header := first.GetHeader()
	if header == nil {
		return status.Error(codes.InvalidArgument, "first snapshot message must carry the header")
	}
	format := header.GetFormat()
	if format == "" {
		format = "tar"
	}
	snapshot := &v1.WorldSnapshot{
		TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorldSnapshot},
		Spec: v1.WorldSnapshotSpec{
			WorkloadName: header.GetWorkloadName(),
			Ordinal:      header.GetOrdinal(),
			SHA256:       header.GetSha256(),
			SizeBytes:    header.GetSizeBytes(),
			Format:       format,
			SourceNode:   sourceNode,
			Runtime:      header.GetRuntime(),
			Reason:       header.GetReason(),
		},
	}
	snapshot.ObjectMeta.Name = s.snapshotName(header.GetWorkloadName(), header.GetOrdinal())
	if err := snapshot.Validate(); err != nil {
		return status.Errorf(codes.InvalidArgument, "snapshot header: %v", err)
	}
	var deduplicated bool
	if header.GetDirect() {
		if len(first.GetChunk()) > 0 {
			return status.Error(codes.InvalidArgument, "direct snapshot upload must not carry data chunks")
		}
		size, err := s.opts.Worlds.Stat(header.GetSha256())
		if errors.Is(err, worlds.ErrNotFound) {
			return status.Errorf(codes.FailedPrecondition, "snapshot payload %s is not present in the shared world store", header.GetSha256())
		}
		if err != nil {
			return status.Errorf(codes.Internal, "check shared snapshot payload: %v", err)
		}
		if size != header.GetSizeBytes() {
			return status.Errorf(codes.InvalidArgument, "shared snapshot payload is %d bytes, header declares %d", size, header.GetSizeBytes())
		}
		deduplicated = true
	} else {
		upload := &snapshotUploadReader{stream: stream, pending: first.GetChunk()}
		var err error
		deduplicated, err = s.opts.Worlds.Put(stream.Context(), header.GetSha256(), header.GetSizeBytes(), upload)
		if err != nil {
			if st, ok := status.FromError(err); ok && st.Code() != codes.Unknown {
				return st.Err()
			}
			if errors.Is(err, worlds.ErrDigest) || errors.Is(err, worlds.ErrSize) {
				return status.Errorf(codes.InvalidArgument, "snapshot upload rejected: %v", err)
			}
			if stream.Context().Err() != nil {
				return status.FromContextError(stream.Context().Err()).Err()
			}
			return status.Errorf(codes.Internal, "store snapshot: %v", err)
		}
	}
	if _, err := s.opts.Resources.Create(stream.Context(), snapshot); err != nil {
		return status.Errorf(codes.Internal, "record snapshot metadata: %v", err)
	}
	if s.opts.Audit != nil {
		s.opts.Audit.Record(audit.NewRecord(s.opts.Now(), "system:node:"+sourceNode, "snapshot",
			v1.KindWorldSnapshot, snapshot.ObjectMeta.Name, 200, sourceNode, "", header.GetReason()))
	}
	s.log.Info("world snapshot stored", zap.String("snapshot", snapshot.ObjectMeta.Name), zap.String("node", sourceNode),
		zap.Int64("bytes", header.GetSizeBytes()), zap.String("sha256", header.GetSha256()))
	return stream.SendAndClose(&agentv1.PutWorldSnapshotResponse{
		Name:         snapshot.ObjectMeta.Name,
		Sha256:       header.GetSha256(),
		SizeBytes:    header.GetSizeBytes(),
		Deduplicated: deduplicated,
	})
}

func (s *Service) GetWorldSnapshot(request *agentv1.GetWorldSnapshotRequest, stream agentv1.AgentService_GetWorldSnapshotServer) error {
	if _, err := identityNodeName(stream.Context()); err != nil {
		return err
	}
	if s.opts.Worlds == nil {
		return status.Error(codes.Unavailable, "this control plane has no world store configured")
	}
	name := request.GetName()
	if err := v1.ValidateName(name); err != nil {
		return status.Errorf(codes.InvalidArgument, "snapshot name: %v", err)
	}
	snapshot, err := s.opts.Resources.Get(stream.Context(), v1.KindWorldSnapshot, name)
	if errors.Is(err, storage.ErrNotFound) {
		return status.Errorf(codes.NotFound, "world snapshot %q not found", name)
	}
	if err != nil {
		return status.Errorf(codes.Internal, "read world snapshot: %v", err)
	}
	object, ok := snapshot.Object.(*v1.WorldSnapshot)
	if !ok {
		return status.Errorf(codes.Internal, "stored %q is not a WorldSnapshot", name)
	}
	if request.GetDirect() {
		size, err := s.opts.Worlds.Stat(object.Spec.SHA256)
		if errors.Is(err, worlds.ErrNotFound) {
			return status.Errorf(codes.FailedPrecondition, "world snapshot %q payload is missing from the world store", name)
		}
		if err != nil {
			return status.Errorf(codes.Internal, "check snapshot payload: %v", err)
		}
		if size != object.Spec.SizeBytes {
			return status.Errorf(codes.FailedPrecondition, "world snapshot %q payload is %d bytes, metadata says %d", name, size, object.Spec.SizeBytes)
		}
		return nil
	}
	reader, _, err := s.opts.Worlds.Open(object.Spec.SHA256)
	if errors.Is(err, worlds.ErrNotFound) {
		return status.Errorf(codes.FailedPrecondition, "world snapshot %q payload is missing from the world store", name)
	}
	if err != nil {
		return status.Errorf(codes.Internal, "open snapshot payload: %v", err)
	}
	defer func() { _ = reader.Close() }()
	buf := make([]byte, snapshotChunkBytes)
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if sendErr := stream.Send(&agentv1.GetWorldSnapshotChunk{Chunk: buf[:n]}); sendErr != nil {
				return sendErr
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return status.Errorf(codes.Internal, "read snapshot payload: %v", readErr)
		}
	}
}

func (s *Service) snapshotName(workloadName string, ordinal int32) string {
	prefix := workloadName
	if len(prefix) > 160 {
		prefix = strings.TrimRight(prefix[:160], "-.")
	}
	var buf [2]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("%s-%d-%019d-%s", prefix, ordinal, s.opts.Now().UnixNano(), hex.EncodeToString(buf[:]))
}

type snapshotUploadReader struct {
	stream  agentv1.AgentService_PutWorldSnapshotServer
	pending []byte
	done    bool
}

func (r *snapshotUploadReader) Read(p []byte) (int, error) {
	for len(r.pending) == 0 {
		if r.done {
			return 0, io.EOF
		}
		message, err := r.stream.Recv()
		if errors.Is(err, io.EOF) {
			r.done = true
			return 0, io.EOF
		}
		if err != nil {
			return 0, err
		}
		if message.GetHeader() != nil {
			return 0, status.Error(codes.InvalidArgument, "snapshot header is only allowed in the first message")
		}
		r.pending = message.GetChunk()
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

func zapString(key, value string) zap.Field      { return zap.String(key, value) }
func zapInt64(key string, value int64) zap.Field { return zap.Int64(key, value) }

func (s *Service) FindWorldSnapshot(ctx context.Context, request *agentv1.FindWorldSnapshotRequest) (*agentv1.FindWorldSnapshotResponse, error) {
	if _, err := identityNodeName(ctx); err != nil {
		return nil, err
	}
	if name := request.GetName(); name != "" {
		if err := v1.ValidateName(name); err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "name: %v", err)
		}
		snapshot, err := s.opts.Resources.Get(ctx, v1.KindWorldSnapshot, name)
		if errors.Is(err, storage.ErrNotFound) {
			return &agentv1.FindWorldSnapshotResponse{Found: false}, nil
		}
		if err != nil {
			return nil, status.Errorf(codes.Internal, "get world snapshot: %v", err)
		}
		object, ok := snapshot.Object.(*v1.WorldSnapshot)
		if !ok {
			return nil, status.Error(codes.Internal, "world snapshot has unexpected type")
		}
		return &agentv1.FindWorldSnapshotResponse{
			Found: true, Name: object.ObjectMeta.Name, Sha256: object.Spec.SHA256,
			SizeBytes: object.Spec.SizeBytes, Format: object.Spec.Format, SourceNode: object.Spec.SourceNode,
		}, nil
	}
	if err := v1.ValidateName(request.GetWorkloadName()); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "workload_name: %v", err)
	}
	if request.GetOrdinal() < 0 {
		return nil, status.Error(codes.InvalidArgument, "ordinal must be >= 0")
	}
	snapshots, err := s.opts.Resources.List(ctx, v1.KindWorldSnapshot, resource.ListOptions{})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list world snapshots: %v", err)
	}
	var best *v1.WorldSnapshot
	for _, snapshot := range snapshots {
		object, ok := snapshot.Object.(*v1.WorldSnapshot)
		if !ok || object.Spec.WorkloadName != request.GetWorkloadName() || object.Spec.Ordinal != request.GetOrdinal() {
			continue
		}
		if best == nil || newerSnapshot(object, best) {
			best = object
		}
	}
	if best == nil {
		return &agentv1.FindWorldSnapshotResponse{Found: false}, nil
	}
	return &agentv1.FindWorldSnapshotResponse{
		Found:      true,
		Name:       best.ObjectMeta.Name,
		Sha256:     best.Spec.SHA256,
		SizeBytes:  best.Spec.SizeBytes,
		Format:     best.Spec.Format,
		SourceNode: best.Spec.SourceNode,
	}, nil
}

func newerSnapshot(candidate, current *v1.WorldSnapshot) bool {
	candidateTime := candidate.ObjectMeta.CreationTimestamp
	currentTime := current.ObjectMeta.CreationTimestamp
	if candidateTime != nil && currentTime != nil && !candidateTime.Time.Equal(currentTime.Time) {
		return candidateTime.Time.After(currentTime.Time)
	}
	return candidate.ObjectMeta.Name > current.ObjectMeta.Name
}
