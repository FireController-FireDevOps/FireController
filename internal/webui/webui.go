// Package webui serves only the embedded browser build and its known UI routes.
package webui

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"html"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/publicsitemodel"
)

// all: keeps the tracked .gitkeep embeddable so a checkout without a browser
// build still compiles; the UI then answers 503 browser_unavailable.
//
//go:embed all:assets
var assets embed.FS

const contentSecurityPolicy = "default-src 'self'; connect-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

var bundledHash = regexp.MustCompile(`-[A-Za-z0-9_-]{8}\.[a-z0-9]+$`)

// PageText names the project published at an address, for link previews.
type PageText func(ctx context.Context, address string) (title, description string, ok bool)

// Handler serves the compiled browser without access to the host filesystem.
func Handler(text PageText) http.Handler {
	files, err := fs.Sub(assets, "assets")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			securityHeaders(w)
			writeError(w, r, "browser_unavailable", "The browser build is unavailable.", http.StatusServiceUnavailable)
		})
	}
	return handlerFS(files, text)
}

func handlerFS(files fs.FS, text PageText) http.Handler {
	compressed := compressAssets(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w)
		path := r.URL.Path
		if !safePath(r) || reservedPath(path) {
			writeError(w, r, "not_found", "This browser resource is unavailable.", http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeError(w, r, "method_not_allowed", "Use GET or HEAD for browser resources.", http.StatusMethodNotAllowed)
			return
		}
		name, contentType, cache := "", "", "no-store"
		if path == "/browser-build.json" {
			serveBrowserBuild(w, r, files)
			return
		}
		if uiRoute(path) {
			name, contentType = "index.html", "text/html; charset=utf-8"
		} else if path == "/third-party-licenses.txt" {
			name, contentType = "third-party-licenses.txt", "text/plain; charset=utf-8"
		} else if path == "/notifications.js" {
			// At the root, because a background script only covers the pages below it.
			name, contentType = "notifications.js", "text/javascript; charset=utf-8"
		} else if path == "/assets/site.webmanifest" {
			name, contentType = "assets/site.webmanifest", "application/manifest+json"
		} else if strings.HasPrefix(path, "/assets/") {
			name = strings.TrimPrefix(path, "/")
			contentType = assetType(name)
			if contentType != "" && bundledHash.MatchString(name) {
				cache = "public, max-age=31536000, immutable"
			}
		}
		if name == "" || contentType == "" {
			writeError(w, r, "not_found", "This browser resource is unavailable.", http.StatusNotFound)
			return
		}
		variant := compressed[name]
		accepted := r.Header.Values("Accept-Encoding")
		if variant.gzip != nil || variant.brotli != nil {
			w.Header().Add("Vary", "Accept-Encoding")
		}
		var data []byte
		switch core.PreferredPrecompressedEncoding(accepted, variant.brotli != nil, variant.gzip != nil) {
		case "br":
			data = variant.brotli
			w.Header().Set("Content-Encoding", "br")
		case "gzip":
			data = variant.gzip
			w.Header().Set("Content-Encoding", "gzip")
		default:
			var err error
			data, err = fs.ReadFile(files, name)
			if err != nil {
				if name == "index.html" {
					writeError(w, r, "browser_unavailable", "The browser build is unavailable.", http.StatusServiceUnavailable)
				} else {
					writeError(w, r, "not_found", "This browser resource is unavailable.", http.StatusNotFound)
				}
				return
			}
		}
		if name == "index.html" {
			data = withPageText(r, data, text)
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", cache)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	})
}

const (
	serviceName        = "FireController"
	serviceDescription = "See what your AI agents are doing, and what needs you."
	pageTitle          = "<title>" + serviceName + "</title>"
)

// withPageText gives the page the title and description other apps show for a
// shared link. Only a published project's own address names the project; every
// other page, an unpublished project's included, says the same general text.
func withPageText(r *http.Request, page []byte, text PageText) []byte {
	title, description := serviceName, serviceDescription
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if text != nil && len(parts) == 2 && (parts[0] == "projects" || parts[0] == "public") {
		if name, line, ok := text(r.Context(), parts[1]); ok {
			title, description = name, line
		}
	}
	title, description = html.EscapeString(title), html.EscapeString(description)
	return bytes.Replace(page, []byte(pageTitle), []byte("<title>"+title+"</title>"+
		`<meta name="description" content="`+description+`" />`+
		`<meta property="og:type" content="website" />`+
		`<meta property="og:site_name" content="`+serviceName+`" />`+
		`<meta property="og:title" content="`+title+`" />`+
		`<meta property="og:description" content="`+description+`" />`+
		`<meta name="twitter:card" content="summary" />`), 1)
}

// The public build emits its bundles directly in assets. Only retain useful
// variants of existing immutable JS/CSS; never compress request-derived data.
//
// The build adds Brotli copies (webapp/scripts/finish-embed.mjs), because Go has
// no Brotli writer. A build without them is served as gzip.
type assetVariants struct{ gzip, brotli []byte }

func compressAssets(files fs.FS) map[string]assetVariants {
	variants := make(map[string]assetVariants)
	entries, err := fs.ReadDir(files, "assets")
	if err != nil {
		return variants
	}
	for _, entry := range entries {
		name := "assets/" + entry.Name()
		if entry.IsDir() || !bundledHash.MatchString(name) || (!strings.HasSuffix(name, ".js") && !strings.HasSuffix(name, ".css")) {
			continue
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			continue
		}
		var variant assetVariants
		if brotli, err := fs.ReadFile(files, name+".br"); err == nil && len(brotli) > 0 && len(brotli) < len(data) {
			variant.brotli = brotli
		}
		var buf bytes.Buffer
		writer := gzip.NewWriter(&buf)
		_, writeErr := writer.Write(data)
		closeErr := writer.Close()
		if writeErr == nil && closeErr == nil && buf.Len() < len(data) {
			variant.gzip = buf.Bytes()
		}
		if variant.gzip != nil || variant.brotli != nil {
			variants[name] = variant
		}
	}
	return variants
}

func securityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// Reject ambiguous escaping and path normalization instead of redirecting a
// traversal or an encoded separator into a permitted SPA route.
func safePath(r *http.Request) bool {
	path := r.URL.Path
	if path == "" || len(path) > 2048 || path[0] != '/' || strings.ContainsAny(path, "%\\") {
		return false
	}
	if path == "/" {
		return r.URL.RawPath == ""
	}
	segments := strings.Split(path[1:], "/")
	jobRoute := len(segments) == 4 && segments[0] == "projects" && segments[2] == "jobs" && uiRoute(path)
	if r.URL.RawPath != "" {
		// A job link uses encodeURIComponent on exactly its final segment.
		// Keep the rest of the path under the existing canonical-escape rule.
		if !jobRoute {
			return false
		}
		prefix := (&url.URL{Path: "/projects/" + segments[1] + "/jobs/"}).EscapedPath()
		if r.URL.RawPath != prefix+browserJobSegment(segments[3]) {
			return false
		}
	}
	for i, segment := range segments {
		if jobRoute && i == 3 {
			// uiRoute verified the retained job identity and exact route shape.
			continue
		}
		if segment == "" || segment[0] == '.' {
			return false
		}
		for _, ch := range segment {
			if !asciiID(ch) && ch != '.' {
				return false
			}
		}
	}
	return true
}

func reservedPath(path string) bool {
	for _, prefix := range []string{"/api", "/healthz", "/readyz"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func uiRoute(path string) bool {
	if path == "/" {
		return true
	}
	if path == "/oauth/authorize" || path == "/oauth/apps" {
		return true
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) >= 2 && parts[0] == "public" && publicsitemodel.ValidSlug(parts[1]) {
		if len(parts) == 2 {
			return true
		}
		if len(parts) == 4 && parts[2] == "history" {
			revision, err := strconv.ParseInt(parts[3], 10, 64)
			return err == nil && revision > 0 && strconv.FormatInt(revision, 10) == parts[3]
		}
		// The pages a visitor can have. The rest need a sign-in, at /projects/.
		switch parts[2] {
		case "project", "changes", "jobs":
			return len(parts) == 3
		case "workers":
			return len(parts) == 3 || len(parts) == 4 && validID(parts[3])
		case "reviews":
			return uiRoute("/projects/" + strings.Join(parts[1:], "/"))
		}
		return false
	}
	if len(parts) < 2 || parts[0] != "projects" || !validID(parts[1]) {
		return false
	}
	if len(parts) == 2 {
		return true
	}
	if len(parts) == 3 {
		return parts[2] == "project" || parts[2] == "changes" || parts[2] == "search" || parts[2] == "jobs" || parts[2] == "inbox" || parts[2] == "workers" || parts[2] == "reviews" || parts[2] == "map" || parts[2] == "notes" || parts[2] == "health" || parts[2] == "settings"
	}
	if len(parts) == 5 && parts[2] == "published" && parts[3] == "history" {
		revision, err := strconv.ParseInt(parts[4], 10, 64)
		return err == nil && revision > 0 && strconv.FormatInt(revision, 10) == parts[4]
	}
	if len(parts) == 4 && parts[2] == "reviews" && parts[3] == "history" {
		return true
	}
	if len(parts) == 6 && parts[2] == "notes" && validID(parts[3]) && parts[4] == "history" {
		revision, err := strconv.ParseInt(parts[5], 10, 64)
		return err == nil && revision > 0 && strconv.FormatInt(revision, 10) == parts[5]
	}
	if (parts[2] == "map" || parts[2] == "project") && len(parts) >= 5 && parts[3] == "entries" && validID(parts[4]) {
		if len(parts) == 5 {
			return true
		}
		if len(parts) == 7 && parts[5] == "history" {
			revision, err := strconv.ParseInt(parts[6], 10, 64)
			return err == nil && revision > 0 && strconv.FormatInt(revision, 10) == parts[6]
		}
	}
	if len(parts) == 5 && parts[2] == "reviews" {
		if parts[3] == "runs" {
			return validID(parts[4])
		}
		if parts[3] == "pulls" {
			number, err := strconv.ParseInt(parts[4], 10, 32)
			return err == nil && number > 0 && strconv.FormatInt(number, 10) == parts[4]
		}
	}
	if len(parts) == 4 && parts[2] == "jobs" {
		return validJobID(parts[3])
	}
	return len(parts) == 4 && (parts[2] == "inbox" || parts[2] == "workers" || parts[2] == "notes" || parts[2] == "health") && validID(parts[3])
}

// Match the service's retained job primary-ID contract, not other UI resource IDs.
func validJobID(value string) bool {
	return value != "" && len(value) <= 128 && utf8.ValidString(value) && value != "." && value != ".." &&
		!strings.ContainsAny(value, "/\\%?#") && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

// browserJobSegment is the UTF-8 encodeURIComponent form used by job links.
func browserJobSegment(value string) string {
	const hex = "0123456789ABCDEF"
	var encoded strings.Builder
	for _, b := range []byte(value) {
		if asciiID(rune(b)) || strings.ContainsRune(".!~*'()", rune(b)) {
			encoded.WriteByte(b)
		} else {
			encoded.WriteByte('%')
			encoded.WriteByte(hex[b>>4])
			encoded.WriteByte(hex[b&15])
		}
	}
	return encoded.String()
}

func validID(value string) bool {
	if len(value) < 1 || len(value) > 128 {
		return false
	}
	for _, ch := range value {
		if !asciiID(ch) {
			return false
		}
	}
	return true
}

func asciiID(ch rune) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_'
}

func assetType(name string) string {
	position := strings.LastIndexByte(name, '.')
	if position == -1 {
		return ""
	}
	switch name[position:] {
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	case ".ttf":
		return "font/ttf"
	case ".otf":
		return "font/otf"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".avif":
		return "image/avif"
	case ".ico":
		return "image/x-icon"
	}
	return ""
}

type headWriter struct{ http.ResponseWriter }

func (headWriter) Write(data []byte) (int, error) { return len(data), nil }

func writeError(w http.ResponseWriter, r *http.Request, code, message string, status int) {
	if r.Method == http.MethodHead {
		w = headWriter{w}
	}
	core.WriteError(w, core.Fail(code, message, status))
}
