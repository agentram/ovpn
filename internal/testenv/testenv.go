// Package testenv isolates tests from the operator's own workspace.
package testenv

import (
	"fmt"
	"os"
	"testing"
)

// Run runs the tests of a package with HOME in a temporary directory and without the
// key and token variables, so no test reads or writes the real ~/.xraykeeper.
func Run(m *testing.M) int {
	home, err := os.MkdirTemp("", "xraykeeper-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "testenv:", err)
		return 1
	}
	defer os.RemoveAll(home)
	for key, value := range map[string]string{"HOME": home, "USERPROFILE": home} {
		if err := os.Setenv(key, value); err != nil {
			fmt.Fprintln(os.Stderr, "testenv:", err)
			return 1
		}
	}
	for _, key := range []string{"XRAYKEEPER_SECRET_KEY", "XRAYKEEPER_AGENT_TOKEN"} {
		_ = os.Unsetenv(key)
	}
	return m.Run()
}
