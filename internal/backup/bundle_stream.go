package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// StreamVerifier checks the exact bytes of a bundle as they pass, without
// writing them to disk. It proves that a packed archive holds the same bundle
// a full inspection accepted; it does not inspect the database's contents.
type StreamVerifier struct {
	files             map[string]Artifact
	manifest, sidecar []byte
}

// Add reads one bundle file, named relative to the bundle directory.
func (v *StreamVerifier) Add(ctx context.Context, name string, r io.Reader) error {
	if v.files == nil {
		v.files = map[string]Artifact{}
	}
	if _, repeated := v.files[name]; repeated || len(v.files) > maxArtifacts+3 {
		return invalid()
	}
	var kept bytes.Buffer
	h := sha256.New()
	out := io.Writer(h)
	// The caller bounds the whole stream; only the kept files need their own limit.
	switch name {
	case "manifest.json":
		out, r = io.MultiWriter(h, &kept), io.LimitReader(r, maxManifestBytes+1)
	case "manifest.sha256":
		out, r = io.MultiWriter(h, &kept), io.LimitReader(r, 65+1)
	}
	n, err := io.Copy(out, contextReader{ctx, r})
	if err != nil {
		return retentionReadError(ctx, err)
	}
	if kept.Len() > maxManifestBytes {
		return invalid()
	}
	switch name {
	case "manifest.json":
		v.manifest = kept.Bytes()
	case "manifest.sha256":
		v.sidecar = kept.Bytes()
	}
	v.files[name] = Artifact{SHA256: hex.EncodeToString(h.Sum(nil)), Bytes: n}
	return nil
}

// Finish requires exactly the files the bundle's own manifest names.
func (v *StreamVerifier) Finish(id string) (InspectedSource, error) {
	var m Manifest
	if len(v.sidecar) != 65 || v.sidecar[64] != '\n' || string(v.sidecar[:64]) != v.files["manifest.json"].SHA256 {
		return InspectedSource{}, invalid()
	}
	if strictjson.Decode(v.manifest, &m) != nil || !validManifest(m) || m.ID != id || len(v.files) != len(m.Artifacts)+3 {
		return InspectedSource{}, invalid()
	}
	if canonical, err := canonicalManifest(m); err != nil || !bytes.Equal(canonical, v.manifest) {
		return InspectedSource{}, invalid()
	}
	for _, a := range append([]Artifact{m.Database}, m.Artifacts...) {
		if got := v.files[a.Path]; got.SHA256 != a.SHA256 || got.Bytes != a.Bytes {
			return InspectedSource{}, invalid()
		}
	}
	s, err := summary(m, "", "verified")
	return InspectedSource{Summary: s, ManifestSHA256: v.files["manifest.json"].SHA256}, err
}
