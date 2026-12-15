package paper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

// NewJavaLocator finds an installed JDK: JAVA_HOME first, then the usual
// runtime directories, then PATH.
func NewJavaLocator() JavaLocator {
	return &javaLocator{}
}

type javaLocator struct{}

var javaVersionPattern = regexp.MustCompile(`version "([0-9]+)`)

// Locate returns the newest java executable with at least the requested major
// version. found is false when no candidate satisfies it.
func (l *javaLocator) Locate(ctx context.Context, major string) (string, bool, error) {
	wanted, err := strconv.Atoi(major)
	if err != nil || wanted <= 0 {
		return "", false, fmt.Errorf("paper: locate java: %q is not a major version", major)
	}
	bestPath, bestVersion := "", 0
	for _, candidate := range javaCandidates() {
		version, err := javaMajor(ctx, candidate)
		if err != nil || version < wanted {
			continue
		}
		if version > bestVersion {
			bestPath, bestVersion = candidate, version
		}
	}
	if bestPath == "" {
		return "", false, fmt.Errorf("paper: no Java %s or newer found on this node (looked at $JAVA_HOME, /usr/lib/jvm, PATH)", major)
	}
	return bestPath, true, nil
}

// javaCandidates lists plausible java executables, best first.
func javaCandidates() []string {
	var candidates []string
	if javaHome := os.Getenv("JAVA_HOME"); javaHome != "" {
		candidates = append(candidates, filepath.Join(javaHome, "bin", "java"), filepath.Join(javaHome, "bin", "java.exe"))
	}
	if entries, err := os.ReadDir("/usr/lib/jvm"); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dir := filepath.Join("/usr/lib/jvm", entry.Name())
			candidates = append(candidates, filepath.Join(dir, "bin", "java"))
		}
	}
	if found, err := exec.LookPath("java"); err == nil {
		candidates = append(candidates, found)
	}
	return candidates
}

// javaMajor asks the binary what it is: `java -version` prints
// `openjdk version "25.0.4.1"` (or `"1.8.0_392"` on 8).
func javaMajor(ctx context.Context, path string) (int, error) {
	if _, err := os.Stat(path); err != nil {
		return 0, err
	}
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(runCtx, path, "-version").CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("paper: run %s -version: %w", path, err)
	}
	match := javaVersionPattern.FindSubmatch(output)
	if match == nil {
		return 0, errors.New("paper: unrecognised java -version output")
	}
	version, err := strconv.Atoi(string(match[1]))
	if err != nil {
		return 0, err
	}
	if version == 1 {
		// Java 8 reports "1.8.0_x"; the major version is the second number.
		rest := output[len(match[0]):]
		if dot := regexp.MustCompile(`^\.([0-9]+)`).FindSubmatch(rest); dot != nil {
			return strconv.Atoi(string(dot[1]))
		}
	}
	return version, nil
}
