// Package clientbundle implements serving the client bundles built with this
// service, so every machine can install matching fc, fcmcp and fc-wake.
// The canonical contract is in the develop branch's docs/client-updates.md;
// documentation and daemon registration are supplied by later slices.
package clientbundle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// DefaultDirectory is where the container image keeps its bundles.
const DefaultDirectory = "/usr/share/firecontroller/clients"

// chunk is written under its own deadline, so a slow but moving download
// finishes and a stalled one ends.
const (
	chunk        = 256 << 10
	chunkTimeout = 30 * time.Second
)

// Catalog is the set of bundles beside the running service.
type Catalog struct {
	directory string
	manifest  clientbundlemodel.Manifest
}

// Load reads manifest.json. A missing directory or manifest is a service
// without bundles. A manifest that does not match its files is an error, and
// the service then offers none.
func Load(directory string) (*Catalog, error) {
	empty := &Catalog{manifest: clientbundlemodel.Manifest{Bundles: []clientbundlemodel.Bundle{}}}
	data, err := os.ReadFile(filepath.Join(directory, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	var manifest clientbundlemodel.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return empty, fmt.Errorf("client bundle manifest: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return empty, err
	}
	for _, bundle := range manifest.Bundles {
		if err := verifyArchive(archivePath(directory, bundle.Platform), bundle); err != nil {
			return empty, err
		}
	}
	return &Catalog{directory: directory, manifest: manifest}, nil
}

// Verify actual bytes in a bounded, streaming pass before advertising them.
// Check the opened file's shape too, rather than trusting pathname metadata.
func verifyArchive(path string, bundle clientbundlemodel.Bundle) error {
	mismatch := errors.New("client bundle " + bundle.Platform + " does not match its manifest")
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != bundle.Bytes {
		return mismatch
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != bundle.Bytes {
		return mismatch
	}
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(file, bundle.Bytes+1))
	if err != nil {
		return err
	}
	if n != bundle.Bytes || hex.EncodeToString(digest.Sum(nil)) != bundle.SHA256 {
		return mismatch
	}
	return nil
}

// Release is the source commit of the release these bundles were built with,
// which is the running service's own; empty without bundles.
func (c *Catalog) Release() string { return c.manifest.SourceRevision }

func archivePath(directory, platform string) string {
	return filepath.Join(directory, "firecontroller-"+platform+".tar.gz")
}

// Register mounts the manifest and download routes. Downloads stop when
// lifetime ends, so they never hold up a shutdown.
func Register(mux apiroutes.Registrar, store *core.Store, catalog *Catalog, lifetime context.Context) {
	apiroutes.Client(mux).HandleFunc("GET /api/v1/client-bundles", func(w http.ResponseWriter, r *http.Request) {
		if _, err := apiroutes.Authorize(store, r); err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, catalog.manifest)
	})
	apiroutes.Client(mux).HandleFunc("GET /api/v1/client-bundles/{platform}/{sha256}", func(w http.ResponseWriter, r *http.Request) {
		if _, err := apiroutes.Authorize(store, r); err != nil {
			core.WriteError(w, err)
			return
		}
		// The digest pins the download to the manifest the client read, so a
		// deploy in between answers 404 instead of other bytes.
		bundle, ok := catalog.manifest.For(r.PathValue("platform"))
		if !ok || bundle.SHA256 != r.PathValue("sha256") {
			core.WriteError(w, core.Fail("not_found", "This service does not offer that client bundle.", http.StatusNotFound))
			return
		}
		file, err := os.Open(archivePath(catalog.directory, bundle.Platform))
		if err != nil {
			core.WriteError(w, core.Fail("client_bundle_unavailable", "The client bundle could not be read.", http.StatusServiceUnavailable))
			return
		}
		defer file.Close()
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Length", strconv.FormatInt(bundle.Bytes, 10))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		streamBundle(w, file, r.Context(), lifetime)
	})
}

// The lifetime callback interrupts an active write. Serialize deadline changes
// so the next normal chunk cannot accidentally extend a canceled deadline.
func streamBundle(w http.ResponseWriter, file io.Reader, request, lifetime context.Context) {
	controller := http.NewResponseController(w)
	var deadlineMu sync.Mutex
	done := make(chan struct{})
	stop := context.AfterFunc(lifetime, func() {
		deadlineMu.Lock()
		_ = controller.SetWriteDeadline(time.Now())
		deadlineMu.Unlock()
		close(done)
	})
	defer func() {
		// The ResponseWriter must not be used after the handler returns.
		if !stop() {
			<-done
		}
	}()
	for {
		deadlineMu.Lock()
		if lifetime.Err() != nil || request.Err() != nil {
			deadlineMu.Unlock()
			return
		}
		err := controller.SetWriteDeadline(time.Now().Add(chunkTimeout))
		deadlineMu.Unlock()
		if err != nil {
			return
		}
		if _, err := io.CopyN(w, file, chunk); err != nil {
			return
		}
	}
}
