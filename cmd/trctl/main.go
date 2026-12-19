package main

import (
	"os"

	"github.com/sodinq/territory/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
