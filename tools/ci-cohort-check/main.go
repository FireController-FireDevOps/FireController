// ci-cohort-check runs two built-in offline cohort fixtures. It never sends a provider request.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "ci-cohort-check takes no arguments and runs only built-in offline fixtures")
		os.Exit(2)
	}
	stable, stableErr := reviewprovider.RunCICohortFixture(context.Background(), false)
	moving, movingErr := reviewprovider.RunCICohortFixture(context.Background(), true)
	if stableErr != nil || movingErr != nil || stable.State != "matched" || moving.State != "inconclusive" || stable.Requests != 5 || moving.Requests != 5 {
		fmt.Fprintln(os.Stderr, "offline CI suite cohort qualification failed")
		os.Exit(1)
	}
	out := struct {
		Source string                              `json:"source"`
		Stable reviewprovider.CISuiteQualification `json:"stable"`
		Moving reviewprovider.CISuiteQualification `json:"moving"`
	}{"built_in_fixture", stable, moving}
	if json.NewEncoder(os.Stdout).Encode(out) != nil {
		os.Exit(1)
	}
}
