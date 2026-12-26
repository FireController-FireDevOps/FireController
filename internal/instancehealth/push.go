package instancehealth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"
)

const (
	// Leave time for the caller to return status within the daemon write deadline.
	pushTimeout     = 5 * time.Second
	pushRepeatAfter = 24 * time.Hour
	maxPushURLBytes = 512
)

var errPushConfig = errors.New("the health push URL file is unavailable, unsuitable, fails Unix mode checks, or does not contain one HTTPS topic URL")

// Pusher posts plain-text notices to one ntfy topic URL. The URL is a
// secret: it is never logged, returned or included in errors.
type Pusher struct {
	target string
	client *http.Client
}

// LoadPusher reads one HTTPS topic URL from a private regular file.
// It checks Unix group/other mode bits. Windows ACL privacy must be verified
// by the administrator; this function does not inspect Windows ACLs.
func LoadPusher(path string) (*Pusher, error) {
	target, err := loadPrivateURL(path)
	if err != nil {
		return nil, err
	}
	return NewPusher(target, nil), nil
}

func loadPrivateURL(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 || info.Size() > maxPushURLBytes {
		return "", errPushConfig
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errPushConfig
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return "", errPushConfig
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxPushURLBytes+1))
	if err != nil || len(raw) > maxPushURLBytes {
		return "", errPushConfig
	}
	target := strings.TrimSpace(string(raw))
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || strings.Trim(parsed.Path, "/") == "" || strings.ContainsAny(target, " \t\r\n") {
		return "", errPushConfig
	}
	return target, nil
}

// NewPusher is also the test seam for a loopback receiver.
func NewPusher(target string, client *http.Client) *Pusher {
	if client == nil {
		client = &http.Client{Timeout: pushTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Pusher{target: target, client: client}
}

const pushTitleLimit = 200

var errPushFailed = errors.New("health push failed")

// Send posts one notice. Errors never contain the topic URL.
func (p *Pusher) Send(ctx context.Context, title, priority, body string) error {
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.target, bytes.NewBufferString(short(body, 3000)))
	if err != nil {
		return errPushFailed
	}
	request.Header.Set("Title", short(title, pushTitleLimit))
	request.Header.Set("Priority", priority)
	request.Header.Set("Tags", "warning")
	request.Header.Set("Content-Type", "text/plain; charset=utf-8")
	response, err := p.client.Do(request)
	if err != nil {
		return errPushFailed
	}
	// The status alone decides acceptance; provider text is never consumed.
	_ = response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return errPushFailed
	}
	return nil
}
