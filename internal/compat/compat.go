package compat

import (
	"fmt"
	"strconv"
	"strings"
)

type Version struct {
	Major int
	Minor int
	Raw   string
}

func (v Version) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// Parse accepts vMAJOR.MINOR[.PATCH][-suffix][+build], with or without the leading v.
func Parse(raw string) (Version, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Version{}, fmt.Errorf("version is empty")
	}
	core := strings.TrimPrefix(trimmed, "v")
	if index := strings.IndexAny(core, "-+"); index >= 0 {
		core = core[:index]
	}
	parts := strings.Split(core, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return Version{}, fmt.Errorf("version %q is not MAJOR.MINOR[.PATCH]", raw)
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major < 0 {
		return Version{}, fmt.Errorf("version %q has an invalid major number", raw)
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil || minor < 0 {
		return Version{}, fmt.Errorf("version %q has an invalid minor number", raw)
	}
	if len(parts) == 3 {
		if _, err := strconv.Atoi(parts[2]); err != nil {
			return Version{}, fmt.Errorf("version %q has an invalid patch number", raw)
		}
	}
	return Version{Major: major, Minor: minor, Raw: trimmed}, nil
}

func Window(controlPlane Version) [2]Version {
	same := Version{Major: controlPlane.Major, Minor: controlPlane.Minor}
	var previous Version
	switch {
	case controlPlane.Major == 1 && controlPlane.Minor == 0:
		previous = Version{Major: 0, Minor: 3}
	case controlPlane.Major == 0 && controlPlane.Minor > 0:
		previous = Version{Major: 0, Minor: controlPlane.Minor - 1}
	case controlPlane.Minor > 0:
		previous = Version{Major: controlPlane.Major, Minor: controlPlane.Minor - 1}
	default:
		previous = Version{Major: controlPlane.Major - 1, Minor: 0}
	}
	return [2]Version{previous, same}
}

func windowText(window [2]Version) string {
	return fmt.Sprintf("v%d.%d.x and v%d.%d.x", window[0].Major, window[0].Minor, window[1].Major, window[1].Minor)
}

// CheckAgent enforces the one-minor agent compatibility window.
func CheckAgent(controlPlaneVersion, agentVersion string) error {
	controlPlane, err := Parse(controlPlaneVersion)
	if err != nil {
		return fmt.Errorf("control plane %s: %w", controlPlaneVersion, err)
	}
	agent, err := Parse(agentVersion)
	if err != nil {
		return fmt.Errorf("agent version %q is not a semantic version (want vMAJOR.MINOR.PATCH); control plane is %s", agentVersion, controlPlaneVersion)
	}
	window := Window(controlPlane)
	for _, accepted := range window {
		if agent.Major == accepted.Major && agent.Minor == accepted.Minor {
			return nil
		}
	}
	if agent.Major > controlPlane.Major || (agent.Major == controlPlane.Major && agent.Minor > controlPlane.Minor) {
		return fmt.Errorf("agent version %s is newer than control plane %s, which accepts agents %s; upgrade the control plane or run an agent in the supported window",
			agentVersion, controlPlaneVersion, windowText(window))
	}
	return fmt.Errorf("agent version %s is not supported by control plane %s, which accepts agents %s; upgrade the node agent to %s",
		agentVersion, controlPlaneVersion, windowText(window), controlPlaneVersion)
}

func CheckHostAPI(hostAPIVersion string) error {
	supported := "v1"
	if hostAPIVersion == "" || hostAPIVersion == supported {
		return nil
	}
	return fmt.Errorf("host API %q is not supported by this host (supported: %s)", hostAPIVersion, supported)
}
