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

	"github.com/sodinq/territory/api/v1alpha1"
)

// DefaultDir is where the control plane keeps installed packages unless
// cluster.hcl or --extensions-dir says otherwise.
const DefaultDir = "/var/lib/territory/extensions"

// MaxPackageBytes bounds one package upload: an extension is a binary and a
// few files, not a data dump.
const MaxPackageBytes = 64 << 20

var (
	// ErrInvalid marks a package the store refuses: bad manifest, unsafe
	// file name, missing entrypoint.
	ErrInvalid       = errors.New("extension: invalid package")
	ErrVersionExists = errors.New("extension: version already installed with different content")
	ErrNotInstalled  = errors.New("extension: not installed")
)

var versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]*$`)

// ResolveEntrypoint finds the entrypoint file in dir. The manifest names a
// platform-neutral file; on Windows an executable needs its .exe suffix, so a
// package built for Windows carries <entrypoint>.exe next to extension.hcl.
func ResolveEntrypoint(dir, entrypoint string) string {
	path := filepath.Join(dir, entrypoint)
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

// Store keeps installed packages on disk: <dir>/<id>/<version>/, each holding
// extension.hcl, the entrypoint and every other file of the package. One
// directory per version is kept after an upgrade so a rollback is a re-install
// of what is already there.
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

// VersionDir is where one installed version lives.
func (s *Store) VersionDir(id, version string) string {
	return filepath.Join(s.dir, id, version)
}

// Versions lists the installed versions of an extension, sorted.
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

// Remove deletes every installed version of an extension.
func (s *Store) Remove(id string) error {
	if err := v1alpha1.ValidateName(id); err != nil {
		return invalidf("id: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(s.dir, id)); err != nil {
		return fmt.Errorf("extension: remove %s: %w", id, err)
	}
	return nil
}

// Installed reports a version now present in the store.
type Installed struct {
	ID         string
	Version    string
	Dir        string
	Entrypoint string
	// Checksum is the SHA-256 of the entrypoint file.
	Checksum string
	// Identical is set when the store already held this version with the
	// same entrypoint, so nothing was written.
	Identical bool
}

// PackageFile is one file of a stored package.
type PackageFile struct {
	Name string
	Data []byte
}

// Package is one installed version read back from disk.
type Package struct {
	ID       string
	Version  string
	Manifest []byte
	Files    []PackageFile
}

// Read loads one installed version so it can be handed to another host. A
// version that is not on disk is ErrNotInstalled.
func (s *Store) Read(id, version string) (*Package, error) {
	if err := v1alpha1.ValidateName(id); err != nil {
		return nil, invalidf("id: %v", err)
	}
	if !versionPattern.MatchString(version) {
		return nil, invalidf("version %q must be letters, digits, dots, plus or minus", version)
	}
	dir := s.VersionDir(id, version)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s %s", ErrNotInstalled, id, version)
		}
		return nil, err
	}
	pkg := &Package{ID: id, Version: version}
	total := 0
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		total += len(data)
		if total > MaxPackageBytes {
			return nil, invalidf("package %s %s is larger than %d bytes", id, version, MaxPackageBytes)
		}
		if entry.Name() == ManifestFileName {
			pkg.Manifest = data
			continue
		}
		pkg.Files = append(pkg.Files, PackageFile{Name: entry.Name(), Data: data})
	}
	if len(pkg.Manifest) == 0 {
		return nil, invalidf("package %s %s has no %s", id, version, ManifestFileName)
	}
	slices.SortFunc(pkg.Files, func(a, b PackageFile) int { return strings.Compare(a.Name, b.Name) })
	return pkg, nil
}

// Staging is a package being written under the store: files land in a
// temporary directory next to the version directory and the whole thing
// appears under <id>/<version> in one rename when Commit succeeds.
type Staging struct {
	store   *Store
	id      string
	version string
	dir     string
	done    bool
}

// Begin opens a staging directory for one package upload. The caller must
// finish with Commit or Abort.
func (s *Store) Begin(id, version string) (*Staging, error) {
	if err := v1alpha1.ValidateName(id); err != nil {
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

// WriteFile stores one file of the package. Names must be plain file names:
// the package layout is flat, which is also what keeps a package from landing
// files outside its directory.
func (st *Staging) WriteFile(name string, content io.Reader, mode fs.FileMode) error {
	if st.done {
		return errors.New("extension: staging directory is closed")
	}
	if err := checkFileName(name); err != nil {
		return invalidf("%v", err)
	}
	if name == ManifestFileName {
		return invalidf("%s is written from the manifest, not as a package file", ManifestFileName)
	}
	path := filepath.Join(st.dir, name)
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

// Commit makes the staged files a version. manifestSrc is stored as the
// package's extension.hcl. entrypoint is marked executable and hashed.
func (st *Staging) Commit(manifestSrc []byte, entrypoint string) (Installed, error) {
	if st.done {
		return Installed{}, errors.New("extension: staging directory is closed")
	}
	if err := checkFileName(entrypoint); err != nil {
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
	checksum, err := fileChecksum(entrypointPath)
	if err != nil {
		return Installed{}, err
	}
	if err := os.WriteFile(filepath.Join(st.dir, ManifestFileName), manifestSrc, 0o644); err != nil {
		return Installed{}, fmt.Errorf("extension: write manifest: %w", err)
	}
	if err := os.Chmod(entrypointPath, 0o755); err != nil {
		return Installed{}, fmt.Errorf("extension: mark entrypoint executable: %w", err)
	}

	st.store.mu.Lock()
	defer st.store.mu.Unlock()
	finalDir := st.store.VersionDir(st.id, st.version)
	if _, err := os.Stat(finalDir); err == nil {
		existingEntrypoint := ResolveEntrypoint(finalDir, entrypoint)
		existingChecksum, err := fileChecksum(existingEntrypoint)
		if err != nil {
			return Installed{}, fmt.Errorf("extension: version %s/%s exists but its entrypoint cannot be read: %w", st.id, st.version, err)
		}
		st.abortLocked()
		if existingChecksum != checksum {
			return Installed{}, fmt.Errorf("%w: %s %s", ErrVersionExists, st.id, st.version)
		}
		return Installed{
			ID:         st.id,
			Version:    st.version,
			Dir:        finalDir,
			Entrypoint: entrypoint,
			Checksum:   checksum,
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
	}, nil
}

// Abort throws the staged files away.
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

// checkFileName accepts one flat file name: no separators, no traversal, no
// hidden files.
func checkFileName(name string) error {
	switch {
	case name == "":
		return errors.New("file name must not be empty")
	case name == "." || name == "..":
		return fmt.Errorf("file name %q is not a file", name)
	case strings.HasPrefix(name, "."):
		return fmt.Errorf("file name %q must not start with a dot", name)
	case strings.ContainsAny(name, `/\:`):
		return fmt.Errorf("file name %q must be a plain file name; subdirectories are not supported", name)
	case strings.ContainsRune(name, 0):
		return fmt.Errorf("file name %q contains a NUL byte", name)
	}
	return nil
}

func fileChecksum(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
