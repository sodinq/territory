package e2e

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/internal/api"
	"github.com/sodinq/territory/internal/cli"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

const (
	definitionHCL = `
resourcedefinition "proxygroups.networking.io.github.sodinq.territory" {
  group              = "networking.io.github.sodinq.territory"
  version            = "v1"
  kind               = "ProxyGroup"
  plural             = "proxygroups"
  singular           = "proxygroup"
  short_names        = ["pg"]
  scope              = "Cluster"
  status_subresource = true
  schema = {
    type                 = "object"
    required             = ["members"]
    additionalProperties = false
    properties = {
      members = { type = "array", items = { type = "string" }, minItems = 1 }
      region  = { type = "string", enum = ["eu", "us"] }
    }
  }
}
`
	proxyGroupHCL = `
proxygroup "tennismatch" {
  region  = "eu"
  members = ["alice", "bob"]
}
`
	invalidProxyGroupHCL = `
proxygroup "bad" {
  region  = "mars"
  members = ["alice"]
}
`
)

func dynamicServer(t *testing.T) string {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	server, err := api.New(api.Options{
		Addr:      "127.0.0.1:0",
		Resources: resource.NewClient(store),
		Insecure:  true,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	return httpServer.URL
}

func writeManifest(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func runCLI(t *testing.T, server, dir string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	command := cli.New(cli.Options{
		Server:   server,
		Insecure: true,
		Timeout:  10 * time.Second,
		Out:      &out,
		ErrOut:   &out,
	})
	command.SetArgs(args)
	command.SetOut(&out)
	ctx := context.Background()
	err := command.ExecuteContext(ctx)
	return out.String(), err
}

func TestDynamicKindThroughTrctl(t *testing.T) {
	server := dynamicServer(t)
	dir := t.TempDir()
	definition := writeManifest(t, dir, "resourcedefinition.hcl", definitionHCL)
	group := writeManifest(t, dir, "proxygroup.hcl", proxyGroupHCL)
	invalid := writeManifest(t, dir, "invalid.hcl", invalidProxyGroupHCL)

	out, err := runCLI(t, server, dir, "apply", "-f", definition)
	if err != nil {
		t.Fatalf("apply definition: %v\n%s", err, out)
	}
	if !strings.Contains(out, "resourcedefinitions/proxygroups.networking.io.github.sodinq.territory created") {
		t.Errorf("apply definition output = %q", out)
	}

	out, err = runCLI(t, server, dir, "get", "resourcedefinitions")
	if err != nil {
		t.Fatalf("get resourcedefinitions: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Established") || !strings.Contains(out, "ProxyGroup") {
		t.Errorf("resourcedefinitions table = %q", out)
	}

	out, err = runCLI(t, server, dir, "apply", "-f", group)
	if err != nil {
		t.Fatalf("apply proxygroup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "proxygroups/tennismatch created") {
		t.Errorf("apply proxygroup output = %q", out)
	}

	out, err = runCLI(t, server, dir, "get", "proxygroups")
	if err != nil {
		t.Fatalf("get proxygroups: %v\n%s", err, out)
	}
	if !strings.Contains(out, "NAME") || !strings.Contains(out, "tennismatch") {
		t.Errorf("proxygroups table = %q", out)
	}

	// The short name and kind name resolve too.
	out, err = runCLI(t, server, dir, "get", "pg", "tennismatch", "-o", "json")
	if err != nil {
		t.Fatalf("get pg: %v\n%s", err, out)
	}
	for _, want := range []string{`"apiVersion": "networking.io.github.sodinq.territory/v1"`, `"kind": "ProxyGroup"`, `"region": "eu"`, `"alice"`} {
		if !strings.Contains(out, want) {
			t.Errorf("json output lacks %s:\n%s", want, out)
		}
	}

	out, err = runCLI(t, server, dir, "describe", "proxygroup", "tennismatch")
	if err != nil {
		t.Fatalf("describe: %v\n%s", err, out)
	}
	for _, want := range []string{"Kind:         ProxyGroup", "Spec:", `"members"`} {
		if !strings.Contains(out, want) {
			t.Errorf("describe output lacks %q:\n%s", want, out)
		}
	}

	// Labels survive a JSON apply and are selectable.
	labelled := writeManifest(t, dir, "pvp.json", `{
  "apiVersion": "networking.io.github.sodinq.territory/v1",
  "kind": "ProxyGroup",
  "metadata": {"name": "pvp", "labels": {"app": "pvp"}},
  "spec": {"members": ["carol"]}
}`)
	if out, err := runCLI(t, server, dir, "apply", "-f", labelled); err != nil {
		t.Fatalf("apply json proxygroup: %v\n%s", err, out)
	}
	out, err = runCLI(t, server, dir, "get", "proxygroups", "-l", "app=pvp")
	if err != nil {
		t.Fatalf("get with selector: %v\n%s", err, out)
	}
	if !strings.Contains(out, "pvp") || strings.Contains(out, "tennismatch") {
		t.Errorf("labelled selection = %q", out)
	}

	// Applying again converges instead of failing on the existing object.
	out, err = runCLI(t, server, dir, "apply", "-f", group)
	if err != nil {
		t.Fatalf("re-apply proxygroup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "proxygroups/tennismatch configured") {
		t.Errorf("re-apply output = %q", out)
	}

	// A schema violation is refused with the failing field path.
	_, err = runCLI(t, server, dir, "apply", "-f", invalid)
	if err == nil {
		t.Fatal("apply accepted a spec that violates the schema")
	}
	if !strings.Contains(err.Error(), `spec.region: must be one of "eu", "us"`) {
		t.Errorf("invalid apply error = %v", err)
	}

	out, err = runCLI(t, server, dir, "get", "proxygroups", "-o", "name")
	if err != nil {
		t.Fatalf("get names: %v\n%s", err, out)
	}
	if !strings.Contains(out, "proxygroups/pvp") || !strings.Contains(out, "proxygroups/tennismatch") {
		t.Errorf("names output = %q", out)
	}

	// Deleting the definition is refused while instances exist.
	_, err = runCLI(t, server, dir, "delete", "resourcedefinition", "proxygroups.networking.io.github.sodinq.territory")
	if err == nil {
		t.Fatal("delete of a definition with instances succeeded")
	}
	if !strings.Contains(err.Error(), "2 ProxyGroup objects") {
		t.Errorf("refused delete error = %v", err)
	}

	for _, name := range []string{"tennismatch", "pvp"} {
		out, err = runCLI(t, server, dir, "delete", "proxygroup", name)
		if err != nil {
			t.Fatalf("delete %s: %v\n%s", name, err, out)
		}
	}
	out, err = runCLI(t, server, dir, "delete", "resourcedefinition", "proxygroups.networking.io.github.sodinq.territory")
	if err != nil {
		t.Fatalf("delete definition: %v\n%s", err, out)
	}

	_, err = runCLI(t, server, dir, "get", "proxygroups")
	if err == nil || !strings.Contains(err.Error(), "unknown kind") {
		t.Errorf("get after definition delete = %v, want unknown kind", err)
	}
}

func TestDynamicKindTableShowsEmptyList(t *testing.T) {
	server := dynamicServer(t)
	dir := t.TempDir()
	definition := writeManifest(t, dir, "resourcedefinition.hcl", definitionHCL)
	if _, err := runCLI(t, server, dir, "apply", "-f", definition); err != nil {
		t.Fatalf("apply definition: %v", err)
	}
	out, err := runCLI(t, server, dir, "get", "proxygroups")
	if err != nil {
		t.Fatalf("get empty list: %v\n%s", err, out)
	}
	if !strings.Contains(out, "No proxygroups found.") {
		t.Errorf("empty list output = %q", out)
	}
}
