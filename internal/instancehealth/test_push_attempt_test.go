package instancehealth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestHealthTestPushCooldownReportsAttempt(t *testing.T) {
	started := time.Now()
	// Use an already reserved attempt. This exercises only the cooldown and
	// does not invoke any transport or supply a notification destination.
	monitor := Monitor{config: Config{Pusher: &Pusher{}}, lastTestPush: started}
	err := monitor.TestPush(t.Context())
	var appErr *core.Error
	if !errors.As(err, &appErr) || appErr.Status != 429 || appErr.Code != "rate_limited" ||
		appErr.Message != "A test push was attempted within the last minute. Retry one minute after the previous attempt." {
		t.Fatalf("expected the cooldown to describe an attempt and retry window, got %v", err)
	}
	if !monitor.lastTestPush.Equal(started) {
		t.Fatal("a rate-limited request restarted the cooldown")
	}
}

func TestLoadPusherRequiresTopicPath(t *testing.T) {
	file := filepath.Join(t.TempDir(), "push-url")
	for _, path := range []string{"", "/", "/health-notices", "/ntfy/health-notices"} {
		target := "https://push.example.test" + path
		if err := os.WriteFile(file, []byte(target+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		pusher, err := LoadPusher(file)
		want := strings.Trim(path, "/") != ""
		if (err == nil && pusher != nil) != want {
			t.Errorf("topic path %q: accepted=%t err=%v", path, pusher != nil, err)
		}
	}
}
