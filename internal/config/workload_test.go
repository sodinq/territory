package config

import (
	"path/filepath"
	"testing"

	"github.com/sodinq/territory/api/v1"
)

func TestLoadWorkloadExample(t *testing.T) {
	workloads, err := LoadWorkloads(filepath.Join("..", "..", "examples", "workload-paper.hcl"))
	if err != nil {
		t.Fatalf("LoadWorkloads: %v", err)
	}
	if len(workloads) != 1 {
		t.Fatalf("got %d workloads, want 1", len(workloads))
	}
	workload := workloads[0]
	if workload.ObjectMeta.Name != "survival" {
		t.Errorf("name = %q, want survival", workload.ObjectMeta.Name)
	}
	if workload.ObjectMeta.Labels["tier"] != "game" {
		t.Errorf("labels = %v, want tier=game", workload.ObjectMeta.Labels)
	}
	if workload.Spec.Runtime != "minecraft.paper" {
		t.Errorf("runtime = %q, want minecraft.paper (shorthand expanded)", workload.Spec.Runtime)
	}
	if workload.Spec.Server.Version != "1.21.11" || workload.Spec.Server.Port != 25565 || !workload.Spec.Server.EULA {
		t.Errorf("server = %+v", workload.Spec.Server)
	}
	if workload.Spec.Server.Properties["view-distance"] != "10" {
		t.Errorf("properties = %v", workload.Spec.Server.Properties)
	}
	if workload.Spec.Resources.CPU != "4" || workload.Spec.Resources.Memory != "8Gi" || workload.Spec.Resources.Disk != "20Gi" {
		t.Errorf("resources = %+v", workload.Spec.Resources)
	}
	if workload.Spec.Scheduling.NodeSelector["region"] != "cn" || !workload.Spec.Scheduling.Spread {
		t.Errorf("scheduling = %+v", workload.Spec.Scheduling)
	}
	if workload.Spec.Restart.Policy != v1.RestartAlways || workload.Spec.Restart.MaxBackoffSeconds != 300 {
		t.Errorf("restart = %+v", workload.Spec.Restart)
	}
	if workload.Spec.Java.Memory != "4Gi" || len(workload.Spec.Java.Flags) != 1 {
		t.Errorf("java = %+v", workload.Spec.Java)
	}
	if workload.Spec.ShutdownGraceSeconds != 30 {
		t.Errorf("shutdownGraceSeconds = %d, want 30", workload.Spec.ShutdownGraceSeconds)
	}
	requires, ok := workload.Spec.Extensions["luckperms"]
	if !ok || requires.Version != "latest" {
		t.Errorf("extensions = %+v, want luckperms@latest", workload.Spec.Extensions)
	}
	if err := workload.Validate(); err != nil {
		t.Errorf("example workload does not validate: %v", err)
	}
}

func TestWorkloadDefaults(t *testing.T) {
	workloads, err := DecodeWorkloads("test.hcl", []byte(`
workload "minimal" {
  runtime = "minecraft.paper"
  server {
    version = "1.21.11"
    eula    = true
  }
}`))
	if err != nil {
		t.Fatalf("DecodeWorkloads: %v", err)
	}
	workload := workloads[0]
	if workload.Spec.Replicas != 1 {
		t.Errorf("replicas = %d, want the default 1", workload.Spec.Replicas)
	}
	if workload.Spec.Server.Port != 0 {
		t.Errorf("port = %d, want unset (0 means the runtime default)", workload.Spec.Server.Port)
	}
}

func TestWorkloadsInOneFile(t *testing.T) {
	workloads, err := DecodeWorkloads("test.hcl", []byte(`
workload "a" {
  runtime = "minecraft.paper"
  server {
    version = "1.21.11"
    eula    = true
  }
}

workload "b" {
  runtime  = "minecraft.paper"
  replicas = 3
  server {
    version = "1.21.11"
    eula    = true
  }
}`))
	if err != nil {
		t.Fatalf("DecodeWorkloads: %v", err)
	}
	if len(workloads) != 2 {
		t.Fatalf("got %d workloads, want 2", len(workloads))
	}
	if workloads[1].Spec.Replicas != 3 {
		t.Errorf("replicas of b = %d, want 3", workloads[1].Spec.Replicas)
	}
}

func TestDecodeWorkloadErrors(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{name: "no blocks", src: `# nothing here`},
		{name: "invalid name", src: `workload "Survival" { runtime = "paper" }`},
		{name: "extension is not an object", src: `
workload "a" {
  runtime = "paper"
  server {
    version = "1.21.11"
    eula    = true
  }
  extensions { luckperms = "latest" }
}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeWorkloads("test.hcl", []byte(tc.src)); err == nil {
				t.Fatal("DecodeWorkloads accepted invalid input")
			}
		})
	}
}

func TestNormalizeRuntime(t *testing.T) {
	tests := map[string]string{
		"paper":           "minecraft.paper",
		"minecraft.paper": "minecraft.paper",
		"minecraft.forge": "minecraft.forge",
		"  vanilla  ":     "minecraft.vanilla",
		"":                "",
	}
	for input, want := range tests {
		if got := normalizeRuntime(input); got != want {
			t.Errorf("normalizeRuntime(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestWorkloadContentBlocks(t *testing.T) {
	workloads, err := DecodeWorkloads("test.hcl", []byte(`
workload "content" {
  runtime = "paper"
  server {
    version = "1.21.11"
    eula    = true
  }
  file {
    path = "server.properties"
    text = "motd=Hello\\n"
  }
  file {
    path = "config/custom.yml"
    text = "enabled: true\\n"
  }
  plugin {
    path   = "LuckPerms.jar"
    url    = "https://example.invalid/LuckPerms.jar"
    sha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }
}`))
	if err != nil {
		t.Fatalf("DecodeWorkloads: %v", err)
	}
	w := workloads[0]
	if len(w.Spec.Files) != 2 || w.Spec.Files[0].Path != "server.properties" || w.Spec.Files[1].Path != "config/custom.yml" {
		t.Errorf("files = %+v", w.Spec.Files)
	}
	if len(w.Spec.Plugins) != 1 || w.Spec.Plugins[0].Path != "LuckPerms.jar" || w.Spec.Plugins[0].URL == "" || w.Spec.Plugins[0].SHA256 == "" {
		t.Errorf("plugins = %+v", w.Spec.Plugins)
	}
	if err := w.Validate(); err != nil {
		t.Fatalf("decoded workload invalid: %v", err)
	}
	if workloads, err := LoadWorkloads(filepath.Join("..", "..", "examples", "workload-content.hcl")); err != nil || len(workloads) != 1 {
		t.Fatalf("load content example: %v (%d)", err, len(workloads))
	}
}

func TestWorkloadContentProviderBlocks(t *testing.T) {
	workloads, err := DecodeWorkloads("test.hcl", []byte(`
workload "survival" {
  runtime = "paper"
  server {
    version = "1.21.11"
    eula    = true
  }
  content "content.modrinth" {
    plugin "huskhomes" {
      version = "4.11.2-bf75bcb"
    }
    mod "fabric-api" {
      version = "0.100.0+1.21.11"
    }
  }
  content "content.curseforge" {
    plugin "other-plugin" {
      version = "2.0.0"
    }
  }
}`))
	if err != nil {
		t.Fatalf("DecodeWorkloads: %v", err)
	}
	w := workloads[0]
	if len(w.Spec.Content) != 3 {
		t.Fatalf("content = %+v", w.Spec.Content)
	}
	if w.Spec.Content[0].Provider != "content.modrinth" || w.Spec.Content[0].Kind != v1.ContentKindPlugin || w.Spec.Content[0].Name != "huskhomes" || w.Spec.Content[0].Version != "4.11.2-bf75bcb" {
		t.Errorf("content[0] = %+v", w.Spec.Content[0])
	}
	if w.Spec.Content[1].Kind != v1.ContentKindMod || w.Spec.Content[1].Name != "fabric-api" {
		t.Errorf("content[1] = %+v", w.Spec.Content[1])
	}
	if w.Spec.Content[2].Provider != "content.curseforge" || w.Spec.Content[2].Name != "other-plugin" || w.Spec.Content[2].Version != "2.0.0" {
		t.Errorf("content[2] = %+v", w.Spec.Content[2])
	}
	if err := w.Validate(); err != nil {
		t.Fatalf("decoded content workload invalid: %v", err)
	}
}
