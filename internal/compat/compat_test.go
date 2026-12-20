package compat

import "testing"

func TestCheckAgentWindow(t *testing.T) {
	cases := []struct {
		name         string
		controlPlane string
		agent        string
		wantErr      bool
		wantText     string
	}{
		{"1.0 accepts same release", "v1.0.0", "v1.0.3", false, ""},
		{"1.0 accepts dev build", "v1.0.0-dev", "v1.0.0-dev", false, ""},
		{"1.0 accepts previous 0.3", "v1.0.0", "v0.3.9", false, ""},
		{"1.0 refuses 0.2", "v1.0.0", "v0.2.0", true, "accepts agents v0.3.x and v1.0.x"},
		{"1.1 accepts 1.0", "v1.1.0", "v1.0.9", false, ""},
		{"1.1 accepts 1.1 dev", "v1.1.0-dev", "v1.1.0-dev", false, ""},
		{"1.1 refuses 0.3", "v1.1.0", "v0.3.9", true, "accepts agents v1.0.x and v1.1.x"},
		{"1.2 accepts 1.1", "v1.2.0", "v1.1.9", false, ""},
		{"1.2 refuses 1.0", "v1.2.0", "v1.0.9", true, "accepts agents v1.1.x and v1.2.x"},
		{"1.3 accepts 1.2", "v1.3.0", "v1.2.9", false, ""},
		{"1.3 accepts 1.3 dev", "v1.3.0-dev", "v1.3.0-dev", false, ""},
		{"1.3 refuses 1.1", "v1.3.0", "v1.1.9", true, "accepts agents v1.2.x and v1.3.x"},
		{"1.0 refuses newer minor", "v1.0.0", "v1.1.0", true, "newer than control plane"},
		{"0.3 accepts 0.2", "v0.3.0", "v0.2.5", false, ""},
		{"0.3 refuses 1.0 agent", "v0.3.0", "v1.0.0", true, "accepts agents v0.2.x and v0.3.x"},
		{"0.3 refuses 0.1", "v0.3.0", "v0.1.0", true, "upgrade the node agent"},
		{"unparseable agent", "v1.0.0", "test", true, "not a semantic version"},
		{"unparseable control plane", "devel", "v1.0.0", true, "control plane devel"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckAgent(tc.controlPlane, tc.agent)
			if tc.wantErr && err == nil {
				t.Fatalf("expected refusal")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected refusal: %v", err)
			}
			if tc.wantErr && !contains(err.Error(), tc.wantText) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.wantText)
			}
			if tc.wantErr && !contains(err.Error(), tc.agent) && tc.agent != "test" && tc.name != "unparseable control plane" {
				t.Errorf("error %q does not name the agent version %s", err, tc.agent)
			}
		})
	}
}

func TestParseVersion(t *testing.T) {
	valid := map[string]Version{
		"v1.0.0":        {Major: 1, Minor: 0},
		"v1.0.0-dev":    {Major: 1, Minor: 0},
		"1.2.3+build.4": {Major: 1, Minor: 2},
		"v0.3":          {Major: 0, Minor: 3},
		"v10.20.30":     {Major: 10, Minor: 20},
	}
	for raw, want := range valid {
		got, err := Parse(raw)
		if err != nil {
			t.Errorf("Parse(%q): %v", raw, err)
			continue
		}
		if got.Major != want.Major || got.Minor != want.Minor {
			t.Errorf("Parse(%q) = %d.%d, want %d.%d", raw, got.Major, got.Minor, want.Major, want.Minor)
		}
	}
	for _, raw := range []string{"", "devel", "v1", "v1.x", "v-1.0.0", "v1.0.0.1"} {
		if _, err := Parse(raw); err == nil {
			t.Errorf("Parse(%q) succeeded, want error", raw)
		}
	}
}

func TestCheckHostAPI(t *testing.T) {
	for _, ok := range []string{"", "v1"} {
		if err := CheckHostAPI(ok); err != nil {
			t.Errorf("CheckHostAPI(%q) = %v", ok, err)
		}
	}
	err := CheckHostAPI("v2")
	if err == nil || !contains(err.Error(), `host API "v2"`) || !contains(err.Error(), "supported: v1") {
		t.Fatalf("CheckHostAPI(v2) = %v", err)
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
