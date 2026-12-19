package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/resource"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func uploadSnapshot(t *testing.T, client agentv1.AgentServiceClient, messages []*agentv1.PutWorldSnapshotRequest) (*agentv1.PutWorldSnapshotResponse, error) {
	t.Helper()
	stream, err := client.PutWorldSnapshot(t.Context())
	if err != nil {
		return nil, err
	}
	for _, message := range messages {
		if err := stream.Send(message); err != nil {
			return nil, err
		}
	}
	return stream.CloseAndRecv()
}

func TestUploadAndDownloadWorldSnapshot(t *testing.T) {
	f := newSessionFixture(t)
	client := f.dial(t, "node-01")
	data := bytes.Repeat([]byte("world-data-"), 32)
	digest := sha256Hex(data)
	header := &agentv1.WorldSnapshotHeader{
		WorkloadName: "survival",
		Ordinal:      0,
		Sha256:       digest,
		SizeBytes:    int64(len(data)),
		Format:       "tar.gz",
		Runtime:      "minecraft.paper",
		Reason:       "manual",
	}
	response, err := uploadSnapshot(t, client, []*agentv1.PutWorldSnapshotRequest{
		{Header: header, Chunk: data[:17]},
		{Chunk: data[17:100]},
		{Chunk: data[100:]},
	})
	if err != nil {
		t.Fatalf("PutWorldSnapshot: %v", err)
	}
	if response.GetName() == "" || response.GetSha256() != digest || response.GetSizeBytes() != int64(len(data)) || response.GetDeduplicated() {
		t.Fatalf("response = %+v", response)
	}
	if err := v1.ValidateName(response.GetName()); err != nil {
		t.Fatalf("snapshot name %q invalid: %v", response.GetName(), err)
	}
	snapshot, err := f.client.Get(t.Context(), v1.KindWorldSnapshot, response.GetName())
	if err != nil {
		t.Fatalf("get WorldSnapshot: %v", err)
	}
	object := snapshot.Object.(*v1.WorldSnapshot)
	if object.Spec.WorkloadName != "survival" || object.Spec.Ordinal != 0 || object.Spec.SHA256 != digest ||
		object.Spec.SizeBytes != int64(len(data)) || object.Spec.Format != "tar.gz" || object.Spec.SourceNode != "node-01" ||
		object.Spec.Runtime != "minecraft.paper" || object.Spec.Reason != "manual" {
		t.Fatalf("snapshot spec = %+v", object.Spec)
	}

	stream, err := client.GetWorldSnapshot(t.Context(), &agentv1.GetWorldSnapshotRequest{Name: response.GetName()})
	if err != nil {
		t.Fatalf("GetWorldSnapshot: %v", err)
	}
	var downloaded []byte
	for {
		chunk, recvErr := stream.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			t.Fatalf("Recv: %v", recvErr)
		}
		downloaded = append(downloaded, chunk.GetChunk()...)
	}
	if !bytes.Equal(downloaded, data) {
		t.Fatalf("downloaded %d bytes, want %d matching upload", len(downloaded), len(data))
	}

	second, err := uploadSnapshot(t, client, []*agentv1.PutWorldSnapshotRequest{
		{Header: &agentv1.WorldSnapshotHeader{WorkloadName: "survival", Ordinal: 1, Sha256: digest, SizeBytes: int64(len(data))}},
		{Chunk: data},
	})
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	if !second.GetDeduplicated() || second.GetName() == response.GetName() {
		t.Fatalf("second upload = %+v", second)
	}
	if second.GetName() == "" {
		t.Fatal("second snapshot has no name")
	}
	entries, err := os.ReadDir(f.worlds.Dir())
	if err != nil {
		t.Fatalf("ReadDir world store: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("deduplicated upload stored %d blobs, want 1", len(entries))
	}
	if _, err := f.client.Get(t.Context(), v1.KindWorldSnapshot, second.GetName()); err != nil {
		t.Fatalf("second snapshot metadata: %v", err)
	}
}

func TestSnapshotUploadRejectsBadStreams(t *testing.T) {
	f := newSessionFixture(t)
	client := f.dial(t, "node-01")
	data := []byte("payload")
	digest := sha256Hex(data)
	good := func() *agentv1.WorldSnapshotHeader {
		return &agentv1.WorldSnapshotHeader{WorkloadName: "survival", Ordinal: 0, Sha256: digest, SizeBytes: int64(len(data))}
	}
	cases := []struct {
		name     string
		messages []*agentv1.PutWorldSnapshotRequest
		code     codes.Code
	}{
		{"missing header", []*agentv1.PutWorldSnapshotRequest{{Chunk: data}}, codes.InvalidArgument},
		{"header in second message",
			[]*agentv1.PutWorldSnapshotRequest{{Header: good()}, {Header: good(), Chunk: data}}, codes.InvalidArgument},
		{"wrong digest", []*agentv1.PutWorldSnapshotRequest{{Header: &agentv1.WorldSnapshotHeader{
			WorkloadName: "survival", Sha256: sha256Hex([]byte("other")), SizeBytes: int64(len(data)),
		}}, {Chunk: data}}, codes.InvalidArgument},
		{"size mismatch", []*agentv1.PutWorldSnapshotRequest{{Header: &agentv1.WorldSnapshotHeader{
			WorkloadName: "survival", Sha256: digest, SizeBytes: int64(len(data) + 3),
		}}, {Chunk: data}}, codes.InvalidArgument},
		{"short data", []*agentv1.PutWorldSnapshotRequest{{Header: good()}, {Chunk: data[:2]}}, codes.InvalidArgument},
		{"invalid workload name", []*agentv1.PutWorldSnapshotRequest{{Header: &agentv1.WorldSnapshotHeader{
			WorkloadName: "Bad_Name", Sha256: digest, SizeBytes: int64(len(data)),
		}}, {Chunk: data}}, codes.InvalidArgument},
		{"invalid digest", []*agentv1.PutWorldSnapshotRequest{{Header: &agentv1.WorldSnapshotHeader{
			WorkloadName: "survival", Sha256: "abc", SizeBytes: int64(len(data)),
		}}, {Chunk: data}}, codes.InvalidArgument},
		{"no messages", nil, codes.InvalidArgument},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := uploadSnapshot(t, client, tc.messages)
			if status.Code(err) != tc.code {
				t.Fatalf("error = %v, want code %s", err, tc.code)
			}
		})
	}
	snapshots, err := f.client.List(t.Context(), v1.KindWorldSnapshot, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list snapshots: %v", err)
	}
	if len(snapshots) != 0 {
		t.Fatalf("rejected uploads created %d snapshots", len(snapshots))
	}
	entries, err := os.ReadDir(f.worlds.Dir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("rejected uploads left %d blobs", len(entries))
	}
}

func TestDownloadSnapshotErrors(t *testing.T) {
	f := newSessionFixture(t)
	client := f.dial(t, "node-01")

	stream, err := client.GetWorldSnapshot(t.Context(), &agentv1.GetWorldSnapshotRequest{Name: "missing"})
	if err == nil {
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.NotFound {
		t.Fatalf("unknown snapshot error = %v, want NotFound", err)
	}

	snapshot := &v1.WorldSnapshot{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorldSnapshot}}
	snapshot.ObjectMeta.Name = "missing-payload"
	snapshot.Spec = v1.WorldSnapshotSpec{
		WorkloadName: "survival",
		SHA256:       sha256Hex([]byte("never-uploaded")),
		SizeBytes:    14,
	}
	if _, err := f.client.Create(t.Context(), snapshot); err != nil {
		t.Fatalf("create snapshot metadata: %v", err)
	}
	stream, err = client.GetWorldSnapshot(t.Context(), &agentv1.GetWorldSnapshotRequest{Name: "missing-payload"})
	if err == nil {
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("missing payload error = %v, want FailedPrecondition", err)
	}
}

func TestDirectSharedStoreSnapshotTransfer(t *testing.T) {
	f := newSessionFixture(t)
	client := f.dial(t, "node-01")
	data := bytes.Repeat([]byte("shared-world-"), 4096)
	digest := sha256Hex(data)
	if err := os.WriteFile(f.worlds.Dir()+"/"+digest, data, 0o600); err != nil {
		t.Fatalf("seed shared blob: %v", err)
	}
	header := &agentv1.WorldSnapshotHeader{
		WorkloadName: "survival",
		Ordinal:      0,
		Sha256:       digest,
		SizeBytes:    int64(len(data)),
		Direct:       true,
	}
	response, err := uploadSnapshot(t, client, []*agentv1.PutWorldSnapshotRequest{{Header: header}})
	if err != nil {
		t.Fatalf("direct PutWorldSnapshot: %v", err)
	}
	if !response.GetDeduplicated() || response.GetSizeBytes() != int64(len(data)) {
		t.Fatalf("direct response = %+v", response)
	}
	snapshot, err := f.client.Get(t.Context(), v1.KindWorldSnapshot, response.GetName())
	if err != nil {
		t.Fatalf("get snapshot: %v", err)
	}
	object := snapshot.Object.(*v1.WorldSnapshot)
	if object.Spec.Format != "tar" || object.Spec.SHA256 != digest {
		t.Fatalf("direct snapshot spec = %+v", object.Spec)
	}
	stream, err := client.GetWorldSnapshot(t.Context(), &agentv1.GetWorldSnapshotRequest{Name: response.GetName(), Direct: true})
	if err != nil {
		t.Fatalf("direct GetWorldSnapshot: %v", err)
	}
	if chunk, err := stream.Recv(); !errors.Is(err, io.EOF) || chunk != nil {
		t.Fatalf("direct download sent bytes: chunk=%v err=%v", chunk, err)
	}

	if _, err := uploadSnapshot(t, client, []*agentv1.PutWorldSnapshotRequest{{Header: &agentv1.WorldSnapshotHeader{
		WorkloadName: "survival", Sha256: digest, SizeBytes: int64(len(data)), Direct: true,
	}, Chunk: []byte("x")}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("direct upload with chunk error = %v, want InvalidArgument", err)
	}
	missing := sha256Hex([]byte("not-shared"))
	if _, err := uploadSnapshot(t, client, []*agentv1.PutWorldSnapshotRequest{{Header: &agentv1.WorldSnapshotHeader{
		WorkloadName: "survival", Sha256: missing, SizeBytes: 10, Direct: true,
	}}}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("direct upload missing blob error = %v, want FailedPrecondition", err)
	}
	if _, err := uploadSnapshot(t, client, []*agentv1.PutWorldSnapshotRequest{{Header: &agentv1.WorldSnapshotHeader{
		WorkloadName: "survival", Sha256: digest, SizeBytes: int64(len(data) + 1), Direct: true,
	}}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("direct upload size mismatch error = %v, want InvalidArgument", err)
	}
}

func TestSnapshotTransferExceedsFourMegabytes(t *testing.T) {
	f := newSessionFixture(t)
	client := f.dial(t, "node-01")
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<19)
	digest := sha256Hex(data)
	stream, err := client.PutWorldSnapshot(t.Context())
	if err != nil {
		t.Fatalf("PutWorldSnapshot: %v", err)
	}
	if err := stream.Send(&agentv1.PutWorldSnapshotRequest{Header: &agentv1.WorldSnapshotHeader{
		WorkloadName: "big-world",
		Ordinal:      0,
		Sha256:       digest,
		SizeBytes:    int64(len(data)),
	}}); err != nil {
		t.Fatalf("send header: %v", err)
	}
	for offset := 0; offset < len(data); offset += 1 << 20 {
		end := min(offset+(1<<20), len(data))
		if err := stream.Send(&agentv1.PutWorldSnapshotRequest{Chunk: data[offset:end]}); err != nil {
			t.Fatalf("send chunk at %d: %v", offset, err)
		}
	}
	response, err := stream.CloseAndRecv()
	if err != nil {
		t.Fatalf("upload %d bytes: %v", len(data), err)
	}
	if response.GetSizeBytes() != int64(len(data)) {
		t.Fatalf("stored size = %d, want %d", response.GetSizeBytes(), len(data))
	}
	download, err := client.GetWorldSnapshot(t.Context(), &agentv1.GetWorldSnapshotRequest{Name: response.GetName()})
	if err != nil {
		t.Fatalf("GetWorldSnapshot: %v", err)
	}
	var got []byte
	maxChunk := 0
	for {
		chunk, recvErr := download.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			t.Fatalf("recv: %v", recvErr)
		}
		if n := len(chunk.GetChunk()); n > maxChunk {
			maxChunk = n
		}
		got = append(got, chunk.GetChunk()...)
	}
	if len(got) != len(data) || sha256Hex(got) != digest {
		t.Fatalf("downloaded %d bytes digest %s, want %d bytes %s", len(got), sha256Hex(got), len(data), digest)
	}
	if maxChunk > 1<<20 {
		t.Fatalf("server sent a %d-byte chunk, want <= 1 MiB", maxChunk)
	}
}

func TestFindWorldSnapshotPicksNewestForWorkloadOrdinal(t *testing.T) {
	f := newSessionFixture(t)
	client := f.dial(t, "node-01")
	digest := sha256Hex([]byte("snapshot-data"))
	makeSnapshot := func(name string, ordinal int32) {
		snapshot := &v1.WorldSnapshot{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorldSnapshot}}
		snapshot.ObjectMeta.Name = name
		snapshot.Spec = v1.WorldSnapshotSpec{WorkloadName: "survival", Ordinal: ordinal, SHA256: digest, SizeBytes: 13, Format: "tar"}
		if _, err := f.client.Create(t.Context(), snapshot); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	makeSnapshot("snap-a", 0)
	makeSnapshot("snap-z", 0)
	makeSnapshot("snap-other-ordinal", 1)
	response, err := client.FindWorldSnapshot(t.Context(), &agentv1.FindWorldSnapshotRequest{WorkloadName: "survival", Ordinal: 0})
	if err != nil {
		t.Fatalf("FindWorldSnapshot: %v", err)
	}
	if !response.GetFound() || response.GetName() != "snap-z" || response.GetSha256() != digest || response.GetSizeBytes() != 13 {
		t.Fatalf("Find response = %+v, want snap-z", response)
	}
	missing, err := client.FindWorldSnapshot(t.Context(), &agentv1.FindWorldSnapshotRequest{WorkloadName: "missing", Ordinal: 0})
	if err != nil || missing.GetFound() {
		t.Fatalf("missing Find = %+v, err=%v; want not found", missing, err)
	}
	if _, err := client.FindWorldSnapshot(t.Context(), &agentv1.FindWorldSnapshotRequest{WorkloadName: "Bad Name", Ordinal: 0}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid workload error = %v, want InvalidArgument", err)
	}
}
