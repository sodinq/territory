package worlds

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	ErrNotFound = errors.New("worlds: snapshot payload not found")
	ErrDigest   = errors.New("worlds: digest mismatch")
	ErrSize     = errors.New("worlds: size mismatch")
)

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type Store struct {
	dir string
}

func New(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("worlds: directory is required")
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("worlds: resolve %s: %w", dir, err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("worlds: create %s: %w", absolute, err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return nil, fmt.Errorf("worlds: stat %s: %w", absolute, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("worlds: %s is not a directory", absolute)
	}
	return &Store{dir: absolute}, nil
}

func (s *Store) Dir() string { return s.dir }

func ValidateDigest(digest string) error {
	if !digestPattern.MatchString(digest) {
		return fmt.Errorf("worlds: digest %q must be 64 lowercase hex characters", digest)
	}
	return nil
}

func (s *Store) blobPath(digest string) (string, error) {
	if err := ValidateDigest(digest); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, digest), nil
}

// Put verifies size and digest, then atomically installs or dedupes the blob.
func (s *Store) Put(ctx context.Context, expectedSHA string, size int64, reader io.Reader) (bool, error) {
	blob, err := s.blobPath(expectedSHA)
	if err != nil {
		return false, err
	}
	if size <= 0 {
		return false, fmt.Errorf("%w: size must be positive", ErrSize)
	}
	if info, statErr := os.Stat(blob); statErr == nil {
		if info.Size() != size {
			return false, fmt.Errorf("%w: existing blob has %d bytes, want %d", ErrSize, info.Size(), size)
		}
		return true, nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return false, fmt.Errorf("worlds: stat %s: %w", blob, statErr)
	}
	temp, err := os.CreateTemp(s.dir, ".upload-*")
	if err != nil {
		return false, fmt.Errorf("worlds: create temp upload: %w", err)
	}
	tempName := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempName)
	}()
	if err := temp.Chmod(0o600); err != nil {
		return false, fmt.Errorf("worlds: chmod temp upload: %w", err)
	}
	hasher := sha256.New()
	limited := io.LimitReader(ctxReader{ctx: ctx, reader: reader}, size+1)
	written, err := io.Copy(io.MultiWriter(temp, hasher), limited)
	if err != nil {
		return false, fmt.Errorf("worlds: receive snapshot: %w", err)
	}
	if written != size {
		return false, fmt.Errorf("%w: received %d bytes, declared %d", ErrSize, written, size)
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != expectedSHA {
		return false, fmt.Errorf("%w: got %s, declared %s", ErrDigest, actual, expectedSHA)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := temp.Sync(); err != nil {
		return false, fmt.Errorf("worlds: sync snapshot: %w", err)
	}
	if err := temp.Close(); err != nil {
		return false, fmt.Errorf("worlds: close snapshot: %w", err)
	}
	if err := os.Rename(tempName, blob); err != nil {
		if info, statErr := os.Stat(blob); statErr == nil && info.Size() == size {
			return true, nil
		}
		return false, fmt.Errorf("worlds: install snapshot: %w", err)
	}
	return false, nil
}

func (s *Store) Open(digest string) (io.ReadCloser, int64, error) {
	blob, err := s.blobPath(digest)
	if err != nil {
		return nil, 0, err
	}
	file, err := os.Open(blob)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, fmt.Errorf("%w: %s", ErrNotFound, digest)
		}
		return nil, 0, fmt.Errorf("worlds: open %s: %w", digest, err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, fmt.Errorf("worlds: stat %s: %w", digest, err)
	}
	return file, info.Size(), nil
}

func (s *Store) Stat(digest string) (int64, error) {
	blob, err := s.blobPath(digest)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(blob)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("%w: %s", ErrNotFound, digest)
		}
		return 0, fmt.Errorf("worlds: stat %s: %w", digest, err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("worlds: %s is not a regular file", digest)
	}
	return info.Size(), nil
}

func (s *Store) Contains(digest string) bool {
	blob, err := s.blobPath(digest)
	if err != nil {
		return false
	}
	info, err := os.Stat(blob)
	return err == nil && info.Mode().IsRegular()
}

func (s *Store) Delete(digest string) error {
	blob, err := s.blobPath(digest)
	if err != nil {
		return err
	}
	if err := os.Remove(blob); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("worlds: delete %s: %w", digest, err)
	}
	return nil
}

type ctxReader struct {
	ctx    context.Context
	reader io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	default:
		return c.reader.Read(p)
	}
}
