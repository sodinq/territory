package bootstrap

import (
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
)

func wrongSecret(plaintext string) string {
	last := "z"
	if strings.HasSuffix(plaintext, last) {
		last = "a"
	}
	return plaintext[:len(plaintext)-1] + last
}

func newStored(t *testing.T, plaintext string) *v1.BootstrapToken {
	t.Helper()
	name, err := Name(plaintext)
	if err != nil {
		t.Fatalf("Name: %v", err)
	}
	token := &v1.BootstrapToken{}
	token.ObjectMeta.Name = name
	token.Spec.TokenHash = Hash(plaintext)
	token.Spec.Usages = []v1.BootstrapTokenUsage{v1.UsageJoinAgent}
	token.Spec.ExpiresAt = v1.NewTimestamp(time.Now().Add(time.Hour))
	return token
}

func TestNewTokensAreDistinctAndParseable(t *testing.T) {
	seen := map[string]bool{}
	for range 32 {
		plaintext, name, hash, err := New()
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if seen[plaintext] {
			t.Fatalf("duplicate token %q", plaintext)
		}
		seen[plaintext] = true
		if parsed, err := Name(plaintext); err != nil || parsed != name {
			t.Fatalf("Name(%q) = %q, %v; want %q", plaintext, parsed, err, name)
		}
		if hash != Hash(plaintext) || len(hash) != 64 {
			t.Fatalf("hash %q does not match", hash)
		}
	}
}

func TestNameRejectsMalformed(t *testing.T) {
	for _, token := range []string{"", "nodot", "abc.def", "ABCDEF.0123456789abcdef", "abcdef.", ".0123456789abcdef"} {
		if _, err := Name(token); err == nil {
			t.Errorf("Name(%q) accepted a malformed token", token)
		}
	}
}

func TestValidate(t *testing.T) {
	plaintext, _, _, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	now := time.Now()
	tests := []struct {
		name    string
		mutate  func(*v1.BootstrapToken)
		token   string
		usage   v1.BootstrapTokenUsage
		wantErr bool
	}{
		{name: "valid", mutate: func(*v1.BootstrapToken) {}, token: plaintext, usage: v1.UsageJoinAgent},
		{name: "wrong secret", token: wrongSecret(plaintext), usage: v1.UsageJoinAgent, wantErr: true},
		{
			name:    "expired",
			mutate:  func(tok *v1.BootstrapToken) { tok.Spec.ExpiresAt = v1.NewTimestamp(now.Add(-time.Minute)) },
			token:   plaintext,
			usage:   v1.UsageJoinAgent,
			wantErr: true,
		},
		{
			name:    "revoked",
			mutate:  func(tok *v1.BootstrapToken) { tok.Spec.Revoked = true },
			token:   plaintext,
			usage:   v1.UsageJoinAgent,
			wantErr: true,
		},
		{
			name:    "wrong usage",
			token:   plaintext,
			usage:   v1.UsageJoinControlPlane,
			wantErr: true,
		},
		{
			name: "single use already redeemed",
			mutate: func(tok *v1.BootstrapToken) {
				tok.Spec.NodeName = "node-01"
				tok.Status.Uses = 1
				tok.Status.UsedBy = "node-01"
			},
			token:   plaintext,
			usage:   v1.UsageJoinAgent,
			wantErr: true,
		},
		{
			name: "no expiry means it does not expire",
			mutate: func(tok *v1.BootstrapToken) {
				tok.Spec.ExpiresAt = nil
			},
			token: plaintext,
			usage: v1.UsageJoinAgent,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stored := newStored(t, plaintext)
			if tc.mutate != nil {
				tc.mutate(stored)
			}
			token := tc.token
			err := Validate(stored, token, tc.usage, now)
			if tc.wantErr && err == nil {
				t.Fatal("Validate accepted an invalid token")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestValidateMissingToken(t *testing.T) {
	if err := Validate(nil, "", v1.UsageJoinAgent, time.Now()); err == nil {
		t.Error("Validate accepted a nil token")
	}
}
