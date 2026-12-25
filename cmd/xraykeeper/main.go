package main

import (
	"os"

	"xraykeeper/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
