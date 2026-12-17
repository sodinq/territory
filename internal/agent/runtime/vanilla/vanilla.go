// Package vanilla implements the minecraft.vanilla runtime: Mojang's own
// server jar, fetched through Mojang's published version manifest and checked
// against the SHA-1 it lists.
package vanilla

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/runtime/minecraft"
)

const (
	Name    = "minecraft.vanilla"
	Version = "0.1.0"
	// DefaultManifestURL is Mojang's version manifest: the list of released
	// versions, each pointing at a document with the server jar URL and SHA-1.
	DefaultManifestURL = "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json"
)

type JavaLocator interface {
	Locate(ctx context.Context, major string) (path string, found bool, err error)
}

type Runtime struct {
	// ManifestURL overrides Mojang's version manifest endpoint; tests point
	// it at a local server.
	ManifestURL string
	// Client overrides the HTTP client for metadata and the jar download.
	Client      *http.Client
	JavaLocator JavaLocator
}

var _ runtime.Runtime = (*Runtime)(nil)

func (*Runtime) Name() string    { return Name }
func (*Runtime) Version() string { return Version }

type versionManifest struct {
	Versions []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		URL  string `json:"url"`
	} `json:"versions"`
}

type versionDocument struct {
	Downloads struct {
		Server struct {
			SHA1 string `json:"sha1"`
			Size int64  `json:"size"`
			URL  string `json:"url"`
		} `json:"server"`
	} `json:"downloads"`
}

func (r *Runtime) client() *http.Client {
	if r.Client != nil {
		return r.Client
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func (r *Runtime) manifestURL() string {
	if r.ManifestURL != "" {
		return r.ManifestURL
	}
	return DefaultManifestURL
}

// Prepare validates the spec, downloads and verifies the server jar (a jar
// already in the cache wins) and writes the server's working directory.
func (r *Runtime) Prepare(ctx context.Context, req runtime.PrepareRequest) (*runtime.LaunchSpec, error) {
	if req.Allocation == nil {
		return nil, fmt.Errorf("vanilla: prepare: no allocation")
	}
	spec := req.Allocation.Spec
	if err := minecraft.ValidateSpec(spec, Name); err != nil {
		return nil, fmt.Errorf("vanilla: prepare: %w", err)
	}
	if req.WorkDir == "" {
		return nil, fmt.Errorf("vanilla: prepare: no working directory")
	}
	workDir, artifactDir := req.WorkDir, req.ArtifactDir
	if absolute, err := filepath.Abs(workDir); err == nil {
		workDir = absolute
	}
	if absolute, err := filepath.Abs(artifactDir); err == nil {
		artifactDir = absolute
	}

	javaMajor := spec.Java.Version
	if javaMajor == "" {
		javaMajor = "21"
	}
	javaPath := "java"
	if r.JavaLocator != nil {
		located, found, err := r.JavaLocator.Locate(ctx, javaMajor)
		if err != nil {
			return nil, fmt.Errorf("vanilla: prepare: locate java %s: %w", javaMajor, err)
		}
		if found {
			javaPath = located
		}
	}

	jarPath, checksum, err := r.fetch(ctx, spec.Server.Version, artifactDir)
	if err != nil {
		return nil, fmt.Errorf("vanilla: prepare: download server %s: %w", spec.Server.Version, err)
	}

	port := minecraft.EffectivePort(spec)
	if err := minecraft.Materialise(workDir, spec, port); err != nil {
		return nil, fmt.Errorf("vanilla: prepare: %w", err)
	}
	return &runtime.LaunchSpec{
		Command:      minecraft.Command(javaPath, jarPath, spec),
		Dir:          workDir,
		Env:          minecraft.Env(spec, req.Allocation.GetObjectMeta().Name),
		ReadyAddress: fmt.Sprintf("127.0.0.1:%d", port),
		ReadyTimeout: 5 * time.Minute,
		StopTimeout:  30 * time.Second,
		Artifacts:    []runtime.Artifact{{Path: jarPath, SHA256: checksum}},
	}, nil
}

// Stop leaves signalling to the supervisor; the vanilla server exits on
// SIGTERM.
func (r *Runtime) Stop(context.Context, runtime.StopRequest) error { return nil }

// Cleanup removes the replica's working directory when asked; the shared jar
// cache is never touched here.
func (r *Runtime) Cleanup(_ context.Context, req runtime.CleanupRequest) error {
	if !req.PurgeData || req.WorkDir == "" {
		return nil
	}
	if err := os.RemoveAll(req.WorkDir); err != nil {
		return fmt.Errorf("vanilla: cleanup: remove %s: %w", req.WorkDir, err)
	}
	return nil
}

// fetch caches the server jar under <artifactDir>/vanilla/<version>/server.jar.
// A jar already there is trusted and used as-is, so an operator can pre-place
// one on an offline node.
func (r *Runtime) fetch(ctx context.Context, minecraftVersion, artifactDir string) (string, string, error) {
	jarDir := filepath.Join(artifactDir, "vanilla", minecraftVersion)
	if err := os.MkdirAll(jarDir, 0o750); err != nil {
		return "", "", fmt.Errorf("create artifact cache %s: %w", jarDir, err)
	}
	jarPath := filepath.Join(jarDir, minecraft.ServerJar)
	if info, err := os.Stat(jarPath); err == nil && info.Size() > 0 {
		checksum, err := fileSHA256(jarPath)
		if err != nil {
			return "", "", fmt.Errorf("checksum cached jar: %w", err)
		}
		return jarPath, checksum, nil
	}

	serverURL, expectedSHA1, err := r.serverDownload(ctx, minecraftVersion)
	if err != nil {
		return "", "", err
	}
	downloaded, sha256sum, err := downloadFile(ctx, r.client(), serverURL, jarPath+".download")
	if err != nil {
		return "", "", err
	}
	if !strings.EqualFold(downloaded.sha1, expectedSHA1) {
		_ = os.Remove(jarPath + ".download")
		return "", "", fmt.Errorf("downloaded server jar SHA-1 %s does not match Mojang's %s", downloaded.sha1, expectedSHA1)
	}
	if err := os.Rename(jarPath+".download", jarPath); err != nil {
		return "", "", fmt.Errorf("store server jar: %w", err)
	}
	return jarPath, sha256sum, nil
}

// serverDownload resolves the version's server jar URL and published SHA-1
// through Mojang's version manifest.
func (r *Runtime) serverDownload(ctx context.Context, minecraftVersion string) (url, sha1 string, err error) {
	var manifest versionManifest
	if err := r.getJSON(ctx, r.manifestURL(), &manifest); err != nil {
		return "", "", fmt.Errorf("read version manifest: %w", err)
	}
	versionURL := ""
	for _, version := range manifest.Versions {
		if version.ID == minecraftVersion {
			versionURL = version.URL
			break
		}
	}
	if versionURL == "" {
		return "", "", fmt.Errorf("no Minecraft version %q in the version manifest", minecraftVersion)
	}
	var document versionDocument
	if err := r.getJSON(ctx, versionURL, &document); err != nil {
		return "", "", fmt.Errorf("read version document for %s: %w", minecraftVersion, err)
	}
	if document.Downloads.Server.URL == "" || document.Downloads.Server.SHA1 == "" {
		return "", "", fmt.Errorf("version %s has no published server download", minecraftVersion)
	}
	return document.Downloads.Server.URL, document.Downloads.Server.SHA1, nil
}

func (r *Runtime) getJSON(ctx context.Context, url string, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := r.client().Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(into); err != nil {
		return fmt.Errorf("decode %s: %w", url, err)
	}
	return nil
}

type checksums struct {
	sha1 string
}

func downloadFile(ctx context.Context, client *http.Client, url, dest string) (checksums, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return checksums{}, "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return checksums{}, "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return checksums{}, "", fmt.Errorf("GET %s: %s", url, response.Status)
	}
	file, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return checksums{}, "", fmt.Errorf("create %s: %w", dest, err)
	}
	sha1Hash := sha1.New()
	sha256Hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(file, sha1Hash, sha256Hash), response.Body)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(dest)
		return checksums{}, "", fmt.Errorf("download %s: %w", url, copyErr)
	}
	if closeErr != nil {
		return checksums{}, "", fmt.Errorf("write %s: %w", dest, closeErr)
	}
	return checksums{sha1: hex.EncodeToString(sha1Hash.Sum(nil))}, hex.EncodeToString(sha256Hash.Sum(nil)), nil
}

func fileSHA256(path string) (string, error) {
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
