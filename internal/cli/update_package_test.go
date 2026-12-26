package cli

import (
	"strings"
	"testing"
)

func TestUpdateNamesTheCommandOfThePackageManager(t *testing.T) {
	for path, want := range map[string]string{
		"/opt/homebrew/Cellar/xraykeeper/2.2.0/bin/xraykeeper":              "brew upgrade xraykeeper",
		"/home/linuxbrew/.linuxbrew/Cellar/xraykeeper/2.2.0/bin/xraykeeper": "brew upgrade xraykeeper",
		`C:\Users\user\scoop\apps\xraykeeper\current\xraykeeper.exe`:        "scoop update xraykeeper",
		"/usr/bin/xraykeeper":                  "",
		"/home/user/xraykeeper-cli/xraykeeper": "",
	} {
		if got := packageCommand(path); got != want {
			t.Errorf("packageCommand(%q) = %q, want %q", path, got, want)
		}
	}
	text := updateReport{CLI: "2.2.0", Latest: "2.3.0", Command: "brew upgrade xraykeeper"}.text()
	if !strings.Contains(text, "Install it with `brew upgrade xraykeeper`, then run `xraykeeper update` again.") {
		t.Errorf("no command in the hint: %s", text)
	}
}
