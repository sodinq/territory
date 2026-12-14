// Command trctl is the territory command-line client: the tool that turns a
// machine into a cluster, joins nodes to it, and manages workloads.
package main

import (
	"os"

	"github.com/sodinq/territory/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
