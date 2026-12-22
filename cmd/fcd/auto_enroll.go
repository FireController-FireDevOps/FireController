package main

import (
	"context"
	"io"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
)

// startAutoEnroll runs automatic enrollment passes for every project with
// rules: every three minutes and soon after the rules change. A failed pass
// reports one diagnostic and retries on the next tick; the merge gate keeps
// holding any PR whose commits it could not check.
func startAutoEnroll(ctx context.Context, execution *reviewexec.Engine, drivers map[string]reviewexec.Driver, stderr io.Writer) <-chan struct{} {
	sources := func(id string) reviewexec.AutoEnrollSource {
		provider, ok := drivers[id].(sourceReaderProvider)
		if !ok {
			return nil
		}
		reader, _ := provider.SourceReader().(reviewexec.AutoEnrollSource)
		return reader
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		const every = 3 * time.Minute
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-execution.AutoEnrollWake():
			}
			projects, err := execution.AutoEnrollProjects(ctx)
			for _, project := range projects {
				if ctx.Err() != nil {
					return
				}
				pass, cancel := context.WithTimeout(ctx, 2*time.Minute)
				if passErr := execution.AutoEnrollPass(pass, project, sources); passErr != nil && err == nil {
					err = passErr
				}
				cancel()
			}
			if err != nil && ctx.Err() == nil {
				diagnostic(stderr, "auto_enroll_incomplete", "Automatic PR enrollment was incomplete. Check the project's provider access, queue and rules.")
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(every)
		}
	}()
	return done
}
