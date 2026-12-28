//go:build linux || darwin

package clientupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyReleaseBoundsSourceManifest(t *testing.T) {
	dir := t.TempDir()
	if err := extract(t.Context(), bytes.NewReader(newRelease(revisionA).archive(t)), dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "source.json")
	manifest, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Whitespace preserves an otherwise valid manifest. At the exact bound
	// validation succeeds; one extra byte must not be interpreted as EOF.
	padded := append(manifest, bytes.Repeat([]byte(" "), maxSourceManifestBytes-len(manifest))...)
	if err := os.WriteFile(path, padded, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease(dir, revisionA); err != nil {
		t.Fatal("manifest at the size boundary rejected", err)
	}
	if err := os.WriteFile(path, append(padded, ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease(dir, revisionA); err == nil || !strings.Contains(err.Error(), "manifest is too large") {
		t.Fatal("oversize manifest did not fail its size check", err)
	}
}

func TestExtractBoundsHiddenPAXMetadata(t *testing.T) {
	const block = 512
	// A real ordinary payload must not consume the metadata budget.
	body := bytes.Repeat([]byte("x"), 8192)
	var ordinary bytes.Buffer
	writer := tar.NewWriter(&ordinary)
	if err := writer.WriteHeader(&tar.Header{Name: "first", Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	first := ordinary.Bytes()[:ordinary.Len()-2*block]

	var pax bytes.Buffer
	writer = tar.NewWriter(&pax)
	if err := writer.WriteHeader(&tar.Header{Name: "last", Mode: 0o644, Typeflag: tar.TypeReg, Format: tar.FormatPAX,
		PAXRecords: map[string]string{"comment": strings.Repeat("p", 2048)}}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	// Retain only the generated extension record, without the real file
	// header or archive terminator. tar.Next consumes these records internally.
	hidden := pax.Bytes()[:pax.Len()-3*block]
	if len(hidden) <= block || hidden[156] != tar.TypeXHeader {
		t.Fatal("fixture lacks a hidden PAX extension")
	}
	exact := int64(len(hidden) + 4*block) // first and last headers, two end blocks
	archive := func(extra bool) []byte {
		t.Helper()
		var compressed bytes.Buffer
		zipped := gzip.NewWriter(&compressed)
		if _, err := zipped.Write(first); err != nil {
			t.Fatal(err)
		}
		if extra {
			if _, err := zipped.Write(hidden); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := zipped.Write(pax.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := zipped.Close(); err != nil {
			t.Fatal(err)
		}
		return compressed.Bytes()
	}
	valid := t.TempDir()
	if err := extractWithMetadataBudget(t.Context(), bytes.NewReader(archive(false)), valid, exact); err != nil {
		t.Fatal("valid payload plus exact metadata allowance rejected", err)
	}
	if got, err := os.ReadFile(filepath.Join(valid, "first")); err != nil || !bytes.Equal(got, body) {
		t.Fatal("normal file was not extracted", err)
	}
	if _, err := os.Stat(filepath.Join(valid, "last")); err != nil {
		t.Fatal("normal PAX entry was not extracted", err)
	}
	refused := t.TempDir()
	if err := extractWithMetadataBudget(t.Context(), bytes.NewReader(archive(true)), refused, exact); !errors.Is(err, errTarBudget) {
		t.Fatal("hidden extension bypassed budget", err)
	}
	if _, err := os.Stat(filepath.Join(refused, "last")); !os.IsNotExist(err) {
		t.Fatal("entry after excessive hidden metadata was created", err)
	}
	// Exhaustion exactly between tar headers must also be an explicit
	// failure rather than io.EOF, even after one valid file was written.
	if err := extractWithMetadataBudget(t.Context(), bytes.NewReader(archive(false)), t.TempDir(), int64(block)); !errors.Is(err, errTarBudget) {
		t.Fatal("exhausted metadata budget masqueraded as successful EOF", err)
	}
}
