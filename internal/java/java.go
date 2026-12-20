package java

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Installation struct {
	Path  string
	Major int
}

// versionOutput runs `java -version`; tests replace it.
var versionOutput = func(ctx context.Context, path string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(runCtx, path, "-version").CombinedOutput()
	if err != nil {
		return nil, err
	}
	return output, nil
}

var versionPattern = regexp.MustCompile(`version "([^"]+)"`)

func ParseMajor(output []byte) (int, error) {
	match := versionPattern.FindSubmatch(output)
	if match == nil {
		return 0, errors.New("unrecognised java -version output")
	}
	raw := string(match[1])
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == '.' || r == '_' || r == '+' || r == '-' })
	if len(parts) == 0 {
		return 0, fmt.Errorf("unrecognised java version %q", raw)
	}
	if parts[0] == "1" && len(parts) > 1 {
		parts[0] = parts[1]
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major <= 0 {
		return 0, fmt.Errorf("unrecognised java version %q", raw)
	}
	return major, nil
}

func javaName() string {
	if goruntime.GOOS == "windows" {
		return "java.exe"
	}
	return "java"
}

// Candidates lists possible java executables from JAVA_HOME, every PATH entry,
// platform JDK directories and common vendor install roots.
func Candidates() []string {
	var candidates []string
	seen := map[string]bool{}
	add := func(path string) {
		if path == "" {
			return
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			absolute = filepath.Clean(path)
		}
		key := absolute
		if goruntime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		candidates = append(candidates, absolute)
	}
	if home := os.Getenv("JAVA_HOME"); home != "" {
		add(filepath.Join(home, "bin", javaName()))
		add(filepath.Join(home, "bin", "java"))
		add(filepath.Join(home, "bin", "java.exe"))
	}
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if entry == "" {
			continue
		}
		add(filepath.Join(entry, javaName()))
	}
	if goruntime.GOOS != "windows" {
		if entries, err := os.ReadDir("/usr/lib/jvm"); err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					add(filepath.Join("/usr/lib/jvm", entry.Name(), "bin", javaName()))
				}
			}
		}
		if entries, err := os.ReadDir("/Library/Java/JavaVirtualMachines"); err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					add(filepath.Join("/Library/Java/JavaVirtualMachines", entry.Name(), "Contents", "Home", "bin", javaName()))
				}
			}
		}
		return candidates
	}
	var roots []string
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
		if root := os.Getenv(env); root != "" {
			roots = append(roots, root)
		}
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		roots = append(roots, filepath.Join(local, "Programs"))
	}
	vendors := []string{"Eclipse Adoptium", "Java", "Microsoft", "Zulu", "BellSoft", "Amazon Corretto", "Semeru", "AdoptOpenJDK", "OpenJDK", "Temurin"}
	for _, root := range roots {
		for _, vendor := range vendors {
			base := filepath.Join(root, vendor)
			entries, err := os.ReadDir(base)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if entry.IsDir() {
					add(filepath.Join(base, entry.Name(), "bin", javaName()))
				}
			}
			add(filepath.Join(base, "bin", javaName()))
		}
	}
	return candidates
}

func Discover(ctx context.Context) []Installation {
	var installations []Installation
	for _, candidate := range Candidates() {
		output, err := versionOutput(ctx, candidate)
		if err != nil {
			continue
		}
		major, err := ParseMajor(output)
		if err != nil {
			continue
		}
		installations = append(installations, Installation{Path: candidate, Major: major})
	}
	slices.SortFunc(installations, func(a, b Installation) int {
		if a.Major != b.Major {
			return a.Major - b.Major
		}
		return strings.Compare(a.Path, b.Path)
	})
	return installations
}

func Majors(ctx context.Context) []string {
	seen := map[int]bool{}
	majors := make([]int, 0)
	for _, installation := range Discover(ctx) {
		if seen[installation.Major] {
			continue
		}
		seen[installation.Major] = true
		majors = append(majors, installation.Major)
	}
	slices.Sort(majors)
	out := make([]string, 0, len(majors))
	for _, major := range majors {
		out = append(out, strconv.Itoa(major))
	}
	return out
}

type Locator struct{}

func NewLocator() *Locator { return &Locator{} }

// Locate prefers an exact major and otherwise picks the highest newer major.
func (*Locator) Locate(ctx context.Context, major string) (string, bool, error) {
	wanted, err := strconv.Atoi(major)
	if err != nil || wanted <= 0 {
		return "", false, fmt.Errorf("%q is not a Java major version", major)
	}
	installations := Discover(ctx)
	bestExact, bestNewer, bestMajor := "", "", 0
	for _, installation := range installations {
		if installation.Major == wanted {
			bestExact = installation.Path
			break
		}
		if installation.Major >= wanted && (bestNewer == "" || installation.Major > bestMajor) {
			bestNewer, bestMajor = installation.Path, installation.Major
		}
	}
	if bestExact != "" {
		return bestExact, true, nil
	}
	if bestNewer != "" {
		return bestNewer, true, nil
	}
	return "", false, fmt.Errorf("no Java %s or newer found on this node (looked at JAVA_HOME, PATH, /usr/lib/jvm and common JDK directories)", major)
}
