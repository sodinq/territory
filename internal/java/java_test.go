package java

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

func TestParseMajor(t *testing.T) {
	tests := map[string]int{
		"openjdk version \"25.0.4.1\" 2026-08-18 LTS": 25,
		"java version \"1.8.0_504\"":                  8,
		"openjdk version \"21\"":                      21,
		"java version \"17.0.9\" 2023":                17,
	}
	for output, want := range tests {
		got, err := ParseMajor([]byte(output))
		if err != nil || got != want {
			t.Errorf("ParseMajor(%q) = %d, %v, want %d", output, got, err, want)
		}
	}
	if _, err := ParseMajor([]byte("not java")); err == nil {
		t.Error("ParseMajor accepted garbage")
	}
}

func TestDiscoverFindsJAVAHomeAndPath(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	pathDir := filepath.Join(dir, "path")
	for _, d := range []string{filepath.Join(home, "bin"), pathDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	homeJava := filepath.Join(home, "bin", javaName())
	pathJava := filepath.Join(pathDir, javaName())
	for _, file := range []string{homeJava, pathJava} {
		if err := os.WriteFile(file, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("JAVA_HOME", home)
	t.Setenv("PATH", pathDir)
	oldVersionOutput := versionOutput
	t.Cleanup(func() { versionOutput = oldVersionOutput })
	versionOutput = func(_ context.Context, path string) ([]byte, error) {
		if path == homeJava {
			return []byte("openjdk version \"25.0.1\""), nil
		}
		if path == pathJava {
			return []byte("openjdk version \"21.0.2\""), nil
		}
		return nil, errors.New("unexpected java path")
	}
	found := Discover(t.Context())
	if len(found) < 2 {
		t.Fatalf("Discover = %+v, want JAVA_HOME and PATH installs", found)
	}
	majors := Majors(t.Context())
	found21, found25 := false, false
	for _, major := range majors {
		if major == "21" {
			found21 = true
		}
		if major == "25" {
			found25 = true
		}
	}
	if !found21 || !found25 {
		t.Fatalf("Majors = %v, want 21 and 25", majors)
	}
	path, ok, err := NewLocator().Locate(t.Context(), "21")
	if err != nil || !ok || path != pathJava {
		t.Fatalf("Locate exact 21 = %q %v %v, want %q", path, ok, err, pathJava)
	}
	path, ok, err = NewLocator().Locate(t.Context(), "22")
	if err != nil || !ok || path != homeJava {
		t.Fatalf("Locate newer for 22 = %q %v %v, want %q", path, ok, err, homeJava)
	}
	if _, ok, err := NewLocator().Locate(t.Context(), "99"); err == nil || ok {
		t.Fatalf("Locate 99 = ok %v err %v, want missing error", ok, err)
	}
	if _, _, err := NewLocator().Locate(t.Context(), "twenty-one"); err == nil {
		t.Fatal("Locate accepted non-numeric major")
	}
}

func TestCandidatesIncludePlatformPaths(t *testing.T) {
	candidates := Candidates()
	if len(candidates) == 0 && goruntime.GOOS != "windows" {
		// Real hosts usually have java; an empty list is still valid but noteworthy.
		t.Log("no java candidates on this host")
	}
	for _, candidate := range candidates {
		if !strings.HasSuffix(candidate, javaName()) && !strings.HasSuffix(candidate, "java") && !strings.HasSuffix(candidate, "java.exe") {
			t.Errorf("candidate %q is not a java executable", candidate)
		}
	}
}
