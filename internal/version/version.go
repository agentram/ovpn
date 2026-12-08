package version

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
)

var (
	pinnedVersion = "dev"
	semverRE      = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	changelogRE   = regexp.MustCompile(`(?m)^## ([0-9]+\.[0-9]+\.[0-9]+)$`)
)

// Current returns the pinned application version.
func Current() string {
	if v := strings.TrimSpace(pinnedVersion); v != "" && v != "dev" {
		return v
	}
	if v, err := ReadVersionFile(""); err == nil {
		return v
	}
	return "dev"
}

// Validate validates plain semantic versions without a v prefix.
func Validate(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return errors.New("version is empty")
	}
	if !semverRE.MatchString(v) {
		return fmt.Errorf("invalid version %q: expected plain semver like 1.1.0", v)
	}
	return nil
}

// ReadVersionFile returns the normalized VERSION value from the repository root.
func ReadVersionFile(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		root, err := repoRoot()
		if err != nil {
			return "", err
		}
		path = filepath.Join(root, "VERSION")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(raw))
	if err := Validate(v); err != nil {
		return "", err
	}
	return v, nil
}

// TopChangelogVersion extracts the first plain-semver release heading from CHANGELOG.md.
func TopChangelogVersion(raw string) (string, error) {
	m := changelogRE.FindStringSubmatch(raw)
	if len(m) != 2 {
		return "", errors.New("top changelog version not found")
	}
	if err := Validate(m[1]); err != nil {
		return "", err
	}
	return m[1], nil
}

func repoRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("runtime caller unavailable")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..")), nil
}

// BuildInfo describes the source revision embedded by the Go toolchain.
type BuildInfo struct {
	Revision string
	Modified bool
}

// Build returns the VCS revision and dirty flag recorded in the running binary, when available.
func Build() BuildInfo {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return BuildInfo{}
	}
	var out BuildInfo
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			out.Revision = s.Value
		case "vcs.modified":
			out.Modified = s.Value == "true"
		}
	}
	return out
}
