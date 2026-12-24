package pagepicture

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
)

func TestOnlyAProtectedConnectionCarriesASignIn(t *testing.T) {
	f := setup(t)
	for _, tc := range []struct {
		service, origin string
		allowed         bool
	}{
		{"http://127.0.0.1:8090", site, true},
		{"http://localhost:8090", site, true},
		{"http://[::1]:8090", "https://fc.example", true},
		{"https://pictures.example", "https://fc.example", true},
		{"http://pictures:8090", "https://fc.example", false},
		{"http://firecontroller-page-pictures:8090", "http://127.0.0.1", false},
		{"http://10.0.0.7:8090", site, false},
		// The browser would have to come back over plain HTTP.
		{"https://pictures.example", "http://127.0.0.1", false},
		// Not prepared by Listen.
		{SocketService, site, false},
	} {
		config := Config{Service: tc.service, Origin: tc.origin}
		if err := config.Validate(); err != nil {
			t.Errorf("%s: the daemon would not start: %v", tc.service, err)
		}
		if (config.Warning() == "") != tc.allowed {
			t.Errorf("%s for %s: %q", tc.service, tc.origin, config.Warning())
		}
		if !tc.allowed {
			f.handler.config = config
			code(t, f.get(t.Context(), "project-a", "worker", jobsPage), 503, pagepicturemodel.CodeUnprotected)
		}
	}
	if len(f.asked) != 0 {
		t.Fatal("a refused connection was used")
	}
}

func TestSocketsConnectBothWays(t *testing.T) {
	// Unix socket paths are short, so not t.TempDir.
	data, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	config := Config{Service: SocketService, Origin: "http://127.0.0.1"}
	predecessor, err := config.Listen(data)
	if err != nil {
		t.Fatal(err)
	}
	successor, err := config.Listen(data)
	if err != nil {
		t.Fatal(err)
	}
	_ = predecessor.Close()
	defer successor.Close()
	folder := filepath.Join(data, SocketFolder)
	back, err := net.Dial("unix", filepath.Join(folder, siteSocket))
	if err != nil {
		t.Fatal("the site's socket went away with its predecessor: ", err)
	}
	_ = back.Close()

	service, err := net.Listen("unix", filepath.Join(folder, serviceSocket))
	if err != nil {
		t.Fatal(err)
	}
	browser := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.URL.Path) }))
	_ = browser.Listener.Close()
	browser.Listener = service
	browser.Start()
	defer browser.Close()
	client := &http.Client{Transport: config.transport()}
	defer client.CloseIdleConnections()
	response, err := client.Post(config.captureURL(), "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if got, _ := io.ReadAll(response.Body); string(got) != "/capture" || config.Warning() != "" {
		t.Fatalf("%q, %q", got, config.Warning())
	}

	if err := os.Chmod(folder, 0755); err != nil {
		t.Fatal(err)
	}
	open := Config{Service: SocketService, Origin: "http://127.0.0.1"}
	if listener, err := open.Listen(data); err == nil {
		_ = listener.Close()
		t.Fatal("a folder others can open was accepted")
	}
	if open.Warning() == "" {
		t.Fatal("pictures stayed on without a private folder")
	}
}

func TestALoopbackNameMustLeadToALoopbackAddress(t *testing.T) {
	transport := Config{Service: "http://localhost:1", Origin: site}.transport()
	if connection, err := transport.DialContext(t.Context(), "tcp", "192.0.2.1:80"); err == nil || connection != nil {
		t.Fatal("connected to another address")
	} else if err.Error() != "dial tcp 192.0.2.1:80: the page picture service is not on a loopback address" {
		t.Fatal(err)
	}
}
