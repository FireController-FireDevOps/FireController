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
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// waitingLimit bounds the line behind the picture being taken.
const waitingLimit = 8

// Config names the browser service and the site it opens. The zero value
// leaves page pictures unavailable whatever the setting says.
type Config struct {
	Service string
	Origin  string
}

func (c Config) Validate() error {
	if c == (Config{}) {
		return nil
	}
	service, err := url.Parse(c.Service)
	if err != nil || service.Scheme != "http" && service.Scheme != "https" || service.Host == "" || service.User != nil || service.Path != "" || service.RawQuery != "" || service.Fragment != "" {
		return errors.New("The page picture service must be an http or https origin without a path.")
	}
	site, err := url.Parse(c.Origin)
	if err != nil || site.Host == "" || c.Origin != site.Scheme+"://"+site.Host || site.Scheme != "https" && !(site.Scheme == "http" && core.LoopbackHost(site.Hostname())) {
		return errors.New("The page picture origin must be this site's https origin without a path.")
	}
	return nil
}

type handler struct {
	store  *core.Store
	config Config
	client *http.Client
	// turn is held by the picture being taken; Go serves blocked senders in
	// arrival order. waiting also counts the holder.
	turn    chan struct{}
	waiting chan struct{}
	wait    time.Duration
}

func Register(mux apiroutes.Registrar, store *core.Store, config Config) {
	h := &handler{store: store, config: config, turn: make(chan struct{}, 1), waiting: make(chan struct{}, waitingLimit+1), wait: pagepicturemodel.WaitBudget,
		client: &http.Client{Transport: &http.Transport{Proxy: nil, MaxIdleConns: 1}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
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
	query, err := core.QueryKeys(r, "validation_failed", "page", "id", "size")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	request := pagepicturemodel.Request{Page: query.Get("page"), ID: query.Get("id"), Size: query.Get("size")}
	path, ok := request.Path(scope.ProjectID)
	if !ok {
		core.WriteError(w, core.Fail("validation_failed", "Name one supported page, its ID when it shows one item, and a size of desktop or phone.", 400))
		return
	}
	if !Enabled(r.Context(), h.store) {
		core.WriteError(w, core.Fail(pagepicturemodel.CodeOff, "Page pictures are turned off on this instance.", 409))
		return
	}
	if h.config.Service == "" {
		core.WriteError(w, core.Fail(pagepicturemodel.CodeUnavailable, "Page pictures are turned on, but no page picture service is set up.", 503))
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

func (h *handler) take(ctx context.Context, scope core.Scope, request pagepicturemodel.Request, path string) (pagepicturemodel.Picture, error) {
	busy := core.Fail(pagepicturemodel.CodeBusy, "Too many page pictures are waiting. Try again shortly.", 429)
	select {
	case h.waiting <- struct{}{}:
		defer func() { <-h.waiting }()
	default:
		return pagepicturemodel.Picture{}, busy
	}
	timer := time.NewTimer(h.wait)
	defer timer.Stop()
	select {
	case h.turn <- struct{}{}:
		defer func() { <-h.turn }()
	case <-timer.C:
		return pagepicturemodel.Picture{}, busy
	case <-ctx.Done():
		return pagepicturemodel.Picture{}, busy
	}
	ctx, cancel := context.WithTimeout(ctx, pagepicturemodel.CaptureBudget)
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
	body, _ := json.Marshal(map[string]string{"origin": h.config.Origin, "path": path, "size": request.Size, "cookie_name": session.CookieName, "cookie_value": session.CookieValue})
	call, err := http.NewRequestWithContext(ctx, http.MethodPost, h.config.Service+"/capture", bytes.NewReader(body))
	if err != nil {
		return pagepicturemodel.Picture{}, failed
	}
	call.Header.Set("Content-Type", "application/json")
	response, err := h.client.Do(call)
	if err != nil {
		return pagepicturemodel.Picture{}, failed
	}
	defer response.Body.Close()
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
