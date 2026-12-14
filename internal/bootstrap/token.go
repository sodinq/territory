package bootstrap

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
)

// Token format: "<id>.<secret>". The id names the BootstrapToken object, so a
// joining node needs no lookup by hash; only the hash of the whole token is
// stored, so a leaked etcd snapshot cannot join a node.
const (
	idLength     = 6
	secretLength = 16
)

var encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// New mints a token and returns its plaintext and stored form.
func New() (plaintext, name, hash string, err error) {
	id, err := randomString(idLength)
	if err != nil {
		return "", "", "", err
	}
	secret, err := randomString(secretLength)
	if err != nil {
		return "", "", "", err
	}
	plaintext = id + "." + secret
	return plaintext, id, Hash(plaintext), nil
}

// Hash is the stored representation of a token.
func Hash(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// Name extracts the object name from a plaintext token.
func Name(plaintext string) (string, error) {
	id, secret, found := strings.Cut(plaintext, ".")
	if !found || len(id) != idLength || len(secret) != secretLength {
		return "", fmt.Errorf("bootstrap: token is malformed, want %d characters, a dot and %d characters", idLength, secretLength)
	}
	for _, r := range id {
		letter := r >= 'a' && r <= 'z'
		digit := r >= '2' && r <= '7'
		if !letter && !digit {
			return "", errors.New("bootstrap: token id must be lowercase base32")
		}
	}
	return id, nil
}

// Validate checks a presented token against its stored object.
func Validate(stored *v1alpha1.BootstrapToken, plaintext string, usage v1alpha1.BootstrapTokenUsage, now time.Time) error {
	if stored == nil {
		return errors.New("bootstrap: token not found")
	}
	if stored.Spec.Revoked {
		return fmt.Errorf("bootstrap: token %q has been revoked", stored.Name)
	}
	if stored.Spec.ExpiresAt != nil && now.After(stored.Spec.ExpiresAt.Time) {
		return fmt.Errorf("bootstrap: token %q expired at %s", stored.Name, stored.Spec.ExpiresAt.Format(time.RFC3339))
	}
	if !allowsUsage(stored, usage) {
		return fmt.Errorf("bootstrap: token %q is not valid for %s", stored.Name, usage)
	}
	if stored.Status.Uses > 0 && stored.Spec.NodeName != "" {
		return fmt.Errorf("bootstrap: token %q is single-use and was already redeemed by %q", stored.Name, stored.Status.UsedBy)
	}
	if Hash(plaintext) != stored.Spec.TokenHash {
		return fmt.Errorf("bootstrap: token %q does not match its stored hash", stored.Name)
	}
	return nil
}

func allowsUsage(stored *v1alpha1.BootstrapToken, usage v1alpha1.BootstrapTokenUsage) bool {
	if len(stored.Spec.Usages) == 0 {
		return usage == v1alpha1.UsageJoinAgent
	}
	return slices.Contains(stored.Spec.Usages, usage)
}

func randomString(length int) (string, error) {
	buf := make([]byte, (length*5+7)/8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("bootstrap: read randomness: %w", err)
	}
	return strings.ToLower(encoding.EncodeToString(buf))[:length], nil
}
