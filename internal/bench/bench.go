// Package bench runs the fixed benchmark scenario used to publish the
// performance envelope in docs/explanation/performance.md. The same code backs
// `just bench` (full scenario, writes the doc, checks the envelope) and the
// fast smoke test in `just verify`.
package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/api"
	"github.com/sodinq/territory/internal/audit"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/scheduler"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/storage/etcd"
	"github.com/sodinq/territory/internal/version"
)

// Slack is the documented tolerance: a run fails when a latency exceeds the
// threshold by more than this factor, or a throughput falls below
// threshold/Slack. The published thresholds describe the supported minimum
// envelope on a reference machine class, not the best measured number.
const Slack = 2.0

// Thresholds are the documented minimum envelope, in seconds for latencies,
// seconds for the fan-out/scheduler/heartbeat scenarios, and ops/s for storage.
var Thresholds = map[string]struct {
	Value float64
	Unit  string
	Kind  string // "max" or "min"
	What  string
}{
	"api_create_p99": {Value: 0.150, Unit: "s", Kind: "max", What: "API create p99 (in-memory store)"},
	"api_get_p99":    {Value: 0.050, Unit: "s", Kind: "max", What: "API get p99 (in-memory store)"},
	"api_list_p99":   {Value: 0.150, Unit: "s", Kind: "max", What: "API list p99 (in-memory store)"},
	"watch_fanout":   {Value: 3.0, Unit: "s", Kind: "max", What: "N watchers receiving M writes"},
	"scheduler_plan": {Value: 0.500, Unit: "s", Kind: "max", What: "scheduler plan for N nodes x M replicas"},
	"heartbeat":      {Value: 0.100, Unit: "s", Kind: "max", What: "lease renew + K allocation status writes"},
	"storage_ops":    {Value: 2000, Unit: "ops/s", Kind: "min", What: "in-memory store put+get+delete throughput"},
}

// Config sizes one benchmark run. Small configs are the smoke test.
type Config struct {
	APIObjects           int
	Watchers             int
	WatcherWrites        int
	Nodes                int
	Replicas             int
	HeartbeatAllocations int
	StorageOps           int
	// EtcdEndpoints, when set, benchmarks storage put/get/delete against a
	// real etcd cluster in addition to the in-memory store.
	EtcdEndpoints []string
}

func SmokeConfig() Config {
	return Config{
		APIObjects:           10,
		Watchers:             2,
		WatcherWrites:        5,
		Nodes:                5,
		Replicas:             10,
		HeartbeatAllocations: 2,
		StorageOps:           50,
	}
}

func FullConfig() Config {
	return Config{
		APIObjects:           200,
		Watchers:             8,
		WatcherWrites:        200,
		Nodes:                50,
		Replicas:             200,
		HeartbeatAllocations: 20,
		StorageOps:           1000,
	}
}

type Check struct {
	Name     string  `json:"name"`
	What     string  `json:"what"`
	Measured float64 `json:"measured"`
	Limit    float64 `json:"limit"`
	Unit     string  `json:"unit"`
	Passed   bool    `json:"passed"`
}

type EtcdResult struct {
	Endpoints string  `json:"endpoints"`
	OpsPerSec float64 `json:"opsPerSec"`
	Error     string  `json:"error,omitempty"`
}

type Report struct {
	GeneratedAt   time.Time         `json:"generatedAt"`
	Config        Config            `json:"config"`
	Environment   map[string]string `json:"environment"`
	APICreateP50  float64           `json:"apiCreateP50"`
	APICreateP99  float64           `json:"apiCreateP99"`
	APIGetP50     float64           `json:"apiGetP50"`
	APIGetP99     float64           `json:"apiGetP99"`
	APIListP50    float64           `json:"apiListP50"`
	APIListP99    float64           `json:"apiListP99"`
	WatchFanout   float64           `json:"watchFanout"`
	SchedulerPlan float64           `json:"schedulerPlan"`
	Heartbeat     float64           `json:"heartbeat"`
	StorageOps    float64           `json:"storageOpsPerSec"`
	Etcd          *EtcdResult       `json:"etcd,omitempty"`
	Checks        []Check           `json:"checks"`
	Passed        bool              `json:"passed"`
}

func (r *Report) Failed() []Check {
	var failed []Check
	for _, check := range r.Checks {
		if !check.Passed {
			failed = append(failed, check)
		}
	}
	return failed
}

func percentile(samples []float64, p float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := slices.Clone(samples)
	sort.Float64s(sorted)
	index := min(max(int(float64(len(sorted)-1)*p), 0), len(sorted)-1)
	return sorted[index]
}

func environment() map[string]string {
	return map[string]string{
		"goos":    runtime.GOOS,
		"goarch":  runtime.GOARCH,
		"cpus":    fmt.Sprint(runtime.NumCPU()),
		"go":      runtime.Version(),
		"version": version.Version,
	}
}

// Run executes the fixed scenario. It never fails because a check failed; the
// caller inspects Report.Passed/Failed. It returns an error only when the
// harness itself cannot run (setup or I/O).
func Run(ctx context.Context, cfg Config) (*Report, error) {
	report := &Report{
		GeneratedAt: time.Now().UTC(),
		Config:      cfg,
		Environment: environment(),
	}
	apiCreate, apiGet, apiList, err := runAPI(ctx, cfg.APIObjects)
	if err != nil {
		return nil, err
	}
	report.APICreateP50, report.APICreateP99 = percentile(apiCreate, 0.50), percentile(apiCreate, 0.99)
	report.APIGetP50, report.APIGetP99 = percentile(apiGet, 0.50), percentile(apiGet, 0.99)
	report.APIListP50, report.APIListP99 = percentile(apiList, 0.50), percentile(apiList, 0.99)

	fanout, err := runWatchFanout(ctx, cfg.Watchers, cfg.WatcherWrites)
	if err != nil {
		return nil, err
	}
	report.WatchFanout = fanout.Seconds()

	plan, err := runSchedulerPlan(cfg.Nodes, cfg.Replicas)
	if err != nil {
		return nil, err
	}
	report.SchedulerPlan = plan.Seconds()

	heartbeat, err := runHeartbeat(ctx, cfg.HeartbeatAllocations)
	if err != nil {
		return nil, err
	}
	report.Heartbeat = heartbeat.Seconds()

	storageOps, err := runStorageThroughput(ctx, cfg.StorageOps)
	if err != nil {
		return nil, err
	}
	report.StorageOps = storageOps

	if len(cfg.EtcdEndpoints) > 0 {
		report.Etcd = runEtcdStorage(ctx, cfg.EtcdEndpoints, cfg.StorageOps)
	}

	measured := map[string]float64{
		"api_create_p99": report.APICreateP99,
		"api_get_p99":    report.APIGetP99,
		"api_list_p99":   report.APIListP99,
		"watch_fanout":   report.WatchFanout,
		"scheduler_plan": report.SchedulerPlan,
		"heartbeat":      report.Heartbeat,
		"storage_ops":    report.StorageOps,
	}
	keys := make([]string, 0, len(measured))
	for name := range measured {
		keys = append(keys, name)
	}
	slices.Sort(keys)
	report.Passed = true
	for _, name := range keys {
		threshold := Thresholds[name]
		check := Check{Name: name, What: threshold.What, Measured: measured[name], Unit: threshold.Unit}
		switch threshold.Kind {
		case "max":
			check.Limit = threshold.Value * Slack
			check.Passed = check.Measured <= check.Limit
		case "min":
			check.Limit = threshold.Value / Slack
			check.Passed = check.Measured >= check.Limit
		}
		if !check.Passed {
			report.Passed = false
		}
		report.Checks = append(report.Checks, check)
	}
	return report, nil
}

func runAPI(ctx context.Context, objects int) (create, get, list []float64, err error) {
	store := storage.NewMemStore()
	defer func() { _ = store.Close() }()
	resources := resource.NewClient(store)
	recorder := audit.NewRecorder(resources, audit.Options{QueueSize: max(objects*4, 64)})
	defer recorder.Close()
	server, err := api.New(api.Options{
		Addr:      "127.0.0.1:0",
		Resources: resources,
		Insecure:  true,
		Audit:     recorder,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("bench api server: %w", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client := &http.Client{Transport: &http.Transport{MaxIdleConns: 16, MaxIdleConnsPerHost: 16}}
	defer client.CloseIdleConnections()

	body := func(name string) []byte {
		payload, _ := json.Marshal(map[string]any{
			"apiVersion": v1.GroupVersion,
			"kind":       v1.KindWorkload,
			"metadata":   map[string]any{"name": name},
			"spec": map[string]any{
				"runtime":  "minecraft.paper",
				"replicas": 1,
				"server":   map[string]any{"version": "1.21.11", "eula": true},
			},
		})
		return payload
	}
	do := func(method, path string, payload []byte) (int, error) {
		request, err := http.NewRequestWithContext(ctx, method, httpServer.URL+path, bytes.NewReader(payload))
		if err != nil {
			return 0, err
		}
		response, err := client.Do(request)
		if err != nil {
			return 0, err
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode, nil
	}
	names := make([]string, 0, objects)
	for i := range objects {
		name := fmt.Sprintf("bench-%04d", i)
		names = append(names, name)
		started := time.Now()
		code, err := do(http.MethodPost, "/apis/"+v1.GroupName+"/"+v1.Version+"/workloads", body(name))
		if err != nil || code != http.StatusCreated {
			return nil, nil, nil, fmt.Errorf("bench API create %s: status=%d err=%v", name, code, err)
		}
		create = append(create, time.Since(started).Seconds())
	}
	for _, name := range names {
		started := time.Now()
		code, err := do(http.MethodGet, "/apis/"+v1.GroupName+"/"+v1.Version+"/workloads/"+name, nil)
		if err != nil || code != http.StatusOK {
			return nil, nil, nil, fmt.Errorf("bench API get %s: status=%d err=%v", name, code, err)
		}
		get = append(get, time.Since(started).Seconds())
	}
	for range max(1, min(objects, 25)) {
		started := time.Now()
		code, err := do(http.MethodGet, "/apis/"+v1.GroupName+"/"+v1.Version+"/workloads", nil)
		if err != nil || code != http.StatusOK {
			return nil, nil, nil, fmt.Errorf("bench API list: status=%d err=%v", code, err)
		}
		list = append(list, time.Since(started).Seconds())
	}
	return create, get, list, nil
}

func runWatchFanout(ctx context.Context, watchers, writes int) (time.Duration, error) {
	store := storage.NewMemStore()
	defer func() { _ = store.Close() }()
	resources := resource.NewClient(store)
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var received atomic.Int64
	var wg sync.WaitGroup
	stops := make([]func(), 0, watchers)
	for range watchers {
		events, stop, err := resources.Watch(watchCtx, v1.KindWorkload, resource.WatchOptions{})
		if err != nil {
			return 0, fmt.Errorf("bench watcher: %w", err)
		}
		stops = append(stops, stop)
		wg.Go(func() {
			for event := range events {
				if event.Snapshot != nil {
					received.Add(1)
				}
			}
		})
	}
	defer func() {
		cancel()
		for _, stop := range stops {
			stop()
		}
		wg.Wait()
	}()

	started := time.Now()
	for i := range writes {
		workload := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
		workload.ObjectMeta.Name = fmt.Sprintf("watch-%04d", i)
		workload.Spec.Runtime = "minecraft.paper"
		workload.Spec.Replicas = 1
		workload.Spec.Server.Version = "1.21.11"
		workload.Spec.Server.EULA = true
		if _, err := resources.Create(ctx, workload); err != nil {
			return 0, fmt.Errorf("bench watch write: %w", err)
		}
	}
	want := int64(watchers * writes)
	deadline := time.Now().Add(30 * time.Second)
	for received.Load() < want {
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("bench watch fan-out: received %d/%d events within 30s", received.Load(), want)
		}
		time.Sleep(time.Millisecond)
	}
	return time.Since(started), nil
}

func runSchedulerPlan(nodes, replicas int) (time.Duration, error) {
	nodeInfos := make([]scheduler.NodeInfo, 0, nodes)
	for i := range nodes {
		node := &v1.Node{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindNode}}
		node.ObjectMeta.Name = fmt.Sprintf("node-%02d", i)
		node.Spec.Capacity = v1.NodeCapacity{CPUMillicores: 8000, MemoryBytes: 16 << 30}
		node.Status.Phase = v1.NodePhaseReady
		node.Status.Allocatable = node.Spec.Capacity
		nodeInfos = append(nodeInfos, scheduler.NodeInfo{Node: node})
	}
	workload := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	workload.ObjectMeta.Name = "bench-plan"
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Replicas = int32(replicas)
	workload.Spec.Resources = v1.ResourceRequirements{CPU: "1", Memory: "1Gi"}
	workload.Spec.Server.Version = "1.21.11"
	workload.Spec.Server.EULA = true
	sched := scheduler.New(scheduler.Options{})
	started := time.Now()
	result, err := sched.Plan(&scheduler.Frame{Workload: workload, Nodes: nodeInfos})
	elapsed := time.Since(started)
	if err != nil {
		return 0, fmt.Errorf("bench scheduler plan: %w", err)
	}
	if len(result.Decisions) != replicas {
		return 0, fmt.Errorf("bench scheduler plan placed %d of %d replicas", len(result.Decisions), replicas)
	}
	return elapsed, nil
}

func runHeartbeat(ctx context.Context, allocations int) (time.Duration, error) {
	store := storage.NewMemStore()
	defer func() { _ = store.Close() }()
	resources := resource.NewClient(store)
	created := make([]*v1.Allocation, 0, allocations)
	for i := range allocations {
		allocation := &v1.Allocation{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindAllocation}}
		allocation.ObjectMeta.Name = fmt.Sprintf("bench-0-%02d", i)
		allocation.Spec.WorkloadName = "bench"
		allocation.Spec.NodeName = "node-01"
		allocation.Spec.Ordinal = int32(i)
		allocation.Spec.Runtime = "minecraft.paper"
		snapshot, err := resources.Create(ctx, allocation)
		if err != nil {
			return 0, fmt.Errorf("bench heartbeat setup: %w", err)
		}
		created = append(created, snapshot.Object.(*v1.Allocation))
	}
	lease := []byte(`{"holderIdentity":"node-01","renewTime":"2026-12-18T12:00:00Z","durationSeconds":40}`)
	started := time.Now()
	if _, err := store.Put(ctx, storage.Ref{Kind: v1.KindNode, Name: "node-01", Section: storage.SectionLease}, lease, storage.PutOptions{}); err != nil {
		return 0, fmt.Errorf("bench heartbeat lease: %w", err)
	}
	for i, allocation := range created {
		allocation.Status.Phase = v1.AllocationPhaseRunning
		allocation.Status.PID = int32(1000 + i)
		if _, err := resources.UpdateStatus(ctx, allocation, resource.AnyStatusRevision); err != nil {
			return 0, fmt.Errorf("bench heartbeat allocation status: %w", err)
		}
	}
	return time.Since(started), nil
}

func runStorageThroughput(ctx context.Context, ops int) (float64, error) {
	store := storage.NewMemStore()
	defer func() { _ = store.Close() }()
	return measureStorageOps(ctx, store, ops, "Workload")
}

func measureStorageOps(ctx context.Context, store storage.Store, ops int, kind string) (float64, error) {
	started := time.Now()
	for i := range ops {
		data := []byte(fmt.Sprintf(`{"apiVersion":"%s","kind":"%s","metadata":{"name":"op-%05d"},"spec":{}}`, v1.GroupVersion, kind, i))
		if _, err := store.Put(ctx, storage.Ref{Kind: kind, Name: fmt.Sprintf("op-%05d", i), Section: storage.SectionObject}, data, storage.PutOptions{}); err != nil {
			return 0, err
		}
	}
	for i := range ops {
		if _, err := store.Get(ctx, storage.Ref{Kind: kind, Name: fmt.Sprintf("op-%05d", i), Section: storage.SectionObject}); err != nil {
			return 0, err
		}
	}
	for i := range ops {
		if err := store.Delete(ctx, storage.Ref{Kind: kind, Name: fmt.Sprintf("op-%05d", i), Section: storage.SectionObject}, storage.DeleteOptions{}); err != nil {
			return 0, err
		}
	}
	elapsed := time.Since(started).Seconds()
	if elapsed <= 0 {
		elapsed = 0.000001
	}
	return float64(ops*3) / elapsed, nil
}

func runEtcdStorage(ctx context.Context, endpoints []string, ops int) *EtcdResult {
	result := &EtcdResult{Endpoints: fmt.Sprint(endpoints)}
	store, err := openEtcdStore(endpoints)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer func() { _ = store.Close() }()
	rate, err := measureStorageOps(ctx, store, ops, "Node")
	if err != nil {
		result.Error = err.Error()
		return result
	}
	result.OpsPerSec = rate
	return result
}

func openEtcdStore(endpoints []string) (storage.Store, error) {
	store, err := etcd.New(etcd.Config{Endpoints: endpoints})
	if err != nil {
		return nil, fmt.Errorf("bench etcd: %w", err)
	}
	return store, nil
}
