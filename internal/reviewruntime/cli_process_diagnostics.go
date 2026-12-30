package reviewruntime

import (
	"context"
	"log/slog"
)

type cliProcessDiagnostic struct {
	logger                 *slog.Logger
	level                  slog.Level
	message                string
	operationID, attemptID string
}

// Process logging is advisory. A slow sink can occupy only this one daemon-
// lifetime consumer and the bounded queue, never the receipt or capture path.
var cliProcessDiagnostics = make(chan cliProcessDiagnostic, 64)

func init() {
	go drainCLIProcessDiagnostics(cliProcessDiagnostics)
}

func offerCLIProcessDiagnostic(queue chan<- cliProcessDiagnostic, diagnostic cliProcessDiagnostic) {
	select {
	case queue <- diagnostic:
	default:
	}
}

func drainCLIProcessDiagnostics(queue <-chan cliProcessDiagnostic) {
	for diagnostic := range queue {
		attrs := []slog.Attr{slog.String("attempt_id", diagnostic.attemptID)}
		if diagnostic.operationID != "" {
			attrs = append(attrs, slog.String("operation_id", diagnostic.operationID))
		}
		diagnostic.logger.LogAttrs(context.Background(), diagnostic.level, diagnostic.message, attrs...)
	}
}
