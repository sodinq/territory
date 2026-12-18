package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJoinCheckReportsWithoutSpendingToken(t *testing.T) {
	server := dynamicServer(t)
	dir := t.TempDir()
	out, err := runCLI(t, server, dir, "token", "create", "--ttl", "1h")
	if err != nil {
		t.Fatalf("token create: %v\n%s", err, out)
	}
	token := strings.TrimSpace(out)
	dataDir := filepath.Join(dir, "node-01")
	out, err = runCLI(t, server, dir, "join", server, "--token", token, "--data-dir", dataDir, "--node-name", "node-01", "--check")
	if err != nil {
		t.Fatalf("join --check: %v\n%s", err, out)
	}
	for _, want := range []string{"ok  join token", "ok  data directory", "will be created", "ok  node name", "ok  control plane", "reachable"} {
		if !strings.Contains(out, want) {
			t.Errorf("check output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Errorf("join --check wrote the data directory: %v", err)
	}
	// Nobody joined: the token was not redeemed.
	nodes, err := runCLI(t, server, dir, "get", "nodes")
	if err != nil {
		t.Fatalf("get nodes: %v\n%s", err, nodes)
	}
	if !strings.Contains(nodes, "No nodes found") {
		t.Errorf("nodes after join --check = %q, want none", nodes)
	}
}

func TestJoinCheckReportsFailures(t *testing.T) {
	server := dynamicServer(t)
	dir := t.TempDir()
	out, err := runCLI(t, server, dir, "join", "http://127.0.0.1:1", "--data-dir", filepath.Join(dir, "n"), "--check")
	if err == nil || !strings.Contains(err.Error(), "preflight failed: 2 check(s) failed") {
		t.Fatalf("join --check error = %v, want two failed checks\n%s", err, out)
	}
	for _, want := range []string{"FAIL  join token", "FAIL  control plane", "cannot reach"} {
		if !strings.Contains(out, want) {
			t.Errorf("check output lacks %q:\n%s", want, out)
		}
	}

	out, err = runCLI(t, server, dir, "join", server, "--token", "notatoken", "--data-dir", filepath.Join(dir, "n"), "--check")
	if err == nil || !strings.Contains(err.Error(), "preflight failed: 1 check(s) failed") {
		t.Fatalf("join --check with a malformed token error = %v\n%s", err, out)
	}
	if !strings.Contains(out, "does not look like an id.secret token") {
		t.Errorf("check output lacks the token shape hint:\n%s", out)
	}
}
