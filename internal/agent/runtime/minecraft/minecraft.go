// Package minecraft holds what every Minecraft server runtime shares: the
// files in a server's working directory, the JVM command line, the child
// environment. Paper and Vanilla differ only in where server.jar comes from.
package minecraft

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/quantity"
)

const (
	ServerJar      = "server.jar"
	EULAText       = "eula.txt"
	PropertiesFile = "server.properties"
	LogsDir        = "logs"
	DefaultPort    = 25565
)

// ValidateSpec checks an allocation's server-relevant fields before anything
// touches the disk.
func ValidateSpec(spec v1alpha1.AllocationSpec, runtimeName string) error {
	if spec.Runtime != runtimeName {
		return fmt.Errorf("allocation asks for runtime %q, this is %q", spec.Runtime, runtimeName)
	}
	if spec.Java.Memory != "" {
		if _, err := quantity.ParseBytes(string(spec.Java.Memory)); err != nil {
			return fmt.Errorf("spec.java.memory: %w", err)
		}
	}
	if strings.TrimSpace(spec.Server.Version) == "" {
		return fmt.Errorf("spec.server.version is required")
	}
	if !spec.Server.EULA {
		return fmt.Errorf("spec.server.eula must be true to start a server")
	}
	if port := spec.Server.Port; port < 0 || port > 65535 {
		return fmt.Errorf("spec.server.port %d is out of range", port)
	}
	return nil
}

// Materialise writes what a Minecraft server needs to boot in its working
// directory: logs/, eula.txt and server.properties (user keys win, existing
// world data is never touched).
func Materialise(workDir string, spec v1alpha1.AllocationSpec, port int32) error {
	if err := os.MkdirAll(filepath.Join(workDir, LogsDir), 0o750); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	if err := writeEULA(workDir); err != nil {
		return err
	}
	return writeProperties(workDir, spec, port)
}

// writeEULA records EULA acceptance; the server refuses to start otherwise.
func writeEULA(workDir string) error {
	path := filepath.Join(workDir, EULAText)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.WriteFile(path, []byte("# Accepted by territory (spec.server.eula=true)\neula=true\n"), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", EULAText, err)
	}
	return nil
}

// writeProperties merges the generated keys with the user's, user values
// winning, and leaves an existing file alone if nothing changed.
func writeProperties(workDir string, spec v1alpha1.AllocationSpec, port int32) error {
	path := filepath.Join(workDir, PropertiesFile)
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", PropertiesFile, err)
	}

	generated := map[string]string{
		"server-port": strconv.Itoa(int(port)),
		"level-name":  WorldName(spec),
	}
	if spec.Server.MOTD != "" {
		generated["motd"] = spec.Server.MOTD
	}
	merged := ParseProperties(string(existing))
	maps.Copy(merged, spec.Server.Properties)
	// Generated keys fill gaps; explicit properties above already won.
	for key, value := range generated {
		if _, set := merged[key]; !set {
			merged[key] = value
		}
	}
	rendered := RenderProperties(merged)
	if rendered == string(existing) {
		return nil
	}
	if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", PropertiesFile, err)
	}
	return nil
}

func WorldName(spec v1alpha1.AllocationSpec) string {
	if spec.Server.WorldName != "" {
		return spec.Server.WorldName
	}
	return "world"
}

func EffectivePort(spec v1alpha1.AllocationSpec) int32 {
	if spec.Server.Port != 0 {
		return spec.Server.Port
	}
	if spec.Network.Port != 0 {
		return spec.Network.Port
	}
	return DefaultPort
}

// ParseProperties reads the key=value lines Minecraft writes, ignoring
// comments and blank lines.
func ParseProperties(content string) map[string]string {
	out := map[string]string{}
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if key, value, found := strings.Cut(line, "="); found {
			out[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return out
}

func RenderProperties(properties map[string]string) string {
	keys := make([]string, 0, len(properties))
	for key := range properties {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var builder strings.Builder
	builder.WriteString("# Written by territory; edit the workload, not this file.\n")
	for _, key := range keys {
		builder.WriteString(key)
		builder.WriteString("=")
		builder.WriteString(properties[key])
		builder.WriteString("\n")
	}
	return builder.String()
}

// HeapBytes parses spec.java.memory, returning 0 when it is unset.
func HeapBytes(spec v1alpha1.AllocationSpec) int64 {
	if spec.Java.Memory == "" {
		return 0
	}
	bytes, err := quantity.ParseBytes(string(spec.Java.Memory))
	if err != nil {
		return 0
	}
	return bytes
}

// Command assembles the JVM argv for a replica. The heap is passed in bytes:
// the JVM accepts -Xmx2G but not the manifest's -Xmx2Gi.
func Command(javaPath, jarPath string, spec v1alpha1.AllocationSpec) []string {
	args := []string{javaPath}
	if heap := HeapBytes(spec); heap > 0 {
		size := strconv.FormatInt(heap, 10)
		args = append(args, "-Xms"+size, "-Xmx"+size)
	}
	args = append(args, spec.Java.Flags...)
	args = append(args, "-jar", jarPath, "nogui")
	return args
}

// Env is the complete child environment; the agent's own credentials are never
// inherited.
func Env(spec v1alpha1.AllocationSpec, allocationName string) []string {
	port := EffectivePort(spec)
	return []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"TERRITORY_ALLOCATION=" + allocationName,
		"TERRITORY_MINECRAFT_VERSION=" + spec.Server.Version,
		fmt.Sprintf("TERRITORY_SERVER_PORT=%d", port),
	}
}
