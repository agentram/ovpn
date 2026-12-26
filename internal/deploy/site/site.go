// Package site holds the page that visitors see at the domain of a server.
package site

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"
)

// The same page as the default of the Ansible role.
//
//go:embed index.html
var page []byte

// Default returns the page as text.
func Default() string { return string(page) }

// WriteDefault writes the page unless the directory has one.
func WriteDefault(dir string) error {
	path := filepath.Join(dir, "index.html")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- a public page.
		return err
	}
	if err := os.WriteFile(path, page, 0o644); err != nil { // #nosec G306 -- a public page.
		return err
	}
	// The web server runs as another user, so a strict umask must not hide the page.
	return errors.Join(os.Chmod(dir, 0o755), os.Chmod(path, 0o644)) // #nosec G302 -- a public page.
}
