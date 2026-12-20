package content

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sodinq/territory/api/v1"
)

// Stager downloads content into the shared artifact cache and writes it into work directories.
type Stager struct {
	Client *http.Client

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func New() *Stager {
	return &Stager{Client: &http.Client{}, locks: map[string]*sync.Mutex{}}
}

type stagedSource struct {
	rel    string
	text   string
	cache  string
	sha256 string
	sha512 string
}

// Stage verifies and stages files (relative to workDir) and plugins (under plugins/).
func (s *Stager) Stage(ctx context.Context, artifactDir, workDir string, files, plugins []v1.ContentFile) error {
	if err := v1.ValidateContent(files, plugins); err != nil {
		return err
	}
	if len(files) == 0 && len(plugins) == 0 {
		return nil
	}
	root, err := filepath.Abs(workDir)
	if err != nil {
		return fmt.Errorf("content: resolve work directory: %w", err)
	}
	if info, err := os.Lstat(root); err != nil {
		return fmt.Errorf("content: work directory %s: %w", root, err)
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("content: work directory %s must be a real directory, not a symlink", root)
	}
	entries := make([]v1.ContentFile, 0, len(files)+len(plugins))
	entries = append(entries, files...)
	entries = append(entries, plugins...)
	pluginOffset := len(files)
	sources := make([]stagedSource, 0, len(entries))
	for i, entry := range entries {
		plugin := i >= pluginOffset
		source, err := s.resolve(ctx, artifactDir, entry, plugin)
		if err != nil {
			return err
		}
		sources = append(sources, source)
	}
	for _, source := range sources {
		if err := stageOne(root, source); err != nil {
			return err
		}
	}
	return nil
}

func (s *Stager) resolve(ctx context.Context, artifactDir string, entry v1.ContentFile, plugin bool) (stagedSource, error) {
	rel := entry.Path
	if plugin {
		rel = "plugins/" + rel
	}
	source := stagedSource{rel: rel, sha256: entry.SHA256, sha512: entry.SHA512}
	if entry.URL == "" {
		source.text = entry.Text
		return source, nil
	}
	if artifactDir == "" {
		return stagedSource{}, errors.New("content: artifact directory is required for remote content")
	}
	cache, err := s.fetch(ctx, artifactDir, entry)
	if err != nil {
		return stagedSource{}, fmt.Errorf("content: %s: %w", entry.Path, err)
	}
	source.cache = cache
	return source, nil
}

func (s *Stager) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return http.DefaultClient
}

func (s *Stager) lock(key string) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locks == nil {
		s.locks = map[string]*sync.Mutex{}
	}
	lock := s.locks[key]
	if lock == nil {
		lock = &sync.Mutex{}
		s.locks[key] = lock
	}
	lock.Lock()
	return lock.Unlock
}

func (s *Stager) fetch(ctx context.Context, artifactDir string, entry v1.ContentFile) (string, error) {
	cacheDir := filepath.Join(artifactDir, "content")
	if err := os.MkdirAll(cacheDir, 0o750); err != nil {
		return "", fmt.Errorf("create content cache: %w", err)
	}
	cacheKey := entry.SHA256
	if cacheKey == "" {
		cacheKey = entry.SHA512
	}
	path := filepath.Join(cacheDir, cacheKey)
	unlock := s.lock(cacheKey)
	defer unlock()
	if ok, err := cacheValid(path, entry); err != nil {
		return "", err
	} else if ok {
		return path, nil
	} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("remove corrupt cache entry: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, entry.URL, nil)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}
	response, err := s.client().Do(request)
	if err != nil {
		return "", fmt.Errorf("download: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download: server returned %s", response.Status)
	}
	if response.ContentLength > v1.MaxRemoteContentBytes {
		return "", fmt.Errorf("download: content is larger than %d bytes", v1.MaxRemoteContentBytes)
	}
	temp, err := os.CreateTemp(cacheDir, ".download-*")
	if err != nil {
		return "", fmt.Errorf("create cache temp: %w", err)
	}
	tempPath := temp.Name()
	cleanup := func() { _ = temp.Close(); _ = os.Remove(tempPath) }
	hasher256 := sha256.New()
	hasher512 := sha512.New()
	written, copyErr := io.Copy(io.MultiWriter(temp, hasher256, hasher512), io.LimitReader(response.Body, v1.MaxRemoteContentBytes+1))
	if copyErr != nil {
		cleanup()
		return "", fmt.Errorf("download: %w", copyErr)
	}
	if written > v1.MaxRemoteContentBytes {
		cleanup()
		return "", fmt.Errorf("download: content is larger than %d bytes", v1.MaxRemoteContentBytes)
	}
	digest256 := hex.EncodeToString(hasher256.Sum(nil))
	if entry.SHA256 != "" && digest256 != entry.SHA256 {
		cleanup()
		return "", fmt.Errorf("download: sha256 mismatch: expected %s, got %s", entry.SHA256, digest256)
	}
	digest512 := hex.EncodeToString(hasher512.Sum(nil))
	if entry.SHA512 != "" && digest512 != entry.SHA512 {
		cleanup()
		return "", fmt.Errorf("download: sha512 mismatch: expected %s, got %s", entry.SHA512, digest512)
	}
	if err := temp.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("download: sync: %w", err)
	}
	if err := temp.Chmod(0o644); err != nil {
		cleanup()
		return "", fmt.Errorf("download: set permissions: %w", err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempPath)
		return "", fmt.Errorf("download: close: %w", err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		if ok, verifyErr := cacheValid(path, entry); verifyErr == nil && ok {
			_ = os.Remove(tempPath)
			return path, nil
		}
		_ = os.Remove(tempPath)
		return "", fmt.Errorf("store cache entry: %w", err)
	}
	return path, nil
}

func cacheValid(path string, entry v1.ContentFile) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat cache entry: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, nil
	}
	if info.Size() > v1.MaxRemoteContentBytes {
		return false, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return false, fmt.Errorf("open cache entry: %w", err)
	}
	defer file.Close()
	hasher256 := sha256.New()
	hasher512 := sha512.New()
	written, err := io.Copy(io.MultiWriter(hasher256, hasher512), io.LimitReader(file, v1.MaxRemoteContentBytes+1))
	if err != nil {
		return false, fmt.Errorf("hash cache entry: %w", err)
	}
	if written > v1.MaxRemoteContentBytes {
		return false, nil
	}
	if entry.SHA256 != "" && hex.EncodeToString(hasher256.Sum(nil)) != entry.SHA256 {
		return false, nil
	}
	if entry.SHA512 != "" && hex.EncodeToString(hasher512.Sum(nil)) != entry.SHA512 {
		return false, nil
	}
	return true, nil
}

func stageOne(root string, source stagedSource) error {
	target, err := safeTarget(root, source.rel)
	if err != nil {
		return err
	}
	if err := ensureParent(root, target); err != nil {
		return err
	}
	if err := checkDestination(target); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(target), ".territory-content-*")
	if err != nil {
		return fmt.Errorf("content: create temp for %s: %w", source.rel, err)
	}
	tempPath := temp.Name()
	cleanup := func() { _ = temp.Close(); _ = os.Remove(tempPath) }
	var reader io.Reader
	if source.cache != "" {
		file, err := os.Open(source.cache)
		if err != nil {
			cleanup()
			return fmt.Errorf("content: open cache for %s: %w", source.rel, err)
		}
		defer file.Close()
		reader = file
	} else {
		if len(source.text) > v1.MaxInlineContentBytes {
			cleanup()
			return fmt.Errorf("content: %s: text is larger than %d bytes", source.rel, v1.MaxInlineContentBytes)
		}
		reader = bytes.NewReader([]byte(source.text))
	}
	hasher256 := sha256.New()
	hasher512 := sha512.New()
	limit := int64(v1.MaxRemoteContentBytes)
	if source.cache == "" {
		limit = int64(v1.MaxInlineContentBytes)
	}
	written, err := io.Copy(io.MultiWriter(temp, hasher256, hasher512), io.LimitReader(reader, limit+1))
	if err != nil {
		cleanup()
		return fmt.Errorf("content: write %s: %w", source.rel, err)
	}
	if written > limit {
		cleanup()
		return fmt.Errorf("content: %s is larger than %d bytes", source.rel, limit)
	}
	if source.sha256 != "" {
		if digest := hex.EncodeToString(hasher256.Sum(nil)); digest != source.sha256 {
			cleanup()
			return fmt.Errorf("content: %s: sha256 mismatch: expected %s, got %s", source.rel, source.sha256, digest)
		}
	}
	if source.sha512 != "" {
		if digest := hex.EncodeToString(hasher512.Sum(nil)); digest != source.sha512 {
			cleanup()
			return fmt.Errorf("content: %s: sha512 mismatch: expected %s, got %s", source.rel, source.sha512, digest)
		}
	}
	if err := temp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("content: sync %s: %w", source.rel, err)
	}
	if err := temp.Chmod(0o644); err != nil {
		cleanup()
		return fmt.Errorf("content: chmod %s: %w", source.rel, err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("content: close %s: %w", source.rel, err)
	}
	if err := checkDestination(target); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	if err := os.Rename(tempPath, target); err != nil {
		if removeErr := os.Remove(target); removeErr != nil && !os.IsNotExist(removeErr) {
			_ = os.Remove(tempPath)
			return fmt.Errorf("content: replace %s: %w", source.rel, err)
		}
		if err := os.Rename(tempPath, target); err != nil {
			_ = os.Remove(tempPath)
			return fmt.Errorf("content: replace %s: %w", source.rel, err)
		}
	}
	return nil
}

func safeTarget(root, rel string) (string, error) {
	parts := strings.Split(rel, "/")
	all := make([]string, 0, len(parts)+1)
	all = append(all, root)
	all = append(all, parts...)
	target := filepath.Join(all...)
	check, err := filepath.Rel(root, target)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(os.PathSeparator)) || filepath.IsAbs(check) {
		return "", fmt.Errorf("content: path %q escapes work directory", rel)
	}
	return target, nil
}

func ensureParent(root, target string) error {
	rel, err := filepath.Rel(root, filepath.Dir(target))
	if err != nil {
		return fmt.Errorf("content: resolve parent of %s: %w", target, err)
	}
	current := root
	for part := range strings.SplitSeq(rel, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(current, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
				return fmt.Errorf("content: create directory %s: %w", current, err)
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return fmt.Errorf("content: inspect directory %s: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("content: refusing symlinked directory %s", current)
		}
		if !info.IsDir() {
			return fmt.Errorf("content: %s is not a directory", current)
		}
	}
	return nil
}

func checkDestination(target string) error {
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("content: inspect destination %s: %w", target, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("content: refusing symlinked destination %s", target)
	}
	if info.IsDir() {
		return fmt.Errorf("content: destination %s is a directory", target)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("content: destination %s is not a regular file", target)
	}
	return nil
}
