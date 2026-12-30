package offsite

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestOffsiteChecksumVerifiesAndPrunesWithoutDownloading(t *testing.T) {
	f, m := newFixture(t), memory()
	f.c.Verify = verifyChecksum
	first := f.bundle(t)
	if _, err := push(t.Context(), f.c, m); err != nil {
		t.Fatalf("%#v", err)
	}
	f.bundle(t)
	result, err := push(t.Context(), f.c, m)
	if err != nil || result.Retained != 1 || m.gets != 0 {
		t.Fatalf("result=%+v downloads=%d error=%#v", result, m.gets, err)
	}
	if _, err = m.read(t.Context(), f.c.Remote+"/"+f.c.InstanceID+"/"+first.ID+"/archive.tar.gz"); err != notFound {
		t.Fatal("expired copy was kept", err)
	}
}

func TestOffsiteChecksumFailurePublishesNothingAndRetries(t *testing.T) {
	f, m := newFixture(t), memory()
	f.c.Verify = verifyChecksum
	f.bundle(t)
	m.failCheck = true
	_, err := push(t.Context(), f.c, m)
	wantCode(t, err, "offsite_transport_failed")
	if s := state(t, f.c); s.LastSuccess != nil || s.Pending == nil || len(m.files) != 1 {
		t.Fatal("an unchecked upload was published", s, len(m.files))
	}
	m.failCheck = false
	if _, err = push(t.Context(), f.c, m); err != nil || state(t, f.c).LastSuccess == nil {
		t.Fatalf("%#v", err)
	}
}

// A copy found at the remote may have been sent in parts, where the reported
// checksum proves nothing, so recovering its publication downloads it.
func TestOffsiteChecksumDownloadsACopyItDidNotJustUpload(t *testing.T) {
	f, m := newFixture(t), memory()
	f.c.Verify = verifyChecksum
	f.bundle(t)
	m.uncertainReceipt = true
	_, err := push(t.Context(), f.c, m)
	wantCode(t, err, "offsite_transport_failed")
	if _, err = push(t.Context(), f.c, m); err != nil || m.gets != 1 {
		t.Fatalf("downloads=%d error=%#v", m.gets, err)
	}
}

func TestOffsiteChecksumNeverDeletesAChangedArchive(t *testing.T) {
	f, m := newFixture(t), memory()
	f.c.Verify = verifyChecksum
	first := f.bundle(t)
	if _, err := push(t.Context(), f.c, m); err != nil {
		t.Fatalf("%#v", err)
	}
	m.files[f.c.Remote+"/"+f.c.InstanceID+"/"+first.ID+"/archive.tar.gz"] = []byte("replaced")
	f.bundle(t)
	_, err := push(t.Context(), f.c, m)
	wantCode(t, err, "offsite_remote_conflict")
	if m.deletes != 0 {
		t.Fatal("deleted an archive this destination does not own")
	}
}

// rclone reports a match and exits zero when the provider has no checksum.
func TestOffsiteChecksumRefusesAMatchThatComparedNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	for note, code := range map[string]string{
		"0 differences found\nremote: 1 matching files":                                        "",
		"0 differences found\nremote: 1 hashes could not be checked\nremote: 1 matching files": "offsite_checksum_unavailable",
		"0 differences found": "offsite_checksum_unavailable",
	} {
		f := newFixture(t)
		work := t.TempDir()
		script := "#!/bin/sh\nfor last; do :; done\nprintf 'remote: " + note + "\\n' > \"$last\"\nprintf '= archive.tar.gz\\n'\n"
		source := filepath.Join(work, "pending.tar.gz")
		for path, body := range map[string]string{f.c.RcloneBinary: script, f.c.RcloneConfig: "private", source: "archive"} {
			if err := os.WriteFile(path, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(f.c.RcloneConfig, 0600); err != nil {
			t.Fatal(err)
		}
		tr, err := newTransport(f.c, work)
		if err != nil {
			t.Fatal(err)
		}
		err = tr.check(t.Context(), source, "cloud:x/archive.tar.gz")
		if code == "" && err != nil {
			t.Fatalf("%#v", err)
		} else if code != "" {
			wantCode(t, err, code)
		}
	}
}
