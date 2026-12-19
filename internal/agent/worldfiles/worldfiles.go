package worldfiles

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/agent/runtime/minecraft"
)

var (
	ErrNoWorldDirs   = errors.New("worldfiles: no world directories under the allocation working directory")
	ErrWorldExists   = errors.New("worldfiles: world data already exists in the working directory")
	ErrUnsafeArchive = errors.New("worldfiles: unsafe archive entry")
	ErrArchiveDigest = errors.New("worldfiles: archive digest mismatch")
	ErrArchiveSize   = errors.New("worldfiles: archive size mismatch")
	ErrMalformedTar  = errors.New("worldfiles: malformed world archive")
)

func WorldNames(workDir string, spec v1.AllocationSpec) ([]string, error) {
	base := minecraft.WorldName(spec)
	if data, err := os.ReadFile(filepath.Join(workDir, minecraft.PropertiesFile)); err == nil {
		if level := strings.TrimSpace(minecraft.ParseProperties(string(data))["level-name"]); level != "" {
			base = level
		}
	}
	if err := validateWorldName(base); err != nil {
		return nil, err
	}
	return []string{base, base + "_nether", base + "_the_end"}, nil
}

func validateWorldName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || filepath.IsAbs(name) || filepath.Clean(name) != name {
		return fmt.Errorf("worldfiles: world directory name %q must be a single safe path segment", name)
	}
	return nil
}

func WorldDirs(workDir string, spec v1.AllocationSpec) ([]string, error) {
	names, err := WorldNames(workDir, spec)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, name := range names {
		info, err := os.Lstat(filepath.Join(workDir, name))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if info.IsDir() {
			dirs = append(dirs, name)
		}
	}
	if len(dirs) == 0 {
		return nil, ErrNoWorldDirs
	}
	return dirs, nil
}

func HasWorldData(workDir string, spec v1.AllocationSpec) (bool, error) {
	dirs, err := WorldDirs(workDir, spec)
	if errors.Is(err, ErrNoWorldDirs) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return len(dirs) > 0, nil
}

// Archive tars world directories, including player data and dimensions; excludes server/plugin files.
func Archive(ctx context.Context, workDir string, spec v1.AllocationSpec, out io.Writer) (int64, string, error) {
	dirs, err := WorldDirs(workDir, spec)
	if err != nil {
		return 0, "", err
	}
	hasher := sha256.New()
	counter := &countWriter{}
	tarWriter := tar.NewWriter(io.MultiWriter(out, hasher, counter))
	for _, dir := range dirs {
		root := filepath.Join(workDir, dir)
		err := filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			relative, err := filepath.Rel(workDir, current)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(relative)
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return tarWriter.WriteHeader(&tar.Header{
					Name:     strings.TrimSuffix(name, "/") + "/",
					Typeflag: tar.TypeDir,
					Mode:     0o755,
					ModTime:  time.Unix(0, 0).UTC(),
				})
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			file, err := os.Open(current)
			if err != nil {
				return err
			}
			defer func() { _ = file.Close() }()
			if err := tarWriter.WriteHeader(&tar.Header{
				Name:     name,
				Typeflag: tar.TypeReg,
				Mode:     0o644,
				Size:     info.Size(),
				ModTime:  time.Unix(0, 0).UTC(),
			}); err != nil {
				return err
			}
			_, err = io.CopyN(tarWriter, file, info.Size())
			return err
		})
		if err != nil {
			return 0, "", err
		}
	}
	if err := tarWriter.Close(); err != nil {
		return 0, "", err
	}
	return counter.n, hex.EncodeToString(hasher.Sum(nil)), nil
}

// Restore verifies digest/size, extracts to staging, then swaps world dirs; existing data refused.
func Restore(ctx context.Context, workDir string, spec v1.AllocationSpec, stream io.Reader, expectedSHA string, expectedSize int64) error {
	names, err := WorldNames(workDir, spec)
	if err != nil {
		return err
	}
	allowed := map[string]bool{}
	for _, name := range names {
		allowed[name] = true
	}
	exists, err := HasWorldData(workDir, spec)
	if err != nil {
		return err
	}
	if exists {
		return ErrWorldExists
	}
	staging, err := os.MkdirTemp(workDir, ".restore-*")
	if err != nil {
		return fmt.Errorf("worldfiles: create staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()
	hasher := sha256.New()
	counter := &countWriter{}
	tee := io.TeeReader(stream, io.MultiWriter(hasher, counter))
	reader := tar.NewReader(tee)
	entries := 0
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if strings.Contains(err.Error(), "unexpected EOF") {
				return fmt.Errorf("%w: %v", ErrMalformedTar, err)
			}
			return fmt.Errorf("%w: %v", ErrMalformedTar, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		clean, err := safeArchiveName(header.Name, allowed)
		if err != nil {
			return err
		}
		target := filepath.Join(staging, filepath.FromSlash(clean))
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fmt.Errorf("worldfiles: create directory %s: %w", clean, err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("worldfiles: create parent of %s: %w", clean, err)
			}
			file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
			if err != nil {
				return fmt.Errorf("worldfiles: create %s: %w", clean, err)
			}
			written, copyErr := io.CopyN(file, reader, header.Size)
			closeErr := file.Close()
			if copyErr != nil || written != header.Size {
				if closeErr != nil {
					return fmt.Errorf("worldfiles: close %s: %w", clean, closeErr)
				}
				if copyErr != nil {
					return fmt.Errorf("%w: %s: %v", ErrMalformedTar, clean, copyErr)
				}
				return fmt.Errorf("%w: %s", ErrMalformedTar, clean)
			}
			if closeErr != nil {
				return fmt.Errorf("worldfiles: close %s: %w", clean, closeErr)
			}
		default:
			return fmt.Errorf("%w: entry %q has unsupported type %d", ErrUnsafeArchive, header.Name, header.Typeflag)
		}
		entries++
	}
	if _, err := io.Copy(io.Discard, tee); err != nil {
		return fmt.Errorf("worldfiles: read archive trailer: %w", err)
	}
	if expectedSize > 0 && counter.n != expectedSize {
		return fmt.Errorf("%w: got %d bytes, want %d", ErrArchiveSize, counter.n, expectedSize)
	}
	if expectedSHA != "" {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if actual != expectedSHA {
			return fmt.Errorf("%w: got %s, want %s", ErrArchiveDigest, actual, expectedSHA)
		}
	}
	if entries == 0 {
		return fmt.Errorf("%w: archive holds no world entries", ErrMalformedTar)
	}
	staged, err := os.ReadDir(staging)
	if err != nil {
		return err
	}
	moved := make([]string, 0, len(staged))
	for _, entry := range staged {
		if !allowed[entry.Name()] {
			for _, name := range moved {
				_ = os.Rename(filepath.Join(workDir, name), filepath.Join(staging, name))
			}
			return fmt.Errorf("%w: top-level entry %q is not a world directory", ErrUnsafeArchive, entry.Name())
		}
		if _, err := os.Lstat(filepath.Join(workDir, entry.Name())); err == nil {
			for _, name := range moved {
				_ = os.Rename(filepath.Join(workDir, name), filepath.Join(staging, name))
			}
			return ErrWorldExists
		}
		if err := os.Rename(filepath.Join(staging, entry.Name()), filepath.Join(workDir, entry.Name())); err != nil {
			for _, name := range moved {
				_ = os.Rename(filepath.Join(workDir, name), filepath.Join(staging, name))
			}
			return fmt.Errorf("worldfiles: install world directory %s: %w", entry.Name(), err)
		}
		moved = append(moved, entry.Name())
	}
	if len(moved) == 0 {
		return fmt.Errorf("%w: archive holds no world directories", ErrMalformedTar)
	}
	return nil
}

func safeArchiveName(raw string, allowed map[string]bool) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\x00') || strings.Contains(raw, "\\") || strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) {
		return "", fmt.Errorf("%w: bad path %q", ErrUnsafeArchive, raw)
	}
	clean := path.Clean(raw)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("%w: bad path %q", ErrUnsafeArchive, raw)
	}
	parts := strings.Split(clean, "/")
	if !allowed[parts[0]] {
		return "", fmt.Errorf("%w: path %q is outside the world directories", ErrUnsafeArchive, raw)
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("%w: bad path %q", ErrUnsafeArchive, raw)
		}
	}
	return clean, nil
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}
