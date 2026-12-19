// Command benchcmd runs the fixed benchmark scenario, rewrites the generated
// figures in docs/explanation/performance.md and fails when an envelope check
// is slower than its threshold by more than the documented tolerance.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/sodinq/territory/internal/bench"
)

func main() {
	docPath := flag.String("doc", "docs/explanation/performance.md", "markdown file whose bench markers receive the figures; empty skips writing")
	smoke := flag.Bool("smoke", false, "run the smoke configuration instead of the full scenario")
	flag.Parse()

	cfg := bench.FullConfig()
	if *smoke {
		cfg = bench.SmokeConfig()
	}
	if raw := os.Getenv("TERRITORY_BENCH_ETCD"); raw != "" {
		for endpoint := range strings.SplitSeq(raw, ",") {
			if endpoint = strings.TrimSpace(endpoint); endpoint != "" {
				cfg.EtcdEndpoints = append(cfg.EtcdEndpoints, endpoint)
			}
		}
	}
	report, err := bench.Run(context.Background(), cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
	if *docPath != "" {
		if err := bench.WriteDoc(*docPath, report); err != nil {
			fmt.Fprintln(os.Stderr, "bench:", err)
			os.Exit(1)
		}
	}
	fmt.Print(bench.RenderMarkdown(report))
	if !report.Passed {
		fmt.Fprintln(os.Stderr, "bench: envelope check failed")
		for _, check := range report.Failed() {
			fmt.Fprintf(os.Stderr, "  %s: %.4g %s exceeds limit %.4g %s\n", check.Name, check.Measured, check.Unit, check.Limit, check.Unit)
		}
		os.Exit(1)
	}
}
