// Package pagepicture lets an agent see a FireController page it can already
// read. The browser runs in a separate service (tools/pageshot/service.mjs);
// this package decides who may ask, for which page, and in what order.
package pagepicture

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const (
	// waitingLimit bounds the line behind the picture being taken.
	waitingLimit = 8
	// callerLimit keeps one credential from filling the line, or the wait
	// slots that hosted connections share.
	callerLimit = 3
)

// Config names the browser service and the site it opens. The zero value
// leaves page pictures unavailable whatever the setting says.
type Config struct {
	// Service is SocketService, or an http or https origin.
	Service string
	Origin  string
	// sockets is the private folder Listen prepared for SocketService.
	sockets string
}

func (c Config) Validate() error {
	if c == (Config{}) {
		return nil
	}
	service, err := url.Parse(c.Service)
	if c.Service != SocketService && (err != nil || service.Scheme != "http" && service.Scheme != "https" || service.Host == "" || c.Service != service.Scheme+"://"+service.Host || service.User != nil || service.Path != "" || service.RawQuery != "" || service.Fragment != "") {
		return errors.New("The page picture service must be \"socket\", or an http or https origin without a path.")
	}
	site, err := url.Parse(c.Origin)
	if err != nil || site.Host == "" || c.Origin != site.Scheme+"://"+site.Host || site.Scheme != "https" && !(site.Scheme == "http" && core.LoopbackHost(site.Hostname())) {
		return errors.New("The page picture origin must be this site's https origin without a path.")
	}
	// The browser service compares this exact string with URL.origin, which
	// strips default/empty ports and serializes other ports in decimal.
	if port := site.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || strconv.FormatUint(value, 10) != port ||
			site.Scheme == "https" && value == 443 || site.Scheme == "http" && value == 80 {
			return errors.New("Use the browser's canonical page picture origin port: omit default ports (:443 or :80) and use decimal without leading zeros for other ports.")
		}
	} else if strings.HasSuffix(site.Host, ":") {
		return errors.New("Omit the empty port from the page picture origin.")
	}
	return nil
}

type pictureTurn struct {
	caller string
	ready  chan struct{}
}

type handler struct {
	// lifetime ends with the daemon, so pictures never delay its shutdown.
	lifetime context.Context
	store    *core.Store
	config   Config
	client   *http.Client
	// Admission under mu defines FIFO order; the front includes the holder.
	wait    time.Duration
	mu      sync.Mutex
	queue   []*pictureTurn
	callers map[string]int
}

func Register(mux apiroutes.Registrar, store *core.Store, config Config, lifetime context.Context) {
	h := &handler{lifetime: lifetime, callers: make(map[string]int), store: store, config: config, wait: pagepicturemodel.WaitBudget,
		client: &http.Client{Transport: config.transport(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	h.register(mux)
}

func (h *handler) register(mux apiroutes.Registrar) {
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/page-picture", h.read)
}

// Enabled reports the instance setting; it is off unless an operator turned it on.
func Enabled(ctx context.Context, store *core.Store) bool {
	return opvars.On(ctx, store, "", settingsmodel.PagePictures)
}

func (h *handler) read(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	query, err := core.QueryKeys(r, "validation_failed", "page", "size", "scroll_to")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	request := pagepicturemodel.Request{Page: query.Get("page"), Size: query.Get("size"), ScrollTo: query.Get("scroll_to")}
	path, ok := request.Path(scope.ProjectID)
	if !ok {
		core.WriteError(w, core.Fail("validation_failed", "Give a page address below the project, such as jobs/JOB_ID or settings?section=reviews, and a size of desktop or phone.", 400))
		return
	}
	if !Enabled(r.Context(), h.store) {
		core.WriteError(w, turnedOff())
		return
	}
	if h.config.Service == "" {
		core.WriteError(w, core.Fail(pagepicturemodel.CodeUnavailable, "Page pictures are turned on, but no page picture service is set up.", 503))
		return
	}
	if h.config.refused() != "" {
		core.WriteError(w, core.Fail(pagepicturemodel.CodeUnprotected, h.config.refused(), 503))
		return
	}
	// The daemon's ordinary response deadline is shorter than one picture.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(pagepicturemodel.RequestBudget))
	picture, err := h.take(r.Context(), scope, request, path)
	if err == nil {
		// Access may have ended while the browser worked.
		err = h.store.Read(r.Context(), scope, func(context.Context, *sql.Tx) error { return nil })
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	core.WriteJSON(w, http.StatusOK, picture)
}

func turnedOff() error {
	return core.Fail(pagepicturemodel.CodeOff, "Page pictures are turned off on this instance.", 409)
}

func (h *handler) join(caller string) *pictureTurn {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.callers[caller] >= callerLimit || len(h.queue) >= waitingLimit+1 {
		return nil
	}
	turn := &pictureTurn{caller: caller, ready: make(chan struct{})}
	h.callers[caller]++
	h.queue = append(h.queue, turn)
	if len(h.queue) == 1 {
		close(turn.ready)
	}
	return turn
}

func (h *handler) leave(turn *pictureTurn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, queued := range h.queue {
		if queued != turn {
			continue
		}
		copy(h.queue[i:], h.queue[i+1:])
		h.queue[len(h.queue)-1] = nil
		h.queue = h.queue[:len(h.queue)-1]
		if h.callers[turn.caller]--; h.callers[turn.caller] == 0 {
			delete(h.callers, turn.caller)
		}
		if i == 0 && len(h.queue) != 0 {
			close(h.queue[0].ready)
		}
		return
	}
}

func (h *handler) take(ctx context.Context, scope core.Scope, request pagepicturemodel.Request, path string) (pagepicturemodel.Picture, error) {
	busy := core.Fail(pagepicturemodel.CodeBusy, "Too many page pictures are waiting. Try again shortly.", 429)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(h.lifetime, cancel)()
	deadline := time.Now().Add(h.wait)
	turn := h.join(scope.PrincipalID)
	if turn == nil {
		return pagepicturemodel.Picture{}, busy
	}
	defer h.leave(turn)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-turn.ready:
	case <-timer.C:
		return pagepicturemodel.Picture{}, busy
	case <-ctx.Done():
		return pagepicturemodel.Picture{}, busy
	}
	// The setting may have been turned off, or the caller gone, during the wait.
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return pagepicturemodel.Picture{}, busy
	}

	if !Enabled(ctx, h.store) {
		return pagepicturemodel.Picture{}, turnedOff()
	}
	ctx, cancel = context.WithTimeout(ctx, pagepicturemodel.CaptureBudget)
	defer cancel()
	return h.capture(ctx, scope, request, path)
}

func (h *handler) capture(ctx context.Context, scope core.Scope, request pagepicturemodel.Request, path string) (pagepicturemodel.Picture, error) {
	failed := core.Fail(pagepicturemodel.CodeFailed, "The page picture could not be taken.", 502)
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return pagepicturemodel.Picture{}, failed
	}
	session, err := h.store.CreatePictureSession(ctx, scope, hex.EncodeToString(id[:]), strings.HasPrefix(h.config.Origin, "https://"))
	if err != nil {
		return pagepicturemodel.Picture{}, err
	}
	body, _ := json.Marshal(map[string]string{"origin": h.config.Origin, "path": path, "size": request.Size, "scroll_to": request.ScrollTo, "cookie_name": session.CookieName, "cookie_value": session.CookieValue})
	call, err := http.NewRequestWithContext(ctx, http.MethodPost, h.config.captureURL(), bytes.NewReader(body))
	if err != nil {
		return pagepicturemodel.Picture{}, failed
	}
	call.Header.Set("Content-Type", "application/json")
	response, err := h.client.Do(call)
	if err != nil {
		return pagepicturemodel.Picture{}, failed
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return pagepicturemodel.Picture{}, core.Fail(pagepicturemodel.CodeNoPage, "There is no page at that address.", 404)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, pagepicturemodel.MaxResponseBytes+1))
	var picture pagepicturemodel.Picture
	if err != nil || response.StatusCode != http.StatusOK || len(data) > pagepicturemodel.MaxResponseBytes || json.Unmarshal(data, &picture) != nil ||
		len(picture.Text) > pagepicturemodel.MaxTextBytes {
		return pagepicturemodel.Picture{}, failed
	}
	if image, err := base64.StdEncoding.DecodeString(picture.Image); err != nil || len(image) > pagepicturemodel.MaxImageBytes || !bytes.HasPrefix(image, []byte("\x89PNG\r\n\x1a\n")) {
		return pagepicturemodel.Picture{}, failed
	}
	picture.Path, picture.Size = path, request.Size
	if picture.FailedRequests == nil {
		picture.FailedRequests = []string{}
	}
	return picture, nil
}
