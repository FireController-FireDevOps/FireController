package offsite

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
)

// Drive can keep two receipt.json objects with distinct IDs in one folder.
// rclone's exactFileSize refuses that listing before reading either object.
type duplicateObject struct {
	*memoryTransport
	name     string
	refusals int
}

func (m *duplicateObject) read(ctx context.Context, name string) ([]byte, error) {
	if name == m.name {
		m.refusals++
		return nil, failure("offsite_remote_conflict")
	}
	return m.memoryTransport.read(ctx, name)
}

func (m *duplicateObject) size(ctx context.Context, name string) (int64, error) {
	if name == m.name {
		m.refusals++
		return 0, failure("offsite_remote_conflict")
	}
	return m.memoryTransport.size(ctx, name)
}

func TestOffsiteDuplicateReceiptListing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix executable fixture")
	}
	f := newFixture(t)
	script := `#!/bin/sh
for arg do
	if [ "$arg" = delete ]; then exit 0; fi
	if [ "$arg" = lsjson ]; then
		printf '[{"Name":"receipt.json","Size":309,"ID":"first"},{"Name":"receipt.json","Size":309,"ID":"second"}]'
		exit 0
	fi
done
exit 1
`
	if err := os.WriteFile(f.c.RcloneBinary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	tr := &rclone{c: f.c, work: t.TempDir()}
	_, err := tr.read(t.Context(), "cloud:fixture/receipt.json")
	wantCode(t, err, "offsite_remote_conflict")
	// Even a successful command cannot release ownership if a subsequent
	// listing still sees the receipts.
	wantCode(t, tr.removeReceipts(t.Context(), Receipt{ID: "fixture"}, 2), "offsite_remote_conflict")
}

func TestExpiredReceiptConflictDoesNotBlockNextBatch(t *testing.T) {
	f, b, configs, transports := batchFixture(t)
	c := configs[1]
	m := &duplicateObject{memoryTransport: transports[1].(*memoryTransport)}
	transports[1] = m
	if _, err := pushBatch(t.Context(), b, configs, transports); err != nil {
		t.Fatal(err)
	}
	old := *state(t, c).LastSuccess
	root := c.Remote + "/" + c.InstanceID + "/"
	prefix := root + old.ID + "/"
	m.name = prefix + "receipt.json"
	receipt := bytes.Clone(m.files[m.name])
	archive := bytes.Clone(m.files[prefix+"archive.tar.gz"])

	// The first conflict is after publication. The next run encounters the
	// same unreadable receipt before choosing a new source.
	for i := range 2 {
		fresh := f.bundle(t)
		got, err := pushBatch(t.Context(), b, configs, transports)
		st := state(t, c)
		if st.LastSuccess == nil || st.LastSuccess.ID != fresh.ID || st.Pending != nil {
			t.Fatalf("run %d blocked fresh verified publication: %v, %v", i, got, err)
		}
		if err != nil || got.Destinations[1].Result.State != "complete" || st.LastAttempt.State != "complete" {
			t.Errorf("run %d reported a transfer failure: %v, %v", i, got, err)
		}
		var latest Receipt
		if json.Unmarshal(m.files[root+"latest.json"], &latest) != nil || latest != *st.LastSuccess || m.puts[root+fresh.ID+"/archive.tar.gz"] != 1 {
			t.Fatal("new verified copy was not published once")
		}
		if m.refusals != i+1 || len(st.Owned) != 2 || st.Owned[1] != old || st.RetentionReason != "offsite_expired_copy_unreadable" ||
			!bytes.Equal(m.files[m.name], receipt) || !bytes.Equal(m.files[prefix+"archive.tar.gz"], archive) || m.deletes != 2*i {
			t.Error("cleanup must preserve the ambiguous pair and clean other expired copies", st, m.deletes)
		}
	}
	if err := writeJSON(b.Configs[1], c); err != nil {
		t.Fatal(err)
	}
	reportDir := t.TempDir()
	if err := os.Chmod(reportDir, 0700); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(reportDir, "health.json")
	if _, err := ReadStatusAndWriteHealth(t.Context(), b.Configs[1], report, "Cloud backup", time.Hour); err != nil {
		t.Fatal(err)
	}
	mirror, err := backuphealth.ReadMirror(report)
	if err != nil || backuphealth.Offsite(mirror, c.InstanceID, time.Now()).Reason != "retention_failed" ||
		mirror.LastSnapshotAt != state(t, c).LastSuccess.SnapshotFinishedAt {
		t.Fatal("health must show a cleanup warning alongside the new snapshot", mirror, err)
	}

	// Once the exact receipt can be read, ordinary cleanup can finish.
	m.name = ""
	got, err := pushBatch(t.Context(), b, configs, transports)
	st := state(t, c)
	if err != nil || got.Destinations[1].Result.State != "unchanged" || len(st.Owned) != 1 ||
		st.RetentionReason != "" || m.deletes != 4 || m.files[prefix+"archive.tar.gz"] != nil || m.files[prefix+"receipt.json"] != nil {
		t.Fatal("cleanup failed to recover", got, err, st)
	}
}

func TestExpiredMissingReceiptDoesNotAuthorizeDeletion(t *testing.T) {
	f := newFixture(t)
	f.c.Verify = verifyChecksum // Size alone cannot establish ownership.
	m := memory()
	old := f.bundle(t)
	if _, err := push(t.Context(), f.c, m); err != nil {
		t.Fatal(err)
	}
	prefix := f.c.Remote + "/" + f.c.InstanceID + "/" + old.ID + "/"
	delete(m.files, prefix+"receipt.json")
	fresh := f.bundle(t)
	got, err := push(t.Context(), f.c, m)
	if err != nil || got.BackupID != fresh.ID || got.Retained != 2 || m.deletes != 0 ||
		m.files[prefix+"archive.tar.gz"] == nil || state(t, f.c).RetentionReason == "" {
		t.Fatal("missing receipt did not protect the remaining archive", got, err)
	}
	delete(m.files, prefix+"archive.tar.gz")
	got, err = push(t.Context(), f.c, m)
	if err != nil || got.State != "unchanged" || got.Retained != 1 || m.deletes != 0 || state(t, f.c).RetentionReason != "" {
		t.Fatal("absent pair did not leave the ledger without a delete", got, err)
	}
}

func TestDuplicateKeeperReceiptStillBlocksPublication(t *testing.T) {
	f := newFixture(t)
	m := &duplicateObject{memoryTransport: memory()}
	f.bundle(t)
	if _, err := push(t.Context(), f.c, m); err != nil {
		t.Fatal(err)
	}
	keeper := f.bundle(t)
	m.failDelete = true
	_, err := push(t.Context(), f.c, m)
	wantCode(t, err, "offsite_transport_failed")
	m.failDelete = false
	m.name = f.c.Remote + "/" + f.c.InstanceID + "/" + keeper.ID + "/receipt.json"
	puts := len(m.puts)
	f.bundle(t)
	_, err = push(t.Context(), f.c, m)
	wantCode(t, err, "offsite_retention_conflict")
	if st := state(t, f.c); st.LastSuccess.ID != keeper.ID || st.Pending != nil || len(st.Owned) != 2 || m.deletes != 0 || len(m.puts) != puts {
		t.Fatal("unverified keeper allowed a change", st)
	}
}

func TestExpiredDuplicateArchiveNeverDeletedByName(t *testing.T) {
	f := newFixture(t)
	m := &duplicateObject{memoryTransport: memory()}
	old := f.bundle(t)
	if _, err := push(t.Context(), f.c, m); err != nil {
		t.Fatal(err)
	}
	// A plain download by name would give the correct bytes for one copy.
	// A separate listing must reject the ambiguity before either delete.
	m.name = f.c.Remote + "/" + f.c.InstanceID + "/" + old.ID + "/archive.tar.gz"
	fresh := f.bundle(t)
	got, err := push(t.Context(), f.c, m)
	if err != nil || got.BackupID != fresh.ID || got.Retained != 2 || m.deletes != 0 || m.refusals != 1 ||
		m.files[m.name] == nil || state(t, f.c).RetentionReason == "" {
		t.Fatal("ambiguous archive was not kept separately from new publication", got, err)
	}
}

// The in-memory transport stores a single object per key.
func (m *memoryTransport) matchReceipts(context.Context, Receipt) (int, error) {
	return 0, failure("offsite_remote_conflict")
}

func (m *memoryTransport) removeReceipts(context.Context, Receipt, int) error {
	panic("no duplicate group verified")
}

type changingReceipts struct {
	*duplicateObject
	checks int
}

func (m *changingReceipts) matchReceipts(context.Context, Receipt) (int, error) {
	m.checks++
	if m.checks == 1 {
		return 2, nil
	}
	return 0, failure("offsite_remote_conflict")
}

func TestExpiredReceiptGroupChangesDuringArchiveCheck(t *testing.T) {
	f := newFixture(t)
	m := &changingReceipts{duplicateObject: &duplicateObject{memoryTransport: memory()}}
	old := f.bundle(t)
	if _, err := push(t.Context(), f.c, m); err != nil {
		t.Fatal(err)
	}
	m.name = f.c.Remote + "/" + f.c.InstanceID + "/" + old.ID + "/receipt.json"
	fresh := f.bundle(t)
	got, err := push(t.Context(), f.c, m)
	if err != nil || got.BackupID != fresh.ID || got.Retained != 2 || m.deletes != 0 || m.checks != 2 ||
		state(t, f.c).RetentionReason != "offsite_expired_copy_unreadable" {
		t.Fatal("group changed before removal", got, err, m.deletes, m.checks)
	}
}
