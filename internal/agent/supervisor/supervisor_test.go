package supervisor

import (
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
)

var defaults = BackoffDefaults{Base: 5 * time.Second, Max: 5 * time.Minute}

func TestRestartDelayBacksOffExponentially(t *testing.T) {
	policy := v1alpha1.RestartPolicy{Policy: v1alpha1.RestartAlways}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second}
	for attempts := int32(0); attempts < int32(len(want)); attempts++ {
		delay, allowed := RestartDelay(policy, attempts, defaults)
		if !allowed {
			t.Fatalf("attempts=%d: restart was not allowed", attempts)
		}
		if delay != want[attempts] {
			t.Errorf("attempts=%d: delay = %s, want %s", attempts, delay, want[attempts])
		}
	}
}

func TestRestartDelayHonoursCap(t *testing.T) {
	policy := v1alpha1.RestartPolicy{
		Policy:            v1alpha1.RestartAlways,
		BackoffSeconds:    2,
		MaxBackoffSeconds: 10,
	}
	delay, allowed := RestartDelay(policy, 10, defaults)
	if !allowed {
		t.Fatal("restart was not allowed")
	}
	if delay != 10*time.Second {
		t.Errorf("delay = %s, want the 10s cap", delay)
	}
}

func TestRestartDelayGivesUp(t *testing.T) {
	policy := v1alpha1.RestartPolicy{Policy: v1alpha1.RestartAlways, MaxAttempts: 3}
	if _, allowed := RestartDelay(policy, 2, defaults); !allowed {
		t.Error("attempt 2 of 3 should be allowed")
	}
	if delay, allowed := RestartDelay(policy, 3, defaults); allowed {
		t.Errorf("attempt 3 of 3 should be refused, got delay %s", delay)
	}
}

func TestRestartDelayNeverPolicy(t *testing.T) {
	policy := v1alpha1.RestartPolicy{Policy: v1alpha1.RestartNever}
	if _, allowed := RestartDelay(policy, 0, defaults); allowed {
		t.Error("RestartNever must not schedule a restart")
	}
}

func TestShouldRestart(t *testing.T) {
	tests := []struct {
		policy   v1alpha1.RestartPolicyType
		exitCode int32
		want     bool
	}{
		{v1alpha1.RestartAlways, 0, true},
		{v1alpha1.RestartAlways, 1, true},
		{v1alpha1.RestartOnFailure, 0, false},
		{v1alpha1.RestartOnFailure, 137, true},
		{v1alpha1.RestartNever, 0, false},
		{v1alpha1.RestartNever, 1, false},
		{"", 1, true}, // unset means the default policy, Always
	}
	for _, tc := range tests {
		if got := ShouldRestart(tc.policy, tc.exitCode); got != tc.want {
			t.Errorf("ShouldRestart(%q, %d) = %v, want %v", tc.policy, tc.exitCode, got, tc.want)
		}
	}
}

func TestNewRequiresRuntimesAndDataDir(t *testing.T) {
	if _, err := New(Options{DataDir: "/tmp/x"}); err == nil {
		t.Error("New accepted a supervisor without runtimes")
	}
}

func TestDeadDefaultsBackoffIsUsable(t *testing.T) {
	// A policy that sets no backoff at all must still produce a sane delay.
	delay, allowed := RestartDelay(v1alpha1.RestartPolicy{}, 0, BackoffDefaults{})
	if !allowed || delay != DefaultRestartBackoff {
		t.Errorf("delay = %s (allowed=%v), want %s", delay, allowed, DefaultRestartBackoff)
	}
}
