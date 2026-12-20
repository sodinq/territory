package extension

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"

	"github.com/sodinq/territory/api/v1"
)

const DefaultDir = "/var/lib/territory/extensions"

const MaxPackageBytes = 64 << 20

var (
	// ErrInvalid marks a package the store refuses: bad manifest, unsafe file name, missing entrypoint.
	ErrInvalid       = errors.New("extension: invalid package")
	ErrVersionExists = errors.New("extension: version already installed with different content")
	ErrNotInstalled  = errors.New("extension: not installed")
)

var versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]*$`)

func ResolveEntrypoint(dir, entrypoint string) string {
	path := filepath.Join(dir, filepath.FromSlash(entrypoint))
	if goruntime.GOOS == "windows" && filepath.Ext(path) == "" {
		if _, err := os.Stat(path + ".exe"); err == nil {
			return path + ".exe"
		}
	}
	return path
}

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

type Store struct {
	dir string
	mu  sync.Mutex
}

func NewStore(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("extension: store directory is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("extension: create store %s: %w", dir, err)
	}
	return &Store{dir: dir}, nil
}

func (s *Store) Dir() string { return s.dir }

func (s *Store) VersionDir(id, version string) string {
	return filepath.Join(s.dir, id, version)
}

func (s *Store) Versions(id string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, id))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	versions := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		versions = append(versions, entry.Name())
	}
	slices.Sort(versions)
	return versions, nil
}

func (s *Store) Remove(id string) error {
	if err := v1.ValidateName(id); err != nil {
		return invalidf("id: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(s.dir, id)); err != nil {
		return fmt.Errorf("extension: remove %s: %w", id, err)
	}
	return nil
}

type Installed struct {
	ID         string
	Version    string
	Dir        string
	Entrypoint string
	Checksum   string
	Signature  string
	Identical  bool
}

type PackageFile struct {
	Name string
	Data []byte
}

type Package struct {
	ID        string
	Version   string
	Manifest  []byte
	Signature string
	Files     []PackageFile
}

// Read loads one installed version so it can be handed to another host.
func (s *Store) Read(id, version string) (*Package, error) {
	if err := v1.ValidateName(id); err != nil {
		return nil, invalidf("id: %v", err)
	}
	if !versionPattern.MatchString(version) {
		return nil, invalidf("version %q must be letters, digits, dots, plus or minus", version)
	}
	dir := s.VersionDir(id, version)
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s %s", ErrNotInstalled, id, version)
		}
		return nil, err
	}
	pkg := &Package{ID: id, Version: version}
	total := 0
	err := filepath.WalkDir(dir, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, current)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if entry.Type()&fs.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return invalidf("package %s %s contains a non-regular file %q", id, version, name)
		}
		data, err := os.ReadFile(current)
		if err != nil {
			return err
		}
		switch name {
		case ManifestFileName:
			pkg.Manifest = data
			return nil
		case SignatureFileName:
			pkg.Signature = strings.TrimSpace(string(data))
			return nil
		}
		if err := ValidatePackagePath(name); err != nil {
			return invalidf("package %s %s: %v", id, version, err)
		}
		total += len(data)
		if total > MaxPackageBytes {
			return invalidf("package %s %s is larger than %d bytes", id, version, MaxPackageBytes)
		}
		pkg.Files = append(pkg.Files, PackageFile{Name: name, Data: data})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(pkg.Manifest) == 0 {
		return nil, invalidf("package %s %s has no %s", id, version, ManifestFileName)
	}
	slices.SortFunc(pkg.Files, func(a, b PackageFile) int { return strings.Compare(a.Name, b.Name) })
	return pkg, nil
}

type Staging struct {
	store   *Store
	id      string
	version string
	dir     string
	done    bool
}

// The caller must finish with Commit or Abort.
func (s *Store) Begin(id, version string) (*Staging, error) {
	if err := v1.ValidateName(id); err != nil {
		return nil, invalidf("id: %v", err)
	}
	if !versionPattern.MatchString(version) {
		return nil, invalidf("version %q must be letters, digits, dots, plus or minus", version)
	}
	parent := filepath.Join(s.dir, id)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, fmt.Errorf("extension: create %s: %w", parent, err)
	}
	dir, err := os.MkdirTemp(parent, ".staging-"+version+"-")
	if err != nil {
		return nil, fmt.Errorf("extension: create staging directory: %w", err)
	}
	return &Staging{store: s, id: id, version: version, dir: dir}, nil
}

func (st *Staging) WriteFile(name string, content io.Reader, mode fs.FileMode) error {
	if st.done {
		return errors.New("extension: staging directory is closed")
	}
	if err := checkPackageFile(name); err != nil {
		return invalidf("%v", err)
	}
	path := filepath.Join(st.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("extension: create directory for %s: %w", name, err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return fmt.Errorf("extension: write %s: %w", name, err)
	}
	_, copyErr := io.Copy(file, content)
	closeErr := file.Close()
	if copyErr != nil {
		return fmt.Errorf("extension: write %s: %w", name, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("extension: write %s: %w", name, closeErr)
	}
	return nil
}

// Digest hashes the staged package plus the manifest that Commit will write.
func (st *Staging) Digest(manifestSrc []byte) (string, error) {
	if st.done {
		return "", errors.New("extension: staging directory is closed")
	}
	return digestStaged(st.dir, manifestSrc)
}

func (st *Staging) Commit(manifestSrc []byte, entrypoint string) (Installed, error) {
	return st.CommitSigned(manifestSrc, entrypoint, "")
}

func (st *Staging) CommitSigned(manifestSrc []byte, entrypoint string, signature string) (Installed, error) {
	if st.done {
		return Installed{}, errors.New("extension: staging directory is closed")
	}
	if err := ValidatePackagePath(entrypoint); err != nil {
		return Installed{}, invalidf("entrypoint: %v", err)
	}
	entrypointPath := ResolveEntrypoint(st.dir, entrypoint)
	info, err := os.Stat(entrypointPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Installed{}, invalidf("package has no entrypoint file %q", entrypoint)
		}
		return Installed{}, fmt.Errorf("extension: stat entrypoint: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Installed{}, invalidf("entrypoint %q is not a regular file", entrypoint)
	}
	signature = strings.TrimSpace(signature)
	if signature != "" {
		if _, err := DecodeSignature(signature); err != nil {
			return Installed{}, invalidf("signature: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(st.dir, ManifestFileName), manifestSrc, 0o644); err != nil {
		return Installed{}, fmt.Errorf("extension: write manifest: %w", err)
	}
	if signature != "" {
		if err := os.WriteFile(filepath.Join(st.dir, SignatureFileName), []byte(signature+"\n"), 0o644); err != nil {
			return Installed{}, fmt.Errorf("extension: write signature: %w", err)
		}
	}
	checksum, err := DigestDirectory(st.dir)
	if err != nil {
		return Installed{}, err
	}
	if err := os.Chmod(entrypointPath, 0o755); err != nil {
		return Installed{}, fmt.Errorf("extension: mark entrypoint executable: %w", err)
	}
	st.store.mu.Lock()
	defer st.store.mu.Unlock()
	finalDir := st.store.VersionDir(st.id, st.version)
	if _, err := os.Stat(finalDir); err == nil {
		existingChecksum, err := DigestDirectory(finalDir)
		if err != nil {
			return Installed{}, fmt.Errorf("extension: version %s/%s exists but cannot be hashed: %w", st.id, st.version, err)
		}
		existingSignature, _ := os.ReadFile(filepath.Join(finalDir, SignatureFileName))
		st.abortLocked()
		if existingChecksum != checksum || strings.TrimSpace(string(existingSignature)) != signature {
			return Installed{}, fmt.Errorf("%w: %s %s", ErrVersionExists, st.id, st.version)
		}
		return Installed{
			ID:         st.id,
			Version:    st.version,
			Dir:        finalDir,
			Entrypoint: entrypoint,
			Checksum:   checksum,
			Signature:  signature,
			Identical:  true,
		}, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Installed{}, err
	}
	if err := os.Rename(st.dir, finalDir); err != nil {
		return Installed{}, fmt.Errorf("extension: install %s %s: %w", st.id, st.version, err)
	}
	st.done = true
	return Installed{
		ID:         st.id,
		Version:    st.version,
		Dir:        finalDir,
		Entrypoint: entrypoint,
		Checksum:   checksum,
		Signature:  signature,
	}, nil
}

func (st *Staging) Abort() {
	st.store.mu.Lock()
	defer st.store.mu.Unlock()
	st.abortLocked()
}

func (st *Staging) abortLocked() {
	if st.done {
		return
	}
	st.done = true
	_ = os.RemoveAll(st.dir)
}

func DigestDirectory(dir string) (string, error) {
	return digestDirectory(dir, nil)
}

func digestStaged(dir string, manifestSrc []byte) (string, error) {
	return digestDirectory(dir, manifestSrc)
}

type digestEntry struct {
	name string
	size int64
	path string
	data []byte
}

func digestDirectory(dir string, manifestSrc []byte) (string, error) {
	var entries []digestEntry
	err := filepath.WalkDir(dir, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, current)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if entry.Type()&fs.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return invalidf("package file %q is not a regular file", name)
		}
		if name == SignatureFileName {
			return nil
		}
		if err := ValidatePackagePath(name); err != nil {
			return invalidf("%v", err)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		entries = append(entries, digestEntry{name: name, size: info.Size(), path: current})
		return nil
	})
	if err != nil {
		return "", err
	}
	if manifestSrc != nil {
		found := false
		for i := range entries {
			if entries[i].name == ManifestFileName {
				entries[i].data = manifestSrc
				entries[i].size = int64(len(manifestSrc))
				entries[i].path = ""
				found = true
				break
			}
		}
		if !found {
			entries = append(entries, digestEntry{name: ManifestFileName, size: int64(len(manifestSrc)), data: manifestSrc})
		}
	}
	slices.SortFunc(entries, func(a, b digestEntry) int { return strings.Compare(a.name, b.name) })
	hash := sha256.New()
	for _, entry := range entries {
		_, _ = fmt.Fprintf(hash, "%s\x00%d\x00", entry.name, entry.size)
		if entry.path != "" {
			file, err := os.Open(entry.path)
			if err != nil {
				return "", err
			}
			_, copyErr := io.Copy(hash, file)
			closeErr := file.Close()
			if copyErr != nil {
				return "", copyErr
			}
			if closeErr != nil {
				return "", closeErr
			}
		} else {
			_, _ = hash.Write(entry.data)
		}
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
