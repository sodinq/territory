package v1alpha1

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	v1 "github.com/sodinq/territory/api/v1"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "v0.3", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

func decodeHeader(t *testing.T, data []byte) (apiVersion, kind string) {
	t.Helper()
	var header struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		t.Fatalf("decode header: %v", err)
	}
	return header.APIVersion, header.Kind
}

func normalize(t *testing.T, data []byte) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("normalize marshal: %v", err)
	}
	return string(out)
}

func TestConvertDocumentMigratesV03Fixtures(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("testdata", "v0.3"))
	if err != nil {
		t.Fatalf("read fixtures dir: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if len(names) < 8 {
		t.Fatalf("expected at least 8 fixtures, got %d", len(names))
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			legacy := readFixture(t, name)
			if apiVersion, _ := decodeHeader(t, legacy); apiVersion != GroupVersion {
				t.Fatalf("fixture apiVersion = %q, want %q", apiVersion, GroupVersion)
			}
			converted, changed, err := ConvertDocument(legacy)
			if err != nil {
				t.Fatalf("ConvertDocument: %v", err)
			}
			if !changed {
				t.Fatalf("ConvertDocument did not report a change")
			}
			if apiVersion, _ := decodeHeader(t, converted); apiVersion != v1.GroupVersion {
				t.Fatalf("converted apiVersion = %q, want %q", apiVersion, v1.GroupVersion)
			}
			// A second run is a no-op, which is what makes migration idempotent.
			again, changedAgain, err := ConvertDocument(converted)
			if err != nil {
				t.Fatalf("second ConvertDocument: %v", err)
			}
			if changedAgain {
				t.Fatalf("second ConvertDocument reported a change")
			}
			if string(again) != string(converted) {
				t.Fatalf("second ConvertDocument changed an already v1 document")
			}
		})
	}
}

func TestConvertDocumentPreservesStatusDocumentShape(t *testing.T) {
	legacy := readFixture(t, "workload-status.json")
	converted, changed, err := ConvertDocument(legacy)
	if err != nil || !changed {
		t.Fatalf("ConvertDocument: changed=%v err=%v", changed, err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(converted, &document); err != nil {
		t.Fatalf("decode converted: %v", err)
	}
	if _, hasSpec := document["spec"]; hasSpec {
		t.Fatalf("status document gained a spec field: %s", converted)
	}
	var legacyDoc map[string]json.RawMessage
	if err := json.Unmarshal(legacy, &legacyDoc); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	for _, key := range []string{"metadata", "status"} {
		if normalize(t, document[key]) != normalize(t, legacyDoc[key]) {
			t.Fatalf("%s changed during conversion:\n got %s\nwant %s", key, document[key], legacyDoc[key])
		}
	}
}

func TestConvertObjectRoundTrip(t *testing.T) {
	names := []string{
		"node.json", "workload.json", "allocation.json", "extension.json",
		"bootstraptoken.json", "resourcedefinition.json", "event.json",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			legacy := readFixture(t, name)
			_, kind := decodeHeader(t, legacy)
			obj, err := decodeLegacyObject(kind, legacy)
			if err != nil {
				t.Fatalf("decodeLegacyObject: %v", err)
			}
			upgraded, err := ConvertToV1(obj)
			if err != nil {
				t.Fatalf("ConvertToV1: %v", err)
			}
			if upgraded.GetTypeMeta().APIVersion != v1.GroupVersion {
				t.Fatalf("ConvertToV1 apiVersion = %q", upgraded.GetTypeMeta().APIVersion)
			}
			if upgraded.GetTypeMeta().Kind != kind {
				t.Fatalf("ConvertToV1 kind = %q, want %q", upgraded.GetTypeMeta().Kind, kind)
			}
			back, err := ConvertFromV1(upgraded)
			if err != nil {
				t.Fatalf("ConvertFromV1: %v", err)
			}
			if back.GetTypeMeta().APIVersion != GroupVersion {
				t.Fatalf("ConvertFromV1 apiVersion = %q", back.GetTypeMeta().APIVersion)
			}
			encoded, err := json.Marshal(back)
			if err != nil {
				t.Fatalf("marshal round trip: %v", err)
			}
			if normalize(t, encoded) != normalize(t, legacy) {
				t.Fatalf("round trip changed object:\n got %s\nwant %s", encoded, legacy)
			}
			// Conversion must not mutate its input.
			if obj.GetTypeMeta().APIVersion != GroupVersion {
				t.Fatalf("ConvertToV1 mutated the legacy input")
			}
		})
	}
}

func TestConvertDocumentLeavesNonLegacyAlone(t *testing.T) {
	legacy := readFixture(t, "workload.json")
	v1doc, _, err := ConvertDocument(legacy)
	if err != nil {
		t.Fatalf("ConvertDocument: %v", err)
	}
	unchanged, changed, err := ConvertDocument(v1doc)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if string(unchanged) != string(v1doc) {
		t.Fatalf("non-legacy document was rewritten")
	}
}

func TestConvertDocumentRejectsUnknownLegacyKindAndBadJSON(t *testing.T) {
	if _, _, err := ConvertDocument([]byte(`{"apiVersion":"` + GroupVersion + `","kind":"Nope","spec":{}}`)); err == nil {
		t.Fatalf("expected an error for an unknown legacy kind")
	}
	if _, _, err := ConvertDocument([]byte(`not json`)); err == nil {
		t.Fatalf("expected an error for malformed JSON")
	}
}

func TestConvertObjectRejectsDynamicKinds(t *testing.T) {
	if _, err := ConvertToV1(v1.NewUnstructured("networking.io.github.sodinq.territory/v1", "ProxyGroup")); err == nil {
		t.Fatalf("expected dynamic kinds to have no built-in conversion")
	}
}
