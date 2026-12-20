package extension

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSigningKeyPEMAndTrustedKeys(t *testing.T) {
	privateKey, publicKey, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privatePEM, err := MarshalPrivateKeyPEM(privateKey)
	if err != nil {
		t.Fatalf("MarshalPrivateKeyPEM: %v", err)
	}
	parsedPrivate, err := ParsePrivateKeyPEM(privatePEM)
	if err != nil {
		t.Fatalf("ParsePrivateKeyPEM: %v", err)
	}
	if string(parsedPrivate) != string(privateKey) {
		t.Fatal("private key round trip changed key")
	}
	publicPEM, err := MarshalPublicKeyPEM(publicKey)
	if err != nil {
		t.Fatalf("MarshalPublicKeyPEM: %v", err)
	}
	keyFile := filepath.Join(t.TempDir(), "release.pub")
	if err := os.WriteFile(keyFile, publicPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	keys, err := LoadTrustedKeys([]string{PublicKeySpec(publicKey), keyFile})
	if err != nil {
		t.Fatalf("LoadTrustedKeys: %v", err)
	}
	if len(keys) != 2 || string(keys[0]) != string(publicKey) || string(keys[1]) != string(publicKey) {
		t.Fatalf("trusted keys = %x", keys)
	}
	if _, err := LoadTrustedKeys([]string{"not-a-key"}); err == nil {
		t.Fatal("LoadTrustedKeys accepted garbage")
	}
	if _, err := ParsePrivateKeyPEM([]byte("garbage")); err == nil {
		t.Fatal("ParsePrivateKeyPEM accepted garbage")
	}
}

func TestCheckPackagePolicy(t *testing.T) {
	privateKey, publicKey, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	otherPrivate, _, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	signature := SignPackage(privateKey, digest)
	policy := &Verification{RequireSignature: true, TrustedKeys: []ed25519.PublicKey{publicKey}}
	if _, _, err := CheckPackage(nil, digest, signature); err != nil {
		t.Fatalf("unsigned policy nil rejected signed package: %v", err)
	}
	if signed, signer, err := CheckPackage(nil, digest, signature); err != nil || !signed || signer != "" {
		t.Fatalf("no-policy signature = %v %q %v", signed, signer, err)
	}
	if _, _, err := CheckPackage(policy, digest, ""); err == nil || !strings.Contains(err.Error(), "unsigned") {
		t.Fatalf("strict unsigned error = %v", err)
	}
	if signed, signer, err := CheckPackage(policy, digest, signature); err != nil || !signed || signer != PublicKeySpec(publicKey) {
		t.Fatalf("strict valid = %v %q %v", signed, signer, err)
	}
	if _, _, err := CheckPackage(policy, digest, SignPackage(otherPrivate, digest)); err == nil || !strings.Contains(err.Error(), "trusted_keys") {
		t.Fatalf("strict unknown key error = %v", err)
	}
	loose := &Verification{TrustedKeys: []ed25519.PublicKey{publicKey}}
	if signed, signer, err := CheckPackage(loose, digest, SignPackage(otherPrivate, digest)); err != nil || !signed || signer != "" {
		t.Fatalf("loose unknown key = %v %q %v", signed, signer, err)
	}
	if _, _, err := CheckPackage(nil, digest, "not-base64!"); err == nil {
		t.Fatal("malformed signature accepted")
	}
	if _, _, err := CheckPackage(loose, digest, SignPackage(privateKey, digest)); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
}
