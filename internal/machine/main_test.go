package machine

import (
	"os"
	"testing"

	"ovpn/internal/testenv"
)

func TestMain(m *testing.M) {
	os.Exit(testenv.Run(m))
}
