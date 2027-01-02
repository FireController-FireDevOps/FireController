package offsite

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A crypt remote on a case-sensitive local filesystem lets us reproduce
// Drive's same-name files with the real transport. Two different spellings
// of the encoded name are listed as receipt.json, each with its own body.
func testDuplicateReceipts(t *testing.T, binary string) {
	f := newFixture(t)
	store := t.TempDir()
	password, err := exec.CommandContext(t.Context(), binary, "--config", os.DevNull, "obscure", "local-fixture").Output()
	if err != nil {
		t.Fatal(err)
	}
	conf := "[fixture]\ntype = crypt\ndirectory_name_encryption = false\nremote = " + filepath.ToSlash(store) + "\npassword = " + strings.TrimSpace(string(password)) + "\n"
	if err := os.WriteFile(f.c.RcloneConfig, []byte(conf), 0600); err != nil {
		t.Fatal(err)
	}
	f.c.RcloneBinary = binary
	f.c.Remote = "fixture:copies"
	old := f.bundle(t)
	if _, err := push(t.Context(), f.c, nil); err != nil {
		t.Fatal(err)
	}
	r := *state(t, f.c).LastSuccess
	tr := &rclone{c: f.c, work: t.TempDir()}
	// Prepare a receipt of the same length, but for a different archive.
	wrong := r
	wrong.ArchiveSHA256 = strings.Repeat("1", 64)
	input := filepath.Join(t.TempDir(), "receipt.json")
	if err := writeJSON(input, wrong); err != nil {
		t.Fatal(err)
	}
	if err := tr.put(t.Context(), input, "fixture:other/receipt.json"); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Join(store, "other"))
	if err != nil || len(files) != 1 {
		t.Fatal("fixture receipt missing", err)
	}
	leaf := files[0].Name()
	dir := filepath.Join(store, "copies", f.c.InstanceID, old.ID)
	first := filepath.Join(dir, leaf)
	second := filepath.Join(dir, strings.ToUpper(leaf))
	if _, err := os.Stat(second); err == nil {
		t.Skip("needs a case-sensitive filesystem")
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	valid := read(first)
	otherPath := filepath.Join(store, "other", leaf)
	other := read(otherPath)
	if len(other) != len(valid) || bytes.Equal(valid, other) {
		t.Fatal("expected distinct same-size fixture receipts")
	}
	remote := f.c.Remote + "/" + f.c.InstanceID + "/" + old.ID
	sentinel := read(input)
	if err := tr.put(t.Context(), input, remote+"/nested/receipt.json"); err != nil {
		t.Fatal(err)
	}
	fresh := f.bundle(t)
	for _, pair := range [][2][]byte{{valid, other}, {other, valid}, {other, other}} {
		write(first, pair[0])
		write(second, pair[1])
		got, err := push(t.Context(), f.c, nil)
		if err != nil || got.BackupID != fresh.ID || got.Retained != 2 || state(t, f.c).RetentionReason == "" {
			t.Fatal("conflicting receipts blocked publication or lost the warning", got, err)
		}
		if !bytes.Equal(read(first), pair[0]) || !bytes.Equal(read(second), pair[1]) {
			t.Fatal("conflicting receipts changed")
		}
		if n, err := tr.size(t.Context(), remote+"/archive.tar.gz"); err != nil || n != r.ArchiveBytes {
			t.Fatal("conflicting receipts did not preserve the archive", n, err)
		}
	}
	// The encrypted bytes can differ even when the receipt bytes agree.
	if err := writeJSON(input, r); err != nil {
		t.Fatal(err)
	}
	if err := tr.put(t.Context(), input, "fixture:other/receipt.json"); err != nil {
		t.Fatal(err)
	}
	write(first, valid)
	write(second, read(otherPath))
	got, err := push(t.Context(), f.c, nil)
	if err != nil || got.State != "unchanged" || got.Retained != 1 || state(t, f.c).RetentionReason != "" {
		t.Fatal("matching duplicate receipts did not recover", got, err)
	}
	for _, path := range []string{first, second} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("expired receipt still present", path, err)
		}
	}
	if _, err := tr.size(t.Context(), remote+"/archive.tar.gz"); !errors.Is(err, notFound) {
		t.Fatal("expired archive still present", err)
	}
	if b, err := tr.read(t.Context(), remote+"/nested/receipt.json"); err != nil || !bytes.Equal(b, sentinel) {
		t.Fatal("cleanup reached past the expired receipt group", err)
	}
}
