package agentsession

import (
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func TestLogStoreTail(t *testing.T) {
	store := newLogStore()
	store.Append("survival-0", []byte("line one\nline two\n"))
	store.Append("survival-0", []byte("line three\n"))

	if got := string(store.Tail("survival-0", 2)); got != "line two\nline three\n" {
		t.Errorf("tail 2 = %q, want the last two lines", got)
	}
	if got := string(store.Tail("survival-0", 0)); got != "line one\nline two\nline three\n" {
		t.Errorf("tail 0 = %q, want the whole buffer", got)
	}
	if got := store.Tail("missing", 10); got != nil {
		t.Errorf("tail of an unknown allocation = %q, want nil", got)
	}
}

func TestLogStoreKeepsBufferBounded(t *testing.T) {
	store := newLogStore()
	line := strings.Repeat("x", 1024) + "\n"
	for range (maxLogBytes / len(line)) + 50 {
		store.Append("survival-0", []byte(line))
	}
	tail := store.Tail("survival-0", 0)
	if len(tail) > maxLogBytes {
		t.Fatalf("buffer grew to %d bytes, cap is %d", len(tail), maxLogBytes)
	}
	if !strings.HasSuffix(string(tail), "\n") {
		t.Errorf("trimmed buffer does not end on a line boundary: %q", tail[len(tail)-10:])
	}
}

func TestLogStoreFollowReceivesChunks(t *testing.T) {
	store := newLogStore()
	chunks, stop := store.Follow("survival-0")
	defer stop()

	store.Append("survival-0", []byte("first\n"))
	select {
	case got := <-chunks:
		if string(got) != "first\n" {
			t.Errorf("chunk = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("no chunk delivered to the follower")
	}

	stop()
	if _, open := <-chunks; open {
		t.Error("follower channel still open after stop")
	}
}

func TestLogStoreDropsSlowFollower(t *testing.T) {
	store := newLogStore()
	chunks, stop := store.Follow("survival-0")
	defer stop()

	for range followerBuffer + 10 {
		store.Append("survival-0", []byte("x\n"))
	}
	// The channel is closed once the follower falls too far behind; draining
	// must terminate instead of blocking.
	deadline := time.After(time.Second)
drain:
	for {
		select {
		case _, ok := <-chunks:
			if !ok {
				break drain
			}
		case <-deadline:
			t.Fatal("slow follower was not dropped")
		}
	}
}

// The service owns the log buffer the HTTP endpoint reads.
func TestServiceOwnsLogStore(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	service, err := New(Options{Resources: resource.NewClient(store)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if service.Logs() == nil {
		t.Fatal("service has no log store")
	}
	service.Logs().Append("survival-0", []byte("hello\n"))
	if !strings.Contains(string(service.Logs().Tail("survival-0", 5)), "hello") {
		t.Error("service log store lost the chunk")
	}
}
