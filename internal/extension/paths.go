package extension

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

const (
	SignatureFileName = "extension.sig"
	MaxPathLength     = 512
)

// ValidatePackagePath accepts portable slash-separated relative package paths.
func ValidatePackagePath(name string) error {
	if name == "" {
		return errors.New("file name must not be empty")
	}
	if len(name) > MaxPathLength {
		return fmt.Errorf("file name is longer than %d characters", MaxPathLength)
	}
	if strings.ContainsAny(name, "\\:\x00") {
		return fmt.Errorf("file name %q may not contain backslashes, colons or NUL", name)
	}
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("file name %q must be relative", name)
	}
	for segment := range strings.SplitSeq(name, "/") {
		if segment == "" {
			return fmt.Errorf("file name %q contains an empty path segment", name)
		}
		if segment == "." || segment == ".." {
			return fmt.Errorf("file name %q contains %q", name, segment)
		}
		if strings.HasPrefix(segment, ".") {
			return fmt.Errorf("file name %q has a segment starting with a dot", name)
		}
	}
	if path.Clean(name) != name {
		return fmt.Errorf("file name %q is not a clean relative path", name)
	}
	return nil
}

func checkPackageFile(name string) error {
	if err := ValidatePackagePath(name); err != nil {
		return err
	}
	if name == ManifestFileName || name == SignatureFileName {
		return fmt.Errorf("file name %q is reserved", name)
	}
	return nil
}
