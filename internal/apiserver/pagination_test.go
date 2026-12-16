package apiserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
)

func TestListPagination(t *testing.T) {
	server, client := testServer(t)
	handler := server.Handler()

	for _, name := range []string{"a", "b", "c", "d", "e"} {
		if _, err := client.Create(t.Context(), workloadFor(name)); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}

	var collected []string
	path := apiPrefix + "/workloads?limit=2"
	pages := 0
	for {
		recorder := do(t, handler, http.MethodGet, path, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("list = %d: %s", recorder.Code, recorder.Body.String())
		}
		var response struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode: %v", err)
		}
		pages++
		for _, raw := range response.Items {
			workload := &v1alpha1.Workload{}
			if err := json.Unmarshal(raw, workload); err != nil {
				t.Fatalf("decode item: %v", err)
			}
			collected = append(collected, workload.ObjectMeta.Name)
		}
		if response.Metadata.Continue == "" {
			break
		}
		path = apiPrefix + "/workloads?limit=2&continue=" + response.Metadata.Continue
		if pages > 10 {
			t.Fatal("pagination did not terminate")
		}
	}
	want := []string{"a", "b", "c", "d", "e"}
	if len(collected) != len(want) {
		t.Fatalf("collected %v, want %v", collected, want)
	}
	for i := range want {
		if collected[i] != want[i] {
			t.Fatalf("collected %v, want %v", collected, want)
		}
	}
	if pages != 3 {
		t.Errorf("pages = %d, want 3 (2+2+1)", pages)
	}
}

func TestListRejectsBadPageParameters(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	for _, query := range []string{"limit=0", "limit=-1", "limit=abc", "continue=not-base64!!", "continue=%20"} {
		recorder := do(t, handler, http.MethodGet, apiPrefix+"/workloads?"+query, nil)
		if recorder.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, want 422", query, recorder.Code)
		}
	}
}

func TestListPaginationSkipsDeletedItems(t *testing.T) {
	server, client := testServer(t)
	handler := server.Handler()
	for _, name := range []string{"a", "b", "c"} {
		if _, err := client.Create(t.Context(), workloadFor(name)); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}

	first := do(t, handler, http.MethodGet, apiPrefix+"/workloads?limit=1", nil)
	var response struct {
		Metadata struct {
			Continue string `json:"continue"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if response.Metadata.Continue == "" {
		t.Fatal("no continue token")
	}

	// The item the token points at is deleted before the next page: resuming
	// must not choke, and the remaining rows still come back in order.
	if err := client.Delete(t.Context(), v1alpha1.KindWorkload, "b", 0); err != nil {
		t.Fatalf("delete b: %v", err)
	}
	second := do(t, handler, http.MethodGet, apiPrefix+"/workloads?limit=5&continue="+response.Metadata.Continue, nil)
	var page listResponse
	if err := json.Unmarshal(second.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode second page: %v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("second page has %d items, want 1 (c)", len(page.Items))
	}
}

// workloadFor builds a minimal valid workload for list tests.
func workloadFor(name string) *v1alpha1.Workload {
	workload := &v1alpha1.Workload{}
	workload.TypeMeta = v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindWorkload}
	workload.ObjectMeta.Name = name
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Replicas = 1
	workload.Spec.Server = v1alpha1.ServerSpec{Version: "1.21.11", EULA: true}
	return workload
}
