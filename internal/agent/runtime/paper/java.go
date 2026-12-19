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

func NewJavaLocator() JavaLocator {
	return &javaLocator{}
}

type javaLocator struct{}

var javaVersionPattern = regexp.MustCompile(`version "([0-9]+)`)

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
		rest := output[len(match[0]):]
		if dot := regexp.MustCompile(`^\.([0-9]+)`).FindSubmatch(rest); dot != nil {
			return strconv.Atoi(string(dot[1]))
		}
	}
	return version, nil
}
