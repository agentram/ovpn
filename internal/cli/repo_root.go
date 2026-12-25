package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func resolveRepoRoot(wd string) (string, error) {
	if raw := strings.TrimSpace(os.Getenv("XRAYKEEPER_REPO_ROOT")); raw != "" {
		root := filepath.Clean(raw)
		if !filepath.IsAbs(root) {
			return "", errors.New("XRAYKEEPER_REPO_ROOT must be an absolute path")
		}
		if !isRepoRoot(root) {
			return "", fmt.Errorf("XRAYKEEPER_REPO_ROOT %q is not an xraykeeper source root", root)
		}
		return root, nil
	}

	if root, ok := findRepoRoot(wd); ok {
		return root, nil
	}
	if root, ok := compiledRepoRoot(); ok {
		return root, nil
	}
	if strings.TrimSpace(wd) == "" {
		return "", errors.New("cannot determine current directory")
	}
	return filepath.Clean(wd), nil
}

func findRepoRoot(start string) (string, bool) {
	if strings.TrimSpace(start) == "" {
		return "", false
	}
	dir := filepath.Clean(start)
	for {
		if isRepoRoot(dir) {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func compiledRepoRoot() (string, bool) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", false
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	return root, isRepoRoot(root)
}

func isRepoRoot(root string) bool {
	if strings.TrimSpace(root) == "" {
		return false
	}
	// #nosec G304,G703 -- local repository discovery intentionally reads an operator-selected directory.
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return false
	}
	if !hasModulePath(string(mod), "xraykeeper") {
		return false
	}
	for _, rel := range []string{
		filepath.Join("cmd", "xraykeeper-agent"),
		filepath.Join("cmd", "xraykeeper-telegram-bot"),
	} {
		// #nosec G703 -- fixed repository markers under the operator-selected local root.
		info, err := os.Stat(filepath.Join(root, rel))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

func hasModulePath(raw, want string) bool {
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "module" {
			return fields[1] == want
		}
	}
	return false
}
