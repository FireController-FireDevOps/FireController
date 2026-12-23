package core

import (
	"context"
	"net/http"
)

const (
	// WorkerPauseRequestedEvent asks a paused worker's running chat to finish
	// up. It is not appended when a worker pauses itself.
	WorkerPauseRequestedEvent = "worker.pause_requested"
	// WorkerResumedEvent makes a wake helper look for messages that waited
	// during the pause.
	WorkerResumedEvent = "worker.resumed"
	// WakePauseHeader opts a wake helper into both events. Clients built before
	// them would refuse the whole page.
	WakePauseHeader = "X-FC-Wake-Pause"
)

type wakePauseKey struct{}

// WithWakePause carries the request's opt-in to the wake feed reads.
func WithWakePause(ctx context.Context, header http.Header) context.Context {
	values := header.Values(WakePauseHeader)
	return context.WithValue(ctx, wakePauseKey{}, len(values) == 1 && values[0] == "1")
}

// IncludesWakePause reports whether the reader accepts pause and resume events.
func IncludesWakePause(ctx context.Context) bool {
	included, _ := ctx.Value(wakePauseKey{}).(bool)
	return included
}
