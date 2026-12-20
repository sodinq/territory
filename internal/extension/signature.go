package extension

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
)

const SignatureDomain = "territory-extension-v1\n"

type Verification struct {
	RequireSignature bool
	TrustedKeys      []ed25519.PublicKey
}

// SignPackage returns the base64 ed25519 signature over the package digest.
func SignPackage(privateKey ed25519.PrivateKey, digest string) string {
	message := append([]byte(SignatureDomain), digest...)
	return base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, message))
}

func DecodeSignature(text string) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil {
		return nil, fmt.Errorf("signature is not valid base64: %w", err)
	}
	if len(decoded) != ed25519.SignatureSize {
		return nil, fmt.Errorf("signature must be %d bytes, got %d", ed25519.SignatureSize, len(decoded))
	}
	return decoded, nil
}

// CheckPackage validates a signature against the optional trust policy and returns the matched signer.
func CheckPackage(policy *Verification, digest, signature string) (signed bool, signerKey string, err error) {
	if strings.TrimSpace(signature) == "" {
		if policy != nil && policy.RequireSignature {
			return false, "", errors.New("extension package is unsigned; this control plane requires signed packages (extensions.require_signature = true)")
		}
		return false, "", nil
	}
	decoded, err := DecodeSignature(signature)
	if err != nil {
		return true, "", fmt.Errorf("invalid package signature: %w", err)
	}
	if policy == nil || len(policy.TrustedKeys) == 0 {
		return true, "", nil
	}
	message := append([]byte(SignatureDomain), digest...)
	for _, key := range policy.TrustedKeys {
		if ed25519.Verify(key, message, decoded) {
			return true, PublicKeySpec(key), nil
		}
	}
	if policy.RequireSignature {
		return true, "", errors.New("extension package signature does not match any key in extensions.trusted_keys")
	}
	return true, "", nil
}

func GenerateKey() (ed25519.PrivateKey, ed25519.PublicKey, error) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate ed25519 key: %w", err)
	}
	return privateKey, publicKey, nil
}

func MarshalPrivateKeyPEM(privateKey ed25519.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		return nil, fmt.Errorf("marshal private key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func ParsePrivateKeyPEM(data []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("private key must be a PEM PKCS#8 block (PRIVATE KEY)")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not an ed25519 key")
	}
	return key, nil
}

func MarshalPublicKeyPEM(publicKey ed25519.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(publicKey)
	if err != nil {
		return nil, fmt.Errorf("marshal public key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

func PublicKeySpec(publicKey ed25519.PublicKey) string {
	return "base64:" + base64.StdEncoding.EncodeToString(publicKey)
}

// LoadTrustedKeys resolves config entries given as base64 raw public keys or file paths.
func LoadTrustedKeys(entries []string) ([]ed25519.PublicKey, error) {
	keys := make([]ed25519.PublicKey, 0, len(entries))
	for _, entry := range entries {
		key, err := parseTrustedKey(strings.TrimSpace(entry))
		if err != nil {
			return nil, fmt.Errorf("extensions.trusted_keys entry %q: %w", entry, err)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func parseTrustedKey(entry string) (ed25519.PublicKey, error) {
	if entry == "" {
		return nil, errors.New("must not be empty")
	}
	if encoded, ok := strings.CutPrefix(entry, "base64:"); ok {
		return decodeRawPublicKey(encoded)
	}
	data, err := os.ReadFile(entry)
	if err != nil {
		if key, decodeErr := decodeRawPublicKey(entry); decodeErr == nil {
			return key, nil
		}
		return nil, fmt.Errorf("read key file or use base64:<raw 32-byte key>: %w", err)
	}
	text := strings.TrimSpace(string(data))
	if strings.HasPrefix(text, "-----BEGIN") {
		block, _ := pem.Decode(data)
		if block == nil || block.Type != "PUBLIC KEY" {
			return nil, errors.New("public key file must contain a PEM PUBLIC KEY block")
		}
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse public key: %w", err)
		}
		key, ok := parsed.(ed25519.PublicKey)
		if !ok {
			return nil, errors.New("public key is not an ed25519 key")
		}
		return key, nil
	}
	if key, err := decodeRawPublicKey(text); err == nil {
		return key, nil
	}
	return nil, errors.New("key file must contain a PEM PUBLIC KEY or base64-encoded raw 32-byte ed25519 public key")
}

func decodeRawPublicKey(encoded string) (ed25519.PublicKey, error) {
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("invalid base64 public key: %w", err)
	}
	if len(decoded) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("public key must be %d bytes, got %d", ed25519.PublicKeySize, len(decoded))
	}
	return ed25519.PublicKey(decoded), nil
}
