package machine

import (
	"os"
	"testing"

	"xraykeeper/internal/testenv"
)

func TestMain(m *testing.M) {
	os.Exit(testenv.Run(m))
}
