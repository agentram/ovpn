package site

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteDefaultKeepsAPageOfTheOperator(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "site")
	path := filepath.Join(dir, "index.html")
	if err := WriteDefault(dir); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(page) {
		t.Fatal("no page", err)
	}
	if err := os.WriteFile(path, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteDefault(dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "mine" {
		t.Error("the page of the operator is gone")
	}
}
