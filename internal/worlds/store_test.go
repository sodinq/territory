package worlds

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func testStore(t *testing.T) *Store {
	t.Helper()
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return store
}

func TestStoreRoundTripAndDedupe(t *testing.T) {
	store := testStore(t)
	data := []byte("world-archive-bytes")
	digest := digestOf(data)
	dedup, err := store.Put(t.Context(), digest, int64(len(data)), bytes.NewReader(data))
	if err != nil || dedup {
		t.Fatalf("Put = dedup=%v err=%v", dedup, err)
	}
	if !store.Contains(digest) {
		t.Fatal("stored blob not found")
	}
	if size, err := store.Stat(digest); err != nil || size != int64(len(data)) {
		t.Fatalf("Stat = %d, %v; want %d", size, err, len(data))
	}
	if _, err := store.Stat(digestOf([]byte("never"))); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stat missing = %v, want ErrNotFound", err)
	}
	reader, size, err := store.Open(digest)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || int64(len(got)) != size || !bytes.Equal(got, data) {
		t.Fatalf("Open data mismatch: size=%d err=%v", size, err)
	}
	dedup, err = store.Put(t.Context(), digest, int64(len(data)), bytes.NewReader(data))
	if err != nil || !dedup {
		t.Fatalf("second Put = dedup=%v err=%v", dedup, err)
	}
	if err := store.Delete(digest); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if store.Contains(digest) {
		t.Fatal("deleted blob still present")
	}
	if err := store.Delete(digest); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
}

func TestStoreRejectsBadUploads(t *testing.T) {
	store := testStore(t)
	data := []byte("payload")
	digest := digestOf(data)
	other := digestOf([]byte("other"))
	cases := []struct {
		name   string
		digest string
		size   int64
		data   []byte
		want   error
	}{
		{"wrong digest", other, int64(len(data)), data, ErrDigest},
		{"short data", digest, int64(len(data) + 5), data, ErrSize},
		{"long data", digest, int64(len(data) - 1), data, ErrSize},
		{"zero size", digest, 0, data, ErrSize},
		{"invalid digest", strings.ToUpper(digest), int64(len(data)), data, nil},
		{"path traversal", "../" + digest, int64(len(data)), data, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.Put(t.Context(), tc.digest, tc.size, bytes.NewReader(tc.data))
			if err == nil {
				t.Fatalf("Put accepted bad upload")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if tc.want != nil && store.Contains(digest) {
				t.Fatal("failed upload left a blob behind")
			}
		})
	}
	entries, err := os.ReadDir(store.Dir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed uploads left files: %v", entries)
	}
}

func TestStoreMissingAndValidation(t *testing.T) {
	store := testStore(t)
	digest := digestOf([]byte("missing"))
	if _, _, err := store.Open(digest); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Open missing = %v, want ErrNotFound", err)
	}
	if _, err := New(" "); err == nil {
		t.Fatal("New accepted empty dir")
	}
	file := t.TempDir() + "/file"
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := New(file); err == nil {
		t.Fatal("New accepted a regular file as dir")
	}
}

func TestPutHonoursCancelledContext(t *testing.T) {
	store := testStore(t)
	data := []byte("payload")
	digest := digestOf(data)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.Put(ctx, digest, int64(len(data)), bytes.NewReader(data)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put with cancelled context = %v", err)
	}
	if store.Contains(digest) {
		t.Fatal("cancelled upload installed a blob")
	}
}
