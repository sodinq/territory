package extension

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
)

func TestLoadExample(t *testing.T) {
	path := filepath.Join("..", "..", "examples", "extension-paper.hcl")
	manifest, err := Load(path)
	if err != nil {
		t.Fatalf("Load(%s): %v", path, err)
	}
	if manifest.ID != "minecraft.paper" {
		t.Errorf("id = %q, want minecraft.paper", manifest.ID)
	}
	if manifest.Platform != "agent" {
		t.Errorf("platform = %q, want agent", manifest.Platform)
	}
	if manifest.Entrypoint != "paper-extension" {
		t.Errorf("entrypoint = %q, want paper-extension", manifest.Entrypoint)
	}
	if len(manifest.Capabilities) != 1 || manifest.Capabilities[0] != "runtime.minecraft.paper" {
		t.Errorf("capabilities = %v, want [runtime.minecraft.paper]", manifest.Capabilities)
	}
	if len(manifest.Requires) != 2 {
		t.Errorf("requires = %v, want two capabilities", manifest.Requires)
	}
}

func TestDecodeValidates(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{
			name: "empty id",
			src:  `extension "" { version = "1" entrypoint = "x" }`,
		},
		{
			name: "missing version",
			src:  `extension "a" { entrypoint = "x" }`,
		},
		{
			name: "entrypoint traversal",
			src: `extension "a" {
  version    = "1"
  entrypoint = "../x"
}`,
		},
		{
			name: "entrypoint absolute",
			src: `extension "a" {
  version    = "1"
  entrypoint = "/bin/x"
}`,
		},
		{
			name: "entrypoint reserved",
			src: `extension "a" {
  version    = "1"
  entrypoint = "extension.hcl"
}`,
		},
		{
			name: "unknown platform",
			src:  `extension "a" { version = "1" platform = "wasm" entrypoint = "x" }`,
		},
		{
			name: "unsupported host api",
			src:  `extension "a" { version = "1" entrypoint = "x" host_api = "v9" }`,
		},
		{
			name: "incomplete resource",
			src:  `extension "a" { version = "1" entrypoint = "x" resource { group = "g" kind = "K" } }`,
		},
		{
			name: "bad resource scope",
			src:  `extension "a" { version = "1" entrypoint = "x" resource { group = "g" version = "v1" kind = "K" plural = "ks" scope = "Global" } }`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeString("extension.hcl", []byte(tc.src)); err == nil {
				t.Fatal("DecodeString accepted an invalid manifest")
			}
		})
	}
}

func TestManifestCapabilityRules(t *testing.T) {
	valid := `extension "a" {
  version    = "1"
  entrypoint = "x"
  capabilities = ["runtime.minecraft.a", "controller.pool"]
  requires     = ["filesystem.workload-dirs", "resources.read"]
}`
	if _, err := DecodeString("extension.hcl", []byte(valid)); err != nil {
		t.Fatalf("valid capabilities rejected: %v", err)
	}
	tests := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "unknown grant",
			src:  "extension \"a\" {\n  version = \"1\"\n  entrypoint = \"x\"\n  requires = [\"etcd.write\"]\n}",
			want: `requires "etcd.write" is not a capability this host grants`,
		},
		{
			name: "capability without class",
			src:  "extension \"a\" {\n  version = \"1\"\n  entrypoint = \"x\"\n  capabilities = [\"minecraft.a\"]\n}",
			want: "must look like runtime.<name> or controller.<name>",
		},
		{
			name: "capability with empty name",
			src:  "extension \"a\" {\n  version = \"1\"\n  entrypoint = \"x\"\n  capabilities = [\"runtime.\"]\n}",
			want: "must look like runtime.<name> or controller.<name>",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeString("extension.hcl", []byte(tc.src))
			if err == nil {
				t.Fatal("DecodeString accepted an invalid manifest")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
			if tc.name == "unknown grant" && !strings.Contains(err.Error(), "filesystem.workload-dirs") {
				t.Errorf("error does not list the grant catalogue: %q", err)
			}
		})
	}
}

func TestRoundTripThroughAPIType(t *testing.T) {
	src := `extension "networking.proxy" {
  version    = "1.2.3"
  platform   = "control-plane"
  entrypoint = "proxy-controller"
  host_api   = "v1"

  capabilities = ["controller.proxygroup"]
  requires     = ["resources.read"]

  resource {
    group   = "networking.io.github.sodinq.territory"
    version = "v1"
    kind    = "ProxyGroup"
    plural  = "proxygroups"
    scope   = "Cluster"
  }
}`
	manifest, err := DecodeString("extension.hcl", []byte(src))
	if err != nil {
		t.Fatalf("DecodeString: %v", err)
	}
	api := manifest.ToAPI()
	if api.Platform != v1.PlatformControlPlane {
		t.Errorf("platform = %q, want ControlPlane", api.Platform)
	}
	if len(api.Resources) != 1 || api.Resources[0].Kind != "ProxyGroup" {
		t.Fatalf("resources = %+v, want one ProxyGroup", api.Resources)
	}
	if api.Resources[0].Scope != v1.ScopeCluster {
		t.Errorf("scope = %q, want Cluster", api.Resources[0].Scope)
	}
	back := FromAPI(api)
	if back.ID != manifest.ID || back.Version != manifest.Version || back.Platform != manifest.Platform {
		t.Errorf("round trip changed identity: %+v -> %+v", manifest, back)
	}
	if err := back.Validate(); err != nil {
		t.Errorf("round-tripped manifest does not validate: %v", err)
	}
}

func TestAllExampleManifestsParse(t *testing.T) {
	manifests, err := filepath.Glob(filepath.Join("..", "..", "examples", "extension-*.hcl"))
	if err != nil || len(manifests) < 2 {
		t.Fatalf("expected at least two extension examples, found %v (%v)", manifests, err)
	}
	for _, path := range manifests {
		if _, err := Load(path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}
