package main

import (
	"context"
	"flag"
	"io"

	"github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
)

// runCatalogCheckCommand loads a review catalog exactly as daemon startup
// does. The deploy helper runs the candidate binary against the live catalog
// before rollout, and an operator runs the live binary against an edited copy
// before replacing it, so a catalog the binary cannot read never reaches a
// starting daemon (21 Dec 2026 crash loop).
func runCatalogCheckCommand(_ context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("catalog-check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("review-catalog", "", "private review catalog to check")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *path == "" {
		_, _ = io.WriteString(stderr, "usage: fcd catalog-check --review-catalog PATH\n")
		return 2
	}
	if _, err := reviewruntime.LoadCatalog(*path); err != nil {
		_, _ = io.WriteString(stderr, "review catalog rejected: "+err.Error()+"\n")
		return 1
	}
	_, _ = io.WriteString(stdout, "{\"catalog\":\"valid\"}\n")
	return 0
}
