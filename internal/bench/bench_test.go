package bench

import "testing"

func TestSmokeEnvelope(t *testing.T) {
	report, err := Run(t.Context(), SmokeConfig())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !report.Passed {
		t.Fatalf("smoke benchmark failed envelope: %+v", report.Failed())
	}
}

func TestReportMarkdownContainsChecks(t *testing.T) {
	report, err := Run(t.Context(), SmokeConfig())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	rendered := RenderMarkdown(report)
	for _, want := range []string{"api_create_p99", "watch_fanout", "Envelope checks", "PASS"} {
		if !contains(rendered, want) {
			t.Errorf("markdown lacks %q:\n%s", want, rendered)
		}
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
