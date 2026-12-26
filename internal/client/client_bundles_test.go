package client_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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
