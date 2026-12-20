package v1

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var goldenTime = func() *Timestamp {
	t, err := time.Parse(time.RFC3339, "2026-12-18T10:00:00Z")
	if err != nil {
		panic(err)
	}
	return NewTimestamp(t)
}()

func goldenMeta(name string) ObjectMeta {
	return ObjectMeta{
		Name:              name,
		UID:               "uid-" + name,
		ResourceVersion:   42,
		Generation:        1,
		Labels:            map[string]string{"env": "test"},
		Annotations:       map[string]string{"io.github.sodinq.territory/note": "golden"},
		CreationTimestamp: goldenTime,
		Finalizers:        []string{"io.github.sodinq.territory/golden"},
	}
}

func goldenObjects() map[string]Object {
	meta := goldenMeta("survival")
	owner := OwnerReference{
		APIVersion: GroupVersion,
		Kind:       KindWorkload,
		Name:       "survival",
		UID:        "uid-survival",
		Controller: true,
	}
	maxUnavailable := int32(1)
	maxSurge := int32(2)
	return map[string]Object{
		"node": &Node{
			TypeMeta:   TypeMeta{APIVersion: GroupVersion, Kind: KindNode},
			ObjectMeta: goldenMeta("node-01"),
			Spec: NodeSpec{
				Region:               "local",
				Zone:                 "a",
				Capacity:             NodeCapacity{CPUMillicores: 4000, MemoryBytes: 8589934592, DiskBytes: 107374182400, MaxWorkloads: 8},
				Unschedulable:        false,
				Address:              "127.0.0.1",
				LeaseDurationSeconds: 40,
			},
			Status: NodeStatus{
				Phase: NodePhaseReady,
				Conditions: []Condition{{
					Type:               ConditionReady,
					Status:             ConditionTrue,
					Reason:             "AgentConnected",
					Message:            "agent session open",
					LastTransitionTime: goldenTime,
					ObservedGeneration: 1,
				}},
				Allocatable:        NodeCapacity{CPUMillicores: 4000, MemoryBytes: 8589934592},
				Allocated:          NodeCapacity{CPUMillicores: 1000, MemoryBytes: 2147483648},
				Agent:              AgentInfo{Version: "v1.0.0", OS: "linux", Arch: "amd64", JavaVersions: []string{"21", "25"}, Runtimes: []string{"minecraft.paper"}, StartedAt: goldenTime},
				RunningAllocations: 1,
				LastHeartbeatTime:  goldenTime,
				ObservedGeneration: 1,
			},
		},
		"workload": &Workload{
			TypeMeta:   TypeMeta{APIVersion: GroupVersion, Kind: KindWorkload},
			ObjectMeta: meta,
			Spec: WorkloadSpec{
				Runtime:        "minecraft.paper",
				RuntimeVersion: "1.21.11",
				Replicas:       1,
				Java:           JavaSpec{Version: "21", Memory: "2Gi", Flags: []string{"-XX:+UseG1GC"}},
				Server:         ServerSpec{Version: "1.21.11", Port: 25565, EULA: true, MOTD: "territory test-env survival", Properties: map[string]string{"difficulty": "hard"}, WorldName: "world"},
				Resources:      ResourceRequirements{CPU: "1", Memory: "2Gi", Disk: "10Gi"},
				Scheduling:     SchedulingConstraints{NodeSelector: map[string]string{"zone": "a"}, NodeName: "node-01", Spread: true, Priority: 10},
				Restart:        RestartPolicy{Policy: RestartAlways, MaxAttempts: 3, BackoffSeconds: 5, MaxBackoffSeconds: 60},
				Network:        NetworkSpec{Port: 25565, Protocol: "TCP", ProxyGroup: "tennismatch"},
				Extensions: map[string]ExtensionRequirement{
					"minecraft.paper": {Version: "0.1.0", Config: map[string]any{"level-name": "world", "max-players": float64(20)}},
				},
				Strategy:             &RolloutStrategy{MaxUnavailable: &maxUnavailable, MaxSurge: &maxSurge, MinReadySeconds: 30},
				ShutdownGraceSeconds: 30,
				Files: []ContentFile{
					{Path: "server.properties", Text: "view-distance=8\n"},
					{Path: "config/custom.yml", Text: "enabled: true\n"},
				},
				Plugins: []ContentFile{
					{Path: "LuckPerms.jar", URL: "https://example.invalid/LuckPerms-5.4.0.jar", SHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
				},
			},
			Status: WorkloadStatus{
				Phase:              WorkloadPhaseRunning,
				ObservedGeneration: 1,
				Replicas:           1,
				ReadyReplicas:      1,
				Allocations:        []string{"survival-0"},
				Conditions:         []Condition{{Type: ConditionReady, Status: ConditionTrue, Reason: "AllocationsRunning", LastTransitionTime: goldenTime}},
			},
		},
		"allocation": &Allocation{
			TypeMeta: TypeMeta{APIVersion: GroupVersion, Kind: KindAllocation},
			ObjectMeta: func() ObjectMeta {
				m := goldenMeta("survival-0")
				m.OwnerReferences = []OwnerReference{owner}
				return m
			}(),
			Spec: AllocationSpec{
				WorkloadName:       "survival",
				NodeName:           "node-01",
				Ordinal:            0,
				WorkloadGeneration: 1,
				Runtime:            "minecraft.paper",
				RuntimeVersion:     "1.21.11",
				Java:               JavaSpec{Version: "21", Memory: "2Gi"},
				Server:             ServerSpec{Version: "1.21.11", Port: 25565, EULA: true},
				Resources:          ResourceRequirements{CPU: "1", Memory: "2Gi"},
				Network:            NetworkSpec{Port: 25565, Protocol: "TCP"},
				Restart:            RestartPolicy{Policy: RestartAlways, BackoffSeconds: 5},
				Extensions:         map[string]ExtensionRequirement{"minecraft.paper": {Version: "0.1.0"}},
				Files: []ContentFile{
					{Path: "server.properties", Text: "view-distance=8\n"},
				},
				Plugins: []ContentFile{
					{Path: "LuckPerms.jar", URL: "https://example.invalid/LuckPerms-5.4.0.jar", SHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
				},
				Stop: false,
			},
			Status: AllocationStatus{
				Phase:              AllocationPhaseRunning,
				ObservedGeneration: 1,
				PID:                2065264,
				WorkDir:            "/var/lib/territory/workloads/survival-0",
				StartedAt:          goldenTime,
				Conditions:         []Condition{{Type: ConditionReady, Status: ConditionTrue, LastTransitionTime: goldenTime}},
				Endpoint:           "10.0.0.12:25565",
			},
		},
		"extension": &Extension{
			TypeMeta:   TypeMeta{APIVersion: GroupVersion, Kind: KindExtension},
			ObjectMeta: goldenMeta("minecraft.paper"),
			Spec: ExtensionSpec{
				Version:      "0.1.0",
				Platform:     PlatformAgent,
				Capabilities: []string{"filesystem.workload-dirs", "filesystem.artifact-cache"},
				Manifest: &ExtensionManifest{
					ID:             "minecraft.paper",
					Version:        "0.1.0",
					Platform:       PlatformAgent,
					Entrypoint:     "territory-runtime",
					Capabilities:   []string{"filesystem.workload-dirs", "filesystem.artifact-cache"},
					Requires:       []string{"java"},
					Resources:      []ExtensionResource{{Group: GroupName, Version: Version, Kind: KindWorkload, Plural: "workloads", Scope: ScopeCluster}},
					Writes:         []string{"Allocation"},
					HostAPIVersion: "v1",
				},
				ExecutablePath: "territory-runtime",
				Checksum:       "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				Signed:         true,
				SignerKey:      "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
				NodeNames:      []string{"node-01", "node-02"},
			},
			Status: ExtensionStatus{
				Phase:              ExtensionPhaseRunning,
				ObservedGeneration: 1,
				InstalledNodes:     []string{"node-01", "node-02"},
				Conditions:         []Condition{{Type: ConditionReady, Status: ConditionTrue, Reason: "HostRunning", LastTransitionTime: goldenTime}},
				Message:            "ready on 2 nodes",
			},
		},
		"bootstraptoken": &BootstrapToken{
			TypeMeta:   TypeMeta{APIVersion: GroupVersion, Kind: KindBootstrapToken},
			ObjectMeta: goldenMeta("bt-0001"),
			Spec: BootstrapTokenSpec{
				TokenHash:   "sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
				Description: "join agent node-02",
				ExpiresAt:   goldenTime,
				Usages:      []BootstrapTokenUsage{UsageJoinAgent},
				NodeName:    "node-02",
				NodeLabels:  map[string]string{"zone": "b"},
				NodeRegion:  "local",
				NodeZone:    "b",
				Revoked:     false,
			},
			Status: BootstrapTokenStatus{UsedBy: "node-02", UsedAt: goldenTime, Uses: 1},
		},
		"resourcedefinition": &ResourceDefinition{
			TypeMeta:   TypeMeta{APIVersion: GroupVersion, Kind: KindResourceDefinition},
			ObjectMeta: goldenMeta("proxygroups.networking.io.github.sodinq.territory"),
			Spec: ResourceDefinitionSpec{
				Group:             "networking.io.github.sodinq.territory",
				Version:           "v1",
				Kind:              "ProxyGroup",
				Plural:            "proxygroups",
				Singular:          "proxygroup",
				ShortNames:        []string{"pg"},
				Scope:             ScopeCluster,
				StatusSubresource: true,
				OwnerExtension:    "networking.proxy",
				Schema:            json.RawMessage(`{"type":"object","required":["members"],"properties":{"members":{"type":"array","items":{"type":"string"}}}}`),
			},
			Status: ResourceDefinitionStatus{
				Phase:              DefinitionPhaseEstablished,
				ObservedGeneration: 1,
				InstanceCount:      1,
				Conditions:         []Condition{{Type: "Established", Status: ConditionTrue, Reason: "SchemaValid", LastTransitionTime: goldenTime}},
			},
		},
		"role": &Role{
			TypeMeta:   TypeMeta{APIVersion: GroupVersion, Kind: KindRole},
			ObjectMeta: goldenMeta("release-manager"),
			Spec: RoleSpec{Rules: []RoleRule{
				{Verbs: []string{"get", "list", "watch", "create", "update"}, Kinds: []string{KindWorkload, KindAllocation}, Names: []string{"survival*", "tennis*"}},
				{Verbs: []string{"get", "list", "watch"}, Kinds: []string{KindNode}},
			}},
		},
		"auditrecord": &AuditRecord{
			TypeMeta:   TypeMeta{APIVersion: GroupVersion, Kind: KindAuditRecord},
			ObjectMeta: goldenMeta("1766059200000000000-0a1b2c3d"),
			Spec: AuditRecordSpec{
				Time:      *goldenTime,
				User:      "system:node:ops-box",
				Verb:      "create",
				Kind:      KindWorkload,
				Name:      "survival",
				Outcome:   AuditOutcomeSuccess,
				Code:      201,
				Source:    "10.0.0.5",
				RequestID: "0a1b2c3d",
				Detail:    "/apis/io.github.sodinq.territory/v1/workloads",
			},
		},
		"worldsnapshot": &WorldSnapshot{
			TypeMeta:   TypeMeta{APIVersion: GroupVersion, Kind: KindWorldSnapshot},
			ObjectMeta: goldenMeta("survival-0-20261218t100000z-abc1"),
			Spec: WorldSnapshotSpec{
				WorkloadName: "survival",
				Ordinal:      0,
				SHA256:       "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				SizeBytes:    44040192,
				Format:       "tar.gz",
				SourceNode:   "node-01",
				Runtime:      "minecraft.paper",
				Reason:       "manual",
			},
		},
		"event": &Event{
			TypeMeta:       TypeMeta{APIVersion: GroupVersion, Kind: KindEvent},
			ObjectMeta:     goldenMeta("survival.0001"),
			InvolvedObject: ObjectReference{Kind: KindWorkload, Name: "survival"},
			Type:           EventNormal,
			Reason:         "Scheduled",
			Message:        "assigned survival-0 to node-01",
			Source:         "scheduler",
			Count:          2,
			FirstTimestamp: goldenTime,
			LastTimestamp:  goldenTime,
		},
	}
}

func goldenZeroObjects() map[string]Object {
	return map[string]Object{
		"node":               &Node{},
		"workload":           &Workload{},
		"allocation":         &Allocation{},
		"extension":          &Extension{},
		"bootstraptoken":     &BootstrapToken{},
		"resourcedefinition": &ResourceDefinition{},
		"event":              &Event{},
		"worldsnapshot":      &WorldSnapshot{},
		"role":               &Role{},
		"auditrecord":        &AuditRecord{},
	}
}

func TestGoldenV1JSON(t *testing.T) {
	dir := filepath.Join("testdata", "golden")
	update := os.Getenv("UPDATE_GOLDEN") == "1"
	if update {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir golden: %v", err)
		}
	}
	objects := goldenObjects()
	zeros := goldenZeroObjects()
	writeGolden := func(t *testing.T, filename string, obj Object) {
		t.Helper()
		var buf bytes.Buffer
		encoder := json.NewEncoder(&buf)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(obj); err != nil {
			t.Fatalf("encode: %v", err)
		}
		path := filepath.Join(dir, filename)
		if update {
			if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
				t.Fatalf("write golden: %v", err)
			}
			return
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read golden %s: %v (run with UPDATE_GOLDEN=1 to regenerate)", path, err)
		}
		if !bytes.Equal(buf.Bytes(), want) {
			t.Fatalf("v1 JSON for %s changed:\n--- got ---\n%s\n--- want ---\n%s", filename, buf.String(), string(want))
		}
	}
	for name, obj := range objects {
		t.Run(name, func(t *testing.T) { writeGolden(t, name+".json", obj) })
	}
	for name, obj := range zeros {
		t.Run("zero-"+name, func(t *testing.T) { writeGolden(t, "zero-"+name+".json", obj) })
	}
	if !update {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read golden dir: %v", err)
		}
		if len(entries) != len(objects)+len(zeros) {
			t.Fatalf("golden dir has %d files, expected %d", len(entries), len(objects)+len(zeros))
		}
	}
}
