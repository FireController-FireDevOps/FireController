package instancehealth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	aliveTimeout = 10 * time.Second
	aliveTries   = 4
	alivePause   = 15 * time.Second
)

var (
	errAliveReadyConfig = errors.New("a public readiness address is required for the outside monitor")
	errAliveNotReady    = errors.New("the public address did not answer, so the outside monitor was not told the controller is alive")
	errAliveNotSent     = errors.New("the outside monitor could not be told that the controller is alive")
)

// Alive tells an outside monitor that the controller works. It only ever says
// "alive": the monitor alerts when that stops, whatever the reason. The ping
// URL is a secret and is never logged, returned or included in errors.
type Alive struct {
	target, ready string
	client        *http.Client
	pause         time.Duration
}

// LoadAlive reads the monitor's https ping URL from a private regular file.
// readyURL is the public readiness address that must answer first.
func LoadAlive(path, readyURL string) (*Alive, error) {
	if strings.TrimSpace(readyURL) == "" {
		return nil, errAliveReadyConfig
	}
	target, err := loadPrivateURL(path)
	if err != nil {
		return nil, err
	}
	return NewAlive(target, readyURL, nil), nil
}

// NewAlive is also the test seam for a loopback receiver.
func NewAlive(target, readyURL string, client *http.Client) *Alive {
	if client == nil {
		client = &http.Client{Timeout: aliveTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Alive{target: target, ready: readyURL, client: client, pause: alivePause}
}

// Ping checks the public address, then tells the monitor.
func (a *Alive) Ping(ctx context.Context) error {
	if strings.TrimSpace(a.ready) == "" || !a.answers(ctx, http.MethodGet, a.ready) {
		return errAliveNotReady
	}
	if !a.answers(ctx, http.MethodPost, a.target) {
		return errAliveNotSent
	}
	return nil
}

// answers reports a 200 within a few tries, so one lost request is not silence.
func (a *Alive) answers(ctx context.Context, method, url string) bool {
	for try := range aliveTries {
		if try > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(a.pause):
			}
		}
		request, err := http.NewRequestWithContext(ctx, method, url, nil)
		if err != nil {
			return false
		}
		response, err := a.client.Do(request)
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		response.Body.Close()
		if response.StatusCode == http.StatusOK {
			return true
		}
	}
	return false
}
