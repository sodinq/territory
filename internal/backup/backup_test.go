package backup

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/internal/storage"
)

func sampleRecords() []storage.Record {
	return []storage.Record{
		{Key: "/territory/workloads/survival", Data: []byte(`{"kind":"Workload","metadata":{"name":"survival"}}`), Revision: 3},
		{Key: "/territory/nodes/node-01/lease", Data: []byte(`{"renewTime":"2026-12-17T00:00:00Z"}`), Revision: 4},
	}
}

func TestNewAndRoundTrip(t *testing.T) {
	document, err := New(sampleRecords(), time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if document.FormatVersion != FormatVersion || document.RecordCount != 2 || document.CreatedAt != "2026-12-17T10:00:00Z" {
		t.Errorf("document = %+v", document)
	}
	payload, err := document.Marshal()
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(payload), `"key": "/territory/workloads/survival"`) || !strings.Contains(string(payload), `"kind": "Workload"`) {
		t.Errorf("payload is not readable JSON:\n%s", payload)
	}
	parsed, err := Parse(payload)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(parsed.Records) != 2 || parsed.Records[0].Key != "/territory/workloads/survival" || !strings.Contains(string(parsed.Records[0].Data), "Workload") {
		t.Errorf("parsed records = %+v", parsed.Records)
	}
	// The embedded data is re-indented by MarshalIndent but stays the same JSON.
	var decoded map[string]any
	if err := json.Unmarshal(parsed.Records[0].Data, &decoded); err != nil || decoded["kind"] != "Workload" {
		t.Errorf("parsed record data = %s (%v)", parsed.Records[0].Data, err)
	}
}

func TestNewRefusesNonJSONData(t *testing.T) {
	_, err := New([]storage.Record{{Key: "/territory/x", Data: []byte("not json")}}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "not a JSON document") {
		t.Fatalf("New error = %v", err)
	}
}

func TestValidateRejections(t *testing.T) {
	valid := func() Document {
		return Document{
			FormatVersion: FormatVersion,
			RecordCount:   1,
			Records:       []Record{{Key: "/territory/nodes/node-01", Data: json.RawMessage(`{"kind":"Node"}`)}},
		}
	}
	tests := []struct {
		name   string
		mutate func(*Document)
		want   string
	}{
		{"unknown format", func(d *Document) { d.FormatVersion = 99 }, "format version 99 is not supported"},
		{"no records", func(d *Document) { d.Records = nil; d.RecordCount = 0 }, "holds no records"},
		{"count mismatch", func(d *Document) { d.RecordCount = 5 }, "recordCount says 5"},
		{"key outside root", func(d *Document) { d.Records[0].Key = "/other/key" }, `outside /territory`},
		{"root itself", func(d *Document) { d.Records[0].Key = "/territory/" }, `outside /territory`},
		{"duplicate key", func(d *Document) { d.Records = append(d.Records, d.Records[0]); d.RecordCount = 2 }, "appears twice"},
		{"non-json data", func(d *Document) {
			d.Records[0].Data = json.RawMessage(`"not an object"`)
			d.Records[0].Data = json.RawMessage(`nope`)
		}, "not valid JSON"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			document := valid()
			tc.mutate(&document)
			err := document.Validate()
			if err == nil {
				t.Fatal("Validate accepted an invalid document")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
	good := valid()
	if err := good.Validate(); err != nil {
		t.Errorf("valid document rejected: %v", err)
	}
	if _, err := Parse([]byte("{not json")); err == nil {
		t.Error("Parse accepted garbage")
	}
}
