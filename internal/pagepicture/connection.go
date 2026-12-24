package pagepicture

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// SocketService connects both ways through Unix sockets in SocketFolder, a
// private folder of the data directory. The operating system connects such a
// socket only within one machine, and only this daemon's own user can open the
// folder, so no host name or setting has to be believed.
const (
	SocketService = "socket"
	SocketFolder  = "page-pictures"
	// The browser service answers on serviceSocket. The browser opens the site
	// on siteSocket. tools/pageshot/service.mjs has the same names.
	serviceSocket = "service.sock"
	siteSocket    = "site.sock"
)

// Listen opens the socket on which the browser reaches this site. It returns
// nil when the configuration does not use sockets. Call it only while holding
// the daemon lock: it takes the place of an earlier daemon's socket.
func (c *Config) Listen(dataDir string) (net.Listener, error) {
	if c.Service != SocketService {
		return nil, nil
	}
	folder, err := filepath.Abs(filepath.Join(dataDir, SocketFolder))
	if err != nil {
		return nil, err
	}
	// Never remove the folder: the browser service has it mounted.
	if err := os.Mkdir(folder, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(folder)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("the page picture socket folder is not private")
	}
	path := filepath.Join(folder, siteSocket)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	// A daemon that stops late must not remove its successor's socket.
	listener.SetUnlinkOnClose(false)
	c.sockets = folder
	return listener, nil
}

// refused says why this connection may not carry a sign-in, or nothing when
// it may. Plain HTTP and a site on a loopback address both need the browser
// service on this machine, and a host name does not prove that.
func (c Config) refused() string {
	if c.Service == SocketService {
		if c.sockets == "" {
			return "The private folder for the page picture service could not be prepared, so no picture was asked for."
		}
		return ""
	}
	service, _ := url.Parse(c.Service)
	if core.LoopbackHost(service.Hostname()) {
		return ""
	}
	if service.Scheme != "https" {
		return "The page picture service is on another address over plain HTTP, which would expose the sign-in, so no picture was asked for."
	}
	if site, _ := url.Parse(c.Origin); site.Scheme != "https" {
		return "The page picture service is on another address, so the page picture origin must be this site's https origin. No picture was asked for."
	}
	return ""
}

// Warning is refused's reason, for the daemon's log at startup.
func (c Config) Warning() string {
	if c.Service == "" {
		return ""
	}
	return c.refused()
}

func (c Config) captureURL() string {
	if c.Service == SocketService {
		return "http://page-pictures/capture"
	}
	return c.Service + "/capture"
}

func (c Config) transport() *http.Transport {
	transport := &http.Transport{Proxy: nil, MaxIdleConns: 1}
	service, err := url.Parse(c.Service)
	switch {
	case c.Service == SocketService:
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", filepath.Join(c.sockets, serviceSocket))
		}
	case err == nil && service.Scheme == "http":
		// "localhost" is a name too: check the address it led to.
		transport.DialContext = (&net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
			if to, err := netip.ParseAddrPort(address); err != nil || !to.Addr().IsLoopback() {
				return errors.New("the page picture service is not on a loopback address")
			}
			return nil
		}}).DialContext
	}
	return transport
}
