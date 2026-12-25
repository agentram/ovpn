package ssh

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// rootServer is a server of its own directory: the fake ssh runs each command in a real shell
// that finds the base programs, is told that it runs as root, and has no sudo.
type rootServer struct {
	dir, helper string
}

func newRootServer(t *testing.T) rootServer {
	t.Helper()
	dir := t.TempDir()
	server := rootServer{dir: dir, helper: filepath.Join(dir, "lib")}
	bin := filepath.Join(dir, "bin")
	local := filepath.Join(dir, "local")
	for _, d := range []string{bin, local} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"sh", "cat", "chmod", "echo", "env", "mkdir", "mktemp", "mv", "nohup", "sha256sum", "true", "xargs"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s is not installed", name)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	// rm can be a wrapper that looks for the next rm on PATH, so it gets the PATH of the test.
	writeProgram(t, filepath.Join(bin, "rm"), "PATH='"+os.Getenv("PATH")+"' exec rm \"$@\"")
	writeProgram(t, filepath.Join(bin, "id"), "echo 0")
	writeProgram(t, filepath.Join(bin, "timeout"), "shift; exec \"$@\"")
	writeProgram(t, filepath.Join(bin, "flock"), "shift 2; exec \"$@\"")
	writeProgram(t, filepath.Join(local, "ssh"), "for last in \"$@\"; do :; done\nPATH='"+bin+"' exec sh -c \"$last\"")
	t.Setenv("PATH", local+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := sudoHelperDir
	sudoHelperDir = server.helper
	t.Cleanup(func() { sudoHelperDir = old })
	return server
}

func writeProgram(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (s rootServer) hasHelper() bool {
	_, err := os.Stat(filepath.Join(s.helper, "sudo"))
	return err == nil
}

var rootConfig = Config{User: "root", Host: "192.0.2.1"}

func TestRootWithoutSudoRunsEveryFormOfSudoWeUse(t *testing.T) {
	newRootServer(t)
	for name, command := range map[string]string{
		"plain":       `sudo echo done`,
		"no password": `set -e; sudo -n true; sudo -n echo done`,
		"nested":      `timeout 5 sh -c 'set -e; sudo sh -c "echo done"'`,
		"timeout":     `timeout 5 sudo -n echo done`,
		"xargs":       `echo done | xargs sudo echo`,
		"eval":        `word=done; eval sudo echo '$word'`,
		"background":  `nohup sh -c 'sudo echo "$1"' sh done 2>/dev/null & wait`,
		"input":       `echo done | sudo cat`,
		"heredoc":     "sudo sh -s <<'EOF'\necho done\nEOF",
		"subshell":    `(cd / && x=$(sudo echo done); echo "$x")`,
		"variable":    `sudo WORD=done sh -c 'echo "$WORD"'`,
	} {
		t.Run(name, func(t *testing.T) {
			res, err := (&Runner{}).Exec(context.Background(), rootConfig, command)
			if err != nil || strings.TrimSpace(res.Stdout) != "done" {
				t.Fatalf("output %q, error %q, %v", res.Stdout, res.Stderr, err)
			}
		})
	}
	if res, err := (&Runner{}).Exec(context.Background(), rootConfig, `sudo sh -c 'exit 7'`); err == nil || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("the exit code was lost: %+v, %v", res, err)
	}
	if res, err := (&Runner{}).Exec(context.Background(), rootConfig, `sudo -u nobody echo done`); err == nil || res.Stdout != "" {
		t.Fatalf("an option that changes the user was ignored: %+v, %v", res, err)
	}
}

func TestRootWithoutSudoCanUseEveryTransport(t *testing.T) {
	server := newRootServer(t)
	ctx, r := context.Background(), &Runner{}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() (string, error){
		"Exec": func() (string, error) {
			res, err := r.Exec(ctx, rootConfig, "sudo echo content")
			return res.Stdout, err
		},
		"ExecInput": func() (string, error) {
			res, err := r.ExecInput(ctx, rootConfig, "sudo cat", strings.NewReader("content"))
			return res.Stdout, err
		},
		"ExecFile": func() (string, error) {
			res, err := r.ExecFile(ctx, rootConfig, file, `sudo cat "$`+UploadVar+`"`)
			return res.Stdout, err
		},
		"ExecStream": func() (string, error) {
			var out bytes.Buffer
			err := r.ExecStream(ctx, rootConfig, "sudo echo content", &out, &out)
			return out.String(), err
		},
		"Lock": func() (string, error) {
			_, release, err := r.Lock(ctx, rootConfig)
			if err == nil {
				release()
			}
			return "content", err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.RemoveAll(server.helper); err != nil {
				t.Fatal(err)
			}
			out, err := call()
			if err != nil || strings.TrimSpace(out) != "content" {
				t.Fatalf("output %q, %v", out, err)
			}
			if !server.hasHelper() {
				t.Fatal("the command ran without the helper")
			}
		})
	}
}

func TestSudoHelperIsWrittenOnlyWhereItIsNeeded(t *testing.T) {
	server := newRootServer(t)
	r := &Runner{}
	if _, err := r.Exec(context.Background(), rootConfig, "echo no privileges"); err != nil || server.hasHelper() {
		t.Fatal("a command without sudo wrote the helper", err)
	}
	if _, err := r.Exec(WithoutSudoHelper(context.Background()), rootConfig, "command -v sudo; true"); err != nil || server.hasHelper() {
		t.Fatal("a read-only check wrote the helper", err)
	}
	// Other users run exactly the command that was asked for.
	user := Config{User: "admin", Host: "192.0.2.1"}
	if got := remoteCommand(context.Background(), user, "sudo -n true"); got != "sudo -n true" {
		t.Fatalf("the command of another user changed: %q", got)
	}
	// A server with sudo keeps using it.
	writeProgram(t, filepath.Join(server.dir, "bin", "sudo"), "echo real")
	res, err := r.Exec(context.Background(), rootConfig, "sudo echo done")
	if err != nil || res.Stdout != "real\n" || server.hasHelper() {
		t.Fatalf("output %q, %v, helper %t", res.Stdout, err, server.hasHelper())
	}
}

func TestSudoHelperReplacesAnOlderVersionAndIsRemoved(t *testing.T) {
	server := newRootServer(t)
	if err := os.Mkdir(server.helper, 0o755); err != nil {
		t.Fatal(err)
	}
	writeProgram(t, filepath.Join(server.helper, "sudo"), "echo old")
	r := &Runner{}
	for range 2 {
		res, err := r.Exec(context.Background(), rootConfig, "sudo echo new")
		if err != nil || res.Stdout != "new\n" {
			t.Fatalf("output %q, %v", res.Stdout, err)
		}
	}
	if files, _ := os.ReadDir(server.helper); len(files) != 1 {
		t.Fatalf("temporary files were left: %v", files)
	}
	if _, err := r.Exec(context.Background(), rootConfig, SudoHelperCleanup(rootConfig)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(server.helper); !os.IsNotExist(err) {
		t.Fatal("the helper was not removed", err)
	}
	if SudoHelperCleanup(Config{User: "admin"}) != "" {
		t.Fatal("another user removes a helper that it never wrote")
	}
}

// Every remote command goes through this package, so the helper covers every use of sudo as long
// as the use has no option that the helper refuses and no path that skips it.
func TestNoUseOfSudoBypassesTheHelper(t *testing.T) {
	option := regexp.MustCompile(`\bsudo\s+(-n\s+)?-\S*`)
	path := regexp.MustCompile(`/s?bin/sudo\b`)
	client := regexp.MustCompile(`exec\.Command(Context)?\([^)\n]*"(ssh|scp|sftp|rsync)"`)
	uses := 0
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || strings.HasSuffix(file, "_test.go") || filepath.Base(file) == "sudo.go" || strings.Contains(filepath.ToSlash(file), "/runtimeassets/assets/") {
				return err
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			uses += bytes.Count(raw, []byte("sudo "))
			for _, m := range option.FindAllString(string(raw), -1) {
				if m != "sudo -n" {
					t.Errorf("%s: %q uses an option that the helper refuses", file, m)
				}
			}
			if m := path.Find(raw); m != nil {
				t.Errorf("%s: %q does not find the helper", file, m)
			}
			if m := client.Find(raw); m != nil && filepath.Base(filepath.Dir(file)) != "ssh" {
				t.Errorf("%s: %q connects without this package", file, m)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if uses < 50 {
		t.Fatalf("found only %d uses of sudo: the search is broken", uses)
	}
}
