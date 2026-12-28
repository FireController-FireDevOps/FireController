package client_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestDownloadClientBundlePreservesAuthenticationRefusal(t *testing.T) {
	sum := sha256.Sum256([]byte("bundle"))
	bundle := clientbundlemodel.Bundle{Platform: "linux-amd64", SHA256: hex.EncodeToString(sum[:]), Bytes: 6}
	for _, tc := range []struct {
		code   string
		status int
		plain  bool
	}{
		{"unauthorized", http.StatusUnauthorized, false},
		{"forbidden", http.StatusForbidden, false},
		{"unauthorized", http.StatusUnauthorized, true},
		{"forbidden", http.StatusForbidden, true},
	} {
		t.Run(tc.code+"/plain="+map[bool]string{true: "true", false: "false"}[tc.plain], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				if r.URL.Path != "/api/v1/client-bundles/"+bundle.Platform+"/"+bundle.SHA256 || r.Method != http.MethodGet {
					t.Error("download route mismatch")
				}
				if tc.plain {
					http.Error(w, "access refused", tc.status)
				} else {
					core.WriteError(w, core.Fail(tc.code, "access refused", tc.status))
				}
			}))
			defer server.Close()
			var out bytes.Buffer
			err := newClient(t, server).DownloadClientBundle(t.Context(), bundle, &out)
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Code != tc.code || failure.Status != tc.status ||
				!strings.Contains(failure.Action, "current access") || out.Len() != 0 {
				t.Fatalf("authentication refusal changed: %+v, output=%q", failure, out.String())
			}
		})
	}
}

type bundleFailWriter struct{ short, timeout bool }

func (w bundleFailWriter) Write(p []byte) (int, error) {
	if w.short {
		return len(p) - 1, nil
	}
	if w.timeout {
		return 0, context.DeadlineExceeded
	}
	return 0, errors.New("synthetic local write failure")
}

func TestDownloadClientBundleIntegrityAndFailures(t *testing.T) {
	sum := sha256.Sum256([]byte("bundle"))
	bundle := clientbundlemodel.Bundle{Platform: "linux-amd64", SHA256: hex.EncodeToString(sum[:]), Bytes: 6}
	for _, tc := range []struct {
		name, body, code                               string
		status, contentLength                          int
		badChunk, localWrite, shortWrite, localTimeout bool
		wantWritten                                    int
	}{
		{name: "exact", body: "bundle", wantWritten: 6},
		{name: "short", body: "bundl", code: "client_bundle_mismatch", wantWritten: 5},
		{name: "long", body: "bundlextra", code: "client_bundle_mismatch", wantWritten: 7},
		{name: "wrong digest", body: "broken", code: "client_bundle_mismatch", wantWritten: 6},
		{name: "early EOF", body: "bundl", contentLength: 6, code: "connection_failed", wantWritten: 5},
		{name: "malformed chunk", badChunk: true, code: "connection_failed"},
		{name: "unavailable", status: http.StatusNotFound, body: "missing", code: "client_bundle_unavailable"},
		{name: "local failure", body: "bundle", localWrite: true, code: "client_bundle_write_failed"},
		{name: "local short write", body: "bundle", shortWrite: true, code: "client_bundle_write_failed"},
		{name: "local writer timeout", body: "bundle", localTimeout: true, code: "client_bundle_write_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var downloads atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				downloads.Add(1)
				if tc.badChunk {
					conn, wire, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					_, _ = wire.WriteString("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nZZ\r\n")
					_ = wire.Flush()
					return
				}
				if tc.contentLength > 0 {
					w.Header().Set("Content-Length", "6")
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			c := newClient(t, server)
			invalid := bundle
			invalid.SHA256 = "bad"
			if err := c.DownloadClientBundle(t.Context(), invalid, io.Discard); err == nil || downloads.Load() != 0 {
				t.Fatal("invalid bundle sent a download", err, downloads.Load())
			}
			var out bytes.Buffer
			var writer io.Writer = &out
			if tc.localWrite || tc.shortWrite || tc.localTimeout {
				writer = bundleFailWriter{short: tc.shortWrite, timeout: tc.localTimeout}
			}
			err := c.DownloadClientBundle(t.Context(), bundle, writer)
			var failure *client.Error
			if tc.code == "" {
				if err != nil || out.String() != "bundle" {
					t.Fatal("exact bundle refused", err, out.String())
				}
			} else if !errors.As(err, &failure) || failure.Code != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
			if out.Len() != tc.wantWritten || downloads.Load() != 1 {
				t.Fatal("unexpected download size or requests", out.Len(), downloads.Load())
			}
		})
	}
}

func TestClientBundleManifestAndDownloadPreserveConfiguredPrefix(t *testing.T) {
	const prefix = "/tenant//controller"
	sum := sha256.Sum256([]byte("bundle"))
	bundle := clientbundlemodel.Bundle{Platform: "linux-amd64", SHA256: hex.EncodeToString(sum[:]), Bytes: 6}
	manifest := clientbundlemodel.Manifest{SourceRevision: strings.Repeat("a", 40), Bundles: []clientbundlemodel.Bundle{bundle}}
	var manifests, downloads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case prefix + "/api/v1/instance":
			handshake(w)
		case prefix + "/api/v1/client-bundles":
			manifests.Add(1)
			write(w, http.StatusOK, manifest)
		case prefix + "/api/v1/client-bundles/" + bundle.Platform + "/" + bundle.SHA256:
			downloads.Add(1)
			_, _ = io.WriteString(w, "bundle")
		default:
			t.Errorf("unexpected service route: %q", r.URL.EscapedPath())
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c, err := client.New(t.Context(), binding(t, server.URL+prefix))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := c.ClientBundles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	offered, ok := got.For(bundle.Platform)
	if !ok || offered != bundle {
		t.Fatal("manifest did not return the exact bundle", got)
	}
	var output bytes.Buffer
	if err := c.DownloadClientBundle(t.Context(), offered, &output); err != nil || output.String() != "bundle" {
		t.Fatal("download did not preserve the configured prefix", err)
	}
	if manifests.Load() != 1 || downloads.Load() != 1 {
		t.Fatal("expected one manifest and one download", manifests.Load(), downloads.Load())
	}
}
