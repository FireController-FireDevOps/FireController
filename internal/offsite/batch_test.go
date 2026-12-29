package offsite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func batchFixture(t *testing.T) (*fixture, BatchConfig, []Config, []transport) {
	f := newFixture(t)
	f.bundle(t)
	root := t.TempDir()
	b := BatchConfig{Version: 1, MinFreeBytes: 1, StateDir: filepath.Join(root, "batch"), Configs: []string{filepath.Join(root, "a.json"), filepath.Join(root, "b.json"), filepath.Join(root, "c.json")}}
	cs := []Config{f.c, f.c, f.c}
	ts := []transport{memory(), memory(), memory()}
	for i := range cs {
		cs[i].StateDir = filepath.Join(root, string(rune('a'+i)))
		cs[i].Remote = "cloud:" + string(rune('a'+i))
	}
	return f, b, cs, ts
}

func rewriteOlderBundleSchema(t *testing.T, bundle backup.Summary) []byte {
	t.Helper()
	path := filepath.Join(bundle.Path, "firecontroller.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// A schema upgrade can change objects as well as the domain version.
	_, editErr := db.Exec("UPDATE metadata SET value=CAST(CAST(value AS INTEGER)-1 AS TEXT) WHERE key='schema:inbox'; CREATE INDEX fixture_old_schema ON events(sequence)")
	if closeErr := db.Close(); editErr != nil || closeErr != nil {
		t.Fatal(editErr, closeErr)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(bundle.Path, "manifest.json")
	body, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var m backup.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	dbHash := sha256.Sum256(payload)
	m.Database.SHA256, m.Database.Bytes = hex.EncodeToString(dbHash[:]), int64(len(payload))
	body, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	if err := os.WriteFile(manifestPath, body, 0600); err != nil {
		t.Fatal(err)
	}
	return body
}

func sealRewrittenBundle(t *testing.T, bundle backup.Summary, body []byte) {
	t.Helper()
	sum := sha256.Sum256(body)
	if err := os.WriteFile(filepath.Join(bundle.Path, "manifest.sha256"), []byte(hex.EncodeToString(sum[:])+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestBatchSkipsStaleSchemaUntilFreshBackupArrives(t *testing.T) {
	f, b, cs, ts := batchFixture(t)
	if _, err := push(t.Context(), cs[0], ts[0]); err != nil {
		t.Fatal(err)
	}
	before := state(t, cs[0])
	priorPuts := maps.Clone(ts[0].(*memoryTransport).puts)
	old := f.bundle(t)
	body := rewriteOlderBundleSchema(t, old)
	// A corrupt seal must win over version mismatch.
	bad, err := pushBatch(t.Context(), b, cs, ts)
	wantCode(t, err, "offsite_batch_failed")
	if len(bad.Destinations) != len(cs) {
		t.Fatal(bad)
	}
	for _, dest := range bad.Destinations {
		if dest.Reason != "offsite_source_invalid" {
			t.Fatal(dest)
		}
	}
	sealRewrittenBundle(t, old, body)
	_, err = backup.Inspect(t.Context(), old.Path)
	wantCode(t, err, "backup_invalid")
	skipped, err := pushBatch(t.Context(), b, cs, ts)
	if err != nil || len(skipped.Destinations) != len(cs) {
		t.Fatal(skipped, err)
	}
	for i, dest := range skipped.Destinations {
		got := state(t, cs[i])
		var expected Status
		wantResult := Result{State: backuphealth.WaitingForBackup, SourceInstanceID: cs[i].InstanceID}
		var wantPuts map[string]int
		if i == 0 {
			expected = before
			wantResult.BackupID, wantResult.Retained = before.LastSuccess.ID, len(before.Owned)
			wantPuts = priorPuts
		}
		remote := ts[i].(*memoryTransport)
		if dest.Reason != "" || dest.Result != wantResult ||
			got.LastAttempt == nil || got.LastAttempt.State != backuphealth.WaitingForBackup || got.LastAttempt.Reason != "" ||
			got.Pending != nil || !reflect.DeepEqual(got.LastSuccess, expected.LastSuccess) || !slices.Equal(got.Owned, expected.Owned) ||
			!maps.Equal(remote.puts, wantPuts) || remote.deletes != 0 {
			t.Fatal("skipped source changed transfer state", dest, got)
		}
	}
	fresh := f.bundle(t)
	completed, err := pushBatch(t.Context(), b, cs, ts)
	if err != nil || len(completed.Destinations) != len(cs) {
		t.Fatal(completed, err)
	}
	for _, dest := range completed.Destinations {
		if dest.Result.State != "complete" || dest.Result.BackupID != fresh.ID {
			t.Fatal("fresh source did not advance offsite backup", dest)
		}
	}
}

func TestBatchPublishesFreshCopyBeforePruningAnOlderSchemaKeeper(t *testing.T) {
	f, b, configs, transports := batchFixture(t)
	const dest = 2
	configs[dest].Keep = 1
	c := configs[dest]
	remote := transports[dest].(*memoryTransport)
	if _, err := push(t.Context(), c, remote); err != nil {
		t.Fatal(err)
	}
	keeper := f.bundle(t)
	remote.failDelete = true
	_, err := push(t.Context(), c, remote)
	wantCode(t, err, "offsite_transport_failed")
	remote.failDelete = false

	// Replace the fixture's keeper with the exact archive and receipt it
	// would have retained if verified before the schema upgrade.
	sealRewrittenBundle(t, keeper, rewriteOlderBundleSchema(t, keeper))
	archive := filepath.Join(t.TempDir(), "keeper.tar.gz")
	receipt, err := packVerified(t.Context(), keeper, archive, c)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	ledger := state(t, c)
	ownedKeeper := slices.Index(ledger.Owned, *ledger.LastSuccess)
	if ownedKeeper < 0 {
		t.Fatal("keeper missing from seeded ownership ledger")
	}
	ledger.LastSuccess, ledger.Owned[ownedKeeper] = &receipt, receipt
	if err := writeJSON(filepath.Join(c.StateDir, "offsite.json"), ledger); err != nil {
		t.Fatal(err)
	}
	prefix := c.Remote + "/" + c.InstanceID + "/"
	remote.files[prefix+keeper.ID+"/archive.tar.gz"] = data
	remote.files[prefix+keeper.ID+"/receipt.json"] = encoded
	remote.files[prefix+"latest.json"] = encoded

	// The old keeper cannot authorize cleanup when no fresh schema is available.
	before := maps.Clone(remote.puts)
	result, err := pushBatch(t.Context(), b, configs, transports)
	wantCode(t, err, "offsite_batch_failed")
	if result.Destinations[dest].Reason != "backup_release_mismatch" ||
		remote.deletes != 0 || !maps.Equal(remote.puts, before) || *state(t, c).LastSuccess != receipt {
		t.Fatal("outdated keeper changed the protected publication", result)
	}

	fresh := f.bundle(t)
	transports[dest] = &retentionBoundaryTransport{memoryTransport: remote, removeHook: func(string) error {
		var latest Receipt
		if err := json.Unmarshal(remote.files[prefix+"latest.json"], &latest); err != nil || latest.ID != fresh.ID {
			t.Fatal("cleanup began before the fresh publication", latest, err)
		}
		return nil
	}}
	result, err = pushBatch(t.Context(), b, configs, transports)
	if err != nil || result.Destinations[dest].Result.BackupID != fresh.ID {
		t.Fatal("older keeper blocked the fresh copy", result, err)
	}
	after := state(t, c)
	if after.LastSuccess.ID != fresh.ID || len(after.Owned) != c.Keep || after.RetentionReason != "" {
		t.Fatal("normal retention did not finish after fresh verification", after)
	}
}

func TestBatchSharedArchiveKeepsIndependentVerification(t *testing.T) {
	_, b, cs, ts := batchFixture(t)
	ts[1].(*memoryTransport).corruptDownload = true
	got, err := pushBatch(context.Background(), b, cs, ts)
	if err == nil || len(got.Destinations) != 3 || got.Destinations[0].Reason != "" || got.Destinations[1].Reason == "" || got.Destinations[2].Reason != "" {
		t.Fatalf("%+v %v", got, err)
	}
	a, _ := readState(cs[0])
	z, _ := readState(cs[2])
	pending, _ := readState(cs[1])
	if a.LastSuccess == nil || z.LastSuccess == nil || *a.LastSuccess != *z.LastSuccess || pending.Pending == nil || pending.LastSuccess != nil {
		t.Fatal("destination independence lost")
	}
	// Batch cleanup must not destroy a failed provider's hardlinked spool.
	if _, err := os.Stat(filepath.Join(cs[1].StateDir, "pending.tar.gz")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b.StateDir, "work")); !os.IsNotExist(err) {
		t.Fatal("batch workspace retained", err)
	}
	ts[1].(*memoryTransport).corruptDownload = false
	if err := os.RemoveAll(cs[1].SourceRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := push(context.Background(), cs[1], ts[1]); err != nil {
		t.Fatal("pending cannot resume without source", err)
	}
}
func TestBatchHardlinkReferenceIsolation(t *testing.T) {
	f := newFixture(t)
	s := f.inspectedBundle(t)
	work := t.TempDir()
	p := &batchPreparation{work: work}
	a, b := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	r, err := p.linkArchive(t.Context(), s, a, f.c)
	if err != nil {
		t.Fatal(err)
	}
	// Source removal demonstrates preparation is reused, not packed again.
	if err := os.RemoveAll(s.Path); err != nil {
		t.Fatal(err)
	}
	rr, err := p.linkArchive(t.Context(), s, b, f.c)
	if err != nil || r != rr {
		t.Fatal(err)
	}
	ai, _ := os.Stat(a)
	bi, _ := os.Stat(b)
	if !os.SameFile(ai, bi) {
		t.Fatal("archive copied instead of linked")
	}
	os.Remove(a)
	os.RemoveAll(work)
	h, n, err := fileHash(t.Context(), b, f.c.MaxBundleBytes)
	if err != nil || h != r.ArchiveSHA256 || n != r.ArchiveBytes {
		t.Fatal("reference cleanup removed pending", err)
	}
}
func TestBatchRejectsOverlapsAndDuplicateDestinations(t *testing.T) {
	for _, variant := range []string{"source", "state", "duplicate", "limit"} {
		t.Run(variant, func(t *testing.T) {
			_, b, cs, ts := batchFixture(t)
			switch variant {
			case "source":
				b.StateDir = cs[0].SourceRoot
			case "state":
				b.StateDir = cs[0].StateDir
			case "duplicate":
				cs[1].Remote = cs[0].Remote
			case "limit":
				cs[1].MaxBundleBytes++
			}
			if _, err := pushBatch(t.Context(), b, cs, ts); err == nil {
				t.Fatal("unsafe batch admitted")
			}
			for _, tr := range ts {
				if len(tr.(*memoryTransport).puts) != 0 {
					t.Fatal("remote effect before validation")
				}
			}
		})
	}
}

func TestBatchHeadroomRefusesBeforeRemoteEffects(t *testing.T) {
	_, b, cs, ts := batchFixture(t)
	b.MinFreeBytes = 100
	_, err := pushBatchWithSpace(t.Context(), b, cs, ts, func(string) (uint64, error) { return 99, nil })
	wantCode(t, err, "offsite_storage_headroom")
	for _, tr := range ts {
		if len(tr.(*memoryTransport).puts) != 0 {
			t.Fatal("headroom refusal uploaded")
		}
	}
}
func TestBatchHeadroomReclaimDiagnosticKeepsRefusalSeparate(t *testing.T) {
	headroom := failure("offsite_storage_headroom")
	unavailable := failure("offsite_storage_unavailable")
	if batchHeadroomReclaimDiagnostic(headroom, 1, nil) != headroom ||
		batchHeadroomReclaimDiagnostic(unavailable, 1, failure("offsite_busy")) != unavailable ||
		batchHeadroomReclaimDiagnostic(nil, 1, failure("offsite_busy")) != nil {
		t.Fatal("unrelated recheck outcome changed")
	}
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{failure("offsite_busy"), "offsite_busy"},
		{errors.New("synthetic private detail"), "offsite_reclaim_failed"},
	} {
		err := batchHeadroomReclaimDiagnostic(headroom, 1, tc.err)
		wantCode(t, err, "offsite_storage_headroom")
		var detail *core.Error
		if !errors.As(err, &detail) || !strings.Contains(detail.Message, "destination index 1") ||
			!strings.Contains(detail.Message, "("+tc.reason+")") ||
			!strings.Contains(detail.Message, "no transfer started") || strings.Contains(detail.Message, "synthetic private detail") {
			t.Fatalf("unexpected reclaim diagnostic: %#v", detail)
		}
	}
}

func TestBatchBusyDoesNotReclaimActiveWorkspace(t *testing.T) {
	_, b, cs, ts := batchFixture(t)
	if err := privateDir(b.StateDir, true); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(b.StateDir, "batch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := lock(f); err != nil {
		t.Fatal(err)
	}
	work, err := prepareWork(batchWorkspaceOwner(b, cs[0]))
	if err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(work, "active")
	if err := os.WriteFile(sentinel, []byte("active-owner"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = pushBatch(t.Context(), b, cs, ts)
	wantCode(t, err, "offsite_busy")
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "active-owner" {
		t.Fatal("active workspace changed on refusal", err)
	}
}
func TestBatchRejectsCredentialAndExecutableOverlap(t *testing.T) {
	for _, field := range []string{"credential", "executable"} {
		t.Run(field, func(t *testing.T) {
			_, b, cs, ts := batchFixture(t)
			p := filepath.Join(b.StateDir, "work", "valuable")
			if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if field == "credential" {
				cs[1].RcloneConfig = p
			} else {
				cs[1].RcloneBinary = p
			}
			_, err := pushBatch(t.Context(), b, cs, ts)
			wantCode(t, err, "offsite_configuration_invalid")
			if got, err := os.ReadFile(p); err != nil || string(got) != "keep" {
				t.Fatal("protected input removed", err)
			}
		})
	}
}

func TestBatchRejectsAllCrossProviderProtectedInputs(t *testing.T) {
	for _, kind := range []string{"provider-config", "credential", "executable", "batch-config"} {
		t.Run(kind, func(t *testing.T) {
			_, b, cs, ts := batchFixture(t)
			if err := privateDir(cs[0].StateDir, true); err != nil {
				t.Fatal(err)
			}
			work, err := prepareWork(cs[0])
			if err != nil {
				t.Fatal(err)
			}
			protected := filepath.Join(work, "protected-input")
			if err := os.WriteFile(protected, []byte("preserve exactly"), 0600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "provider-config":
				b.Configs[1] = protected
			case "credential":
				cs[1].RcloneConfig = protected
			case "executable":
				cs[2].RcloneBinary = protected
			case "batch-config":
				b.configPath = protected
			}
			// The workspace has a fully valid marker: without the cross-product guard,
			// first provider startup would recursively reclaim the protected input.
			_, err = pushBatch(t.Context(), b, cs, ts)
			wantCode(t, err, "offsite_configuration_invalid")
			got, err := os.ReadFile(protected)
			if err != nil || string(got) != "preserve exactly" {
				t.Fatal("cross-provider input removed", err)
			}
			if _, err := os.Stat(filepath.Join(work, ".owner")); err != nil {
				t.Fatal("owned workspace changed", err)
			}
			for _, tr := range ts {
				if len(tr.(*memoryTransport).puts) != 0 {
					t.Fatal("provider effect before validation")
				}
			}
		})
	}
}

func TestBatchPathContainmentAndLeaseInputs(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	volumeRoot := filepath.VolumeName(root) + string(filepath.Separator)
	if !pathsOverlap(volumeRoot, root) || !pathsOverlap(root, volumeRoot) || pathsOverlap(filepath.Join(root, "state"), filepath.Join(root, "states")) {
		t.Fatal("root or path-component containment is incorrect")
	}
	upper := filepath.Join(root, "CaseVariant")
	if err := os.Mkdir(upper, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "casevariant")
	if fi, err := os.Stat(alias); err == nil && fi.IsDir() {
		if !pathsOverlap(upper, filepath.Join(alias, "work", "protected")) {
			t.Fatal("existing case alias did not preserve containment of new descendant")
		}
	}
	_, b, cs, ts := batchFixture(t)
	b.PhaseLease = cs[1].RcloneConfig
	_, err = pushBatch(t.Context(), b, cs, ts)
	wantCode(t, err, "offsite_configuration_invalid")
	if _, err := os.Stat(b.StateDir); !os.IsNotExist(err) {
		t.Fatal("invalid batch setup created mutable state")
	}
}

// An earlier local preparation failure can leave an archive name inaccessible
// to cleanup. An independent retry must not reuse that name.
func TestBatchArchivePreparationIgnoresAbandonedName(t *testing.T) {
	f := newFixture(t)
	s := f.inspectedBundle(t)
	work := t.TempDir()
	old := filepath.Join(work, "shared.tar.gz")
	if err := os.WriteFile(old, []byte("abandoned attempt"), 0600); err != nil {
		t.Fatal(err)
	}
	p := &batchPreparation{work: work}
	dest := filepath.Join(t.TempDir(), "pending.tar.gz")
	r, err := p.linkArchive(t.Context(), s, dest, f.c)
	if err != nil {
		t.Fatal("independent preparation was poisoned", err)
	}
	if first, err := os.ReadFile(old); err != nil || string(first) != "abandoned attempt" {
		t.Fatal("independent preparation modified another attempt's data", err)
	}
	hash, n, err := fileHash(t.Context(), dest, f.c.MaxBundleBytes)
	if err != nil || hash != r.ArchiveSHA256 || n != r.ArchiveBytes {
		t.Fatal("linked archive is not the verified new attempt", err)
	}
}

func batchWorkspaceOwner(b BatchConfig, c Config) Config {
	c.StateDir = b.StateDir
	data, _ := json.Marshal(b.Configs)
	sum := sha256.Sum256(data)
	c.Remote = "batch:" + hex.EncodeToString(sum[:])
	return c
}

func TestBatchReclaimsInterruptedWorkspaceBeforeHeadroom(t *testing.T) {
	for _, share := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared_volume=%v", share), func(t *testing.T) {
			testBatchReclaimsInterruptedWorkspace(t, share)
		})
	}
}

func testBatchReclaimsInterruptedWorkspace(t *testing.T, share bool) {
	_, b, cs, ts := batchFixture(t)
	b.MinFreeBytes = 100
	for _, c := range []Config{batchWorkspaceOwner(b, cs[0]), cs[1]} {
		if err := privateDir(c.StateDir, true); err != nil {
			t.Fatal(err)
		}
		work, err := prepareWork(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "old.inspection"), []byte("interrupted"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	space := func(path string) (uint64, error) {
		if share && path == b.StateDir {
			if _, err := os.Lstat(filepath.Join(cs[1].StateDir, "work", "old.inspection")); err == nil {
				return 99, nil
			} else if !os.IsNotExist(err) {
				return 0, err
			}
		}
		_, err := os.Lstat(filepath.Join(path, "work", "old.inspection"))
		if err == nil {
			return 99, nil
		}
		if !os.IsNotExist(err) {
			return 0, err
		}
		return ^uint64(0), nil
	}
	got, err := pushBatchWithSpace(t.Context(), b, cs, ts, space)
	if err != nil || len(got.Destinations) != 3 {
		t.Fatal(got, err)
	}
	for i, tr := range ts {
		if len(tr.(*memoryTransport).puts) == 0 {
			t.Fatalf("destination %d did not proceed after recovery", i)
		}
	}
}

func TestBatchArchiveAdmissionUsesConfiguredProbe(t *testing.T) {
	for _, name := range []string{"floor_only", "one_byte_short", "exact_compressed_size"} {
		t.Run(name, func(t *testing.T) {
			_, b, cs, ts := batchFixture(t)
			b.MinFreeBytes = 100
			for i := range cs {
				cs[i].MaxBundleBytes = 8 << 30
			}
			source, err := newest(t.Context(), cs[0])
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := pack(t.Context(), source.Path, filepath.Join(t.TempDir(), "measure.tar.gz"), cs[0])
			if err != nil {
				t.Fatal(err)
			}
			available := b.MinFreeBytes + archiveMetadataMargin + receipt.ArchiveBytes
			switch name {
			case "floor_only":
				available = b.MinFreeBytes
			case "one_byte_short":
				available--
			}
			if available >= b.MinFreeBytes+cs[0].MaxBundleBytes {
				t.Fatal("fixture would have passed the old maximum reservation")
			}
			probes := 0
			work := filepath.Join(b.StateDir, "work")
			got, err := pushBatchWithSpace(t.Context(), b, cs, ts, func(path string) (uint64, error) {
				if filepath.Dir(path) == work {
					if _, err := os.Lstat(filepath.Join(path, "shared.tar.gz")); os.IsNotExist(err) {
						probes++
						return uint64(available), nil
					} else if err != nil {
						return 0, err
					}
				}
				return ^uint64(0), nil
			})
			if probes == 0 || len(got.Destinations) != len(cs) {
				t.Fatalf("archive preparation did not measure injected space: %+v %v", got, err)
			}
			if name == "exact_compressed_size" {
				if err != nil || probes != 1 {
					t.Fatalf("archive that fits did not reach all destinations: %+v %v", got, err)
				}
				for _, tr := range ts {
					if len(tr.(*memoryTransport).puts) == 0 {
						t.Fatal("archive that fits was not published")
					}
				}
			} else {
				wantCode(t, err, "offsite_batch_failed")
				for i, tr := range ts {
					if len(tr.(*memoryTransport).puts) != 0 || got.Destinations[i].Reason != "offsite_storage_headroom" {
						t.Fatalf("archive proceeded without admitted headroom: %+v", got.Destinations[i])
					}
				}
			}
			if _, err := os.Lstat(work); !os.IsNotExist(err) {
				t.Fatalf("batch retained temporary archive workspace: %v", err)
			}
		})
	}
}

func TestBatchHeadroomPreservesPreparationCustody(t *testing.T) {
	for _, name := range []string{"uncommitted", "pending", "unknown", "wrong_binding", "active"} {
		t.Run(name, func(t *testing.T) {
			f, b, cs, ts := batchFixture(t)
			c := cs[0]
			b.MinFreeBytes = 100
			owner := batchWorkspaceOwner(b, c)
			for _, dir := range []string{b.StateDir, c.StateDir} {
				if err := privateDir(dir, true); err != nil {
					t.Fatal(err)
				}
			}
			work, err := prepareWork(owner)
			if err != nil {
				t.Fatal(err)
			}
			shared := filepath.Join(work, "archive.tar.gz")
			bundle, err := newest(t.Context(), f.c)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := pack(t.Context(), bundle.Path, shared, c)
			if err != nil {
				t.Fatal(err)
			}
			prepared := filepath.Join(c.StateDir, "prepare.tar.gz")
			if err := os.Link(shared, prepared); err != nil {
				t.Fatal(err)
			}
			if name != "unknown" {
				s := state(t, c)
				s.LastAttempt = &Attempt{State: "running", StartedAt: receipt.SnapshotFinishedAt}
				if name == "pending" {
					s.Pending = &receipt
				}
				if name == "wrong_binding" {
					s.Binding = "unrelated"
				}
				if err := writeJSON(filepath.Join(c.StateDir, "offsite.json"), s); err != nil {
					t.Fatal(err)
				}
			}
			if name == "active" {
				s, err := lockSession(c)
				if err != nil {
					t.Fatal(err)
				}
				defer s.close()
			}
			_, err = pushBatchWithSpace(t.Context(), b, cs, ts, func(path string) (uint64, error) {
				if path == b.StateDir {
					if _, err := os.Lstat(prepared); err == nil {
						return 99, nil
					} else if !os.IsNotExist(err) {
						return 0, err
					}
				}
				return ^uint64(0), nil
			})
			if name == "uncommitted" {
				if err != nil {
					t.Fatal(err)
				}
				if len(ts[0].(*memoryTransport).puts) == 0 {
					t.Fatal("no upload after owned hard link was reclaimed")
				}
				return
			}
			wantCode(t, err, "offsite_storage_headroom")
			if got, n, err := fileHash(t.Context(), prepared, c.MaxBundleBytes); err != nil || got != receipt.ArchiveSHA256 || n != receipt.ArchiveBytes {
				t.Fatalf("protected preparation changed: %s %d %v", got, n, err)
			}
			for _, tr := range ts {
				if len(tr.(*memoryTransport).puts) != 0 {
					t.Fatal("pressure refusal performed remote work")
				}
			}
		})
	}
}

func TestBatchRejectsCredentialFileAliasForSameRemote(t *testing.T) {
	_, b, cs, ts := batchFixture(t)
	files := t.TempDir()
	config := filepath.Join(files, "rclone.conf")
	alias := filepath.Join(files, "alias.conf")
	if err := os.WriteFile(config, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(config, alias); err != nil {
		t.Fatal(err)
	}
	cs[0].RcloneConfig, cs[1].RcloneConfig = config, alias
	cs[1].Remote = cs[0].Remote
	_, err := pushBatch(t.Context(), b, cs, ts)
	wantCode(t, err, "offsite_configuration_invalid")
	if _, err := os.Lstat(b.StateDir); !os.IsNotExist(err) {
		t.Fatal("alias failure created batch state", err)
	}
	cs[1].Remote = "another:backup"
	if err := validateBatchConfiguration(b, cs); err != nil {
		t.Fatal("a distinct selector may share the file", err)
	}
}

type finalUploadCancellation struct {
	transport
	cancel context.CancelFunc
}

func (r finalUploadCancellation) put(ctx context.Context, _, _ string) error {
	r.cancel()
	<-ctx.Done()
	return failure("offsite_cancelled")
}

func TestBatchCancellationAtLastDestination(t *testing.T) {
	_, b, cs, ts := batchFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ts[2] = finalUploadCancellation{transport: ts[2], cancel: cancel}
	got, err := pushBatch(ctx, b, cs, ts)
	wantCode(t, err, "offsite_cancelled")
	if len(got.Destinations) != 3 || got.Destinations[0].Reason != "" || got.Destinations[1].Reason != "" || got.Destinations[2].Reason != "offsite_cancelled" {
		t.Fatal(got)
	}
	if s := state(t, cs[2]); s.Pending == nil || s.LastSuccess != nil {
		t.Fatal("cancellation did not preserve retryable pending transfer")
	}
}

func TestBatchPressureReclaimsOnlyVerifiedCompletedSpool(t *testing.T) {
	for _, match := range []bool{true, false} {
		t.Run(fmt.Sprintf("exact_receipt=%v", match), func(t *testing.T) {
			_, b, configs, transports := batchFixture(t)
			c := configs[0]
			if _, err := push(t.Context(), c, transports[0]); err != nil {
				t.Fatal(err)
			}
			state, err := readState(c)
			if err != nil || state.Pending != nil || state.LastSuccess == nil {
				t.Fatalf("fixture has no verified success: %v %+v", err, state)
			}
			key := (&session{c: c}).object(*state.LastSuccess, "archive.tar.gz")
			body, err := transports[0].read(t.Context(), key)
			if err != nil || len(body) == 0 {
				t.Fatal("missing completed archive", err)
			}
			if !match {
				body[0] ^= 1
			}
			path := filepath.Join(c.StateDir, "pending.tar.gz")
			if err := os.WriteFile(path, body, 0600); err != nil {
				t.Fatal(err)
			}
			b.MinFreeBytes = 100
			space := func(string) (uint64, error) {
				if _, err := os.Lstat(path); err == nil {
					return 99, nil
				} else if !os.IsNotExist(err) {
					return 0, err
				}
				return ^uint64(0), nil
			}
			got, err := pushBatchWithSpace(t.Context(), b, configs, transports, space)
			if !match {
				wantCode(t, err, "offsite_storage_headroom")
				if retained, readErr := os.ReadFile(path); readErr != nil || !bytes.Equal(retained, body) {
					t.Fatal("unproven spool was modified or removed", readErr)
				}
				if len(got.Destinations) != 0 {
					t.Fatal("unproven spool admitted batch work")
				}
				return
			}
			if err != nil || len(got.Destinations) != len(configs) {
				t.Fatalf("verified spool did not unblock batch: %+v %v", got, err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("verified completed spool was not reclaimed", err)
			}
		})
	}
}

// Recovery checks the original complete marker after a reorder, even when
// the first two destinations use different credential paths.
func TestBatchWorkspaceOwnerSurvivesProviderReorder(t *testing.T) {
	for _, old := range []string{"stable", "legacy", "foreign"} {
		t.Run(old, func(t *testing.T) {
			_, b, cs, ts := batchFixture(t)
			cs[1].RcloneConfig = filepath.Join(filepath.Dir(b.StateDir), "other.conf")
			if err := os.Mkdir(b.StateDir, 0700); err != nil {
				t.Fatal(err)
			}
			marker := binding(canonicalBatchWorkspaceOwner(b, cs))
			if old == "legacy" {
				marker = legacyBatchWorkspaceOwner(b.Configs, cs[0])
			}
			if old == "foreign" {
				marker = binding(cs[0])
			}
			work := filepath.Join(b.StateDir, "work")
			if err := os.Mkdir(work, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(work, ".owner"), []byte(marker), 0600); err != nil {
				t.Fatal(err)
			}
			b.Configs[0], b.Configs[1] = b.Configs[1], b.Configs[0]
			cs[0], cs[1] = cs[1], cs[0]
			ts[0], ts[1] = ts[1], ts[0]
			out, err := pushBatch(t.Context(), b, cs, ts)
			if old == "foreign" {
				if err == nil || len(out.Destinations) != 0 {
					t.Fatalf("foreign workspace accepted: %+v %v", out, err)
				}
				if body, err := os.ReadFile(filepath.Join(work, ".owner")); err != nil || string(body) != marker {
					t.Fatal("foreign marker not preserved", err)
				}
				return
			}
			if err != nil || len(out.Destinations) != len(cs) {
				t.Fatalf("reordered batch did not resume: %+v %v", out, err)
			}
			for _, c := range cs {
				st, err := readState(c)
				if err != nil || st.LastSuccess == nil {
					t.Fatal("destination ledger lost", err)
				}
			}
		})
	}
}

func TestWindowsLiteralPath(t *testing.T) {
	for _, path := range []string{`C:\fc\batch-other\work`, `C:\backup data\ready.old`, `C:/fc/batch-other/work`} {
		if !windowsLiteralPath(path) {
			t.Fatalf("canonical Windows path refused: %q", path)
		}
	}
	for _, path := range []string{`C:\fc\folder.\work`, `C:/fc/folder /work`, `C:\fc\folder `} {
		if windowsLiteralPath(path) {
			t.Fatalf("nonliteral Windows spelling accepted: %q", path)
		}
	}
}

func TestBatchDeployBetweenDestinationsPreservesFailure(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	var failures batchDestinationFailures
	reason := failures.record(failure("offsite_storage_unavailable"))
	prior := BatchResult{Destinations: []BatchDestinationResult{{Index: 0, Reason: reason}}}
	got, err := failures.cancel(ctx, prior)
	wantCode(t, err, "offsite_batch_failed")
	if got.State == backupphase.CancelledByDeploy || len(got.Destinations) != 1 || got.Destinations[0].Reason != reason {
		t.Fatal(got)
	}
}

func TestBatchDanglingSourceWithTrailingSeparator(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "removed-volume")
	workspace := filepath.Join(root, "workspace")
	link := filepath.Join(root, "source")
	sep := string(filepath.Separator)
	if err := os.Symlink(missing+sep, link); err != nil {
		t.Skipf("cannot create source symlink: %v", err)
	}
	if sourcePathOverlaps(link, workspace) {
		t.Fatal("a dangling directory source with a trailing separator is disjoint")
	}
	if !sourcePathOverlaps(link, filepath.Join(missing, "workspace")) {
		t.Fatal("a workspace inside the dangling directory source was admitted")
	}

	aliased := filepath.Join(root, "ambiguous")
	if err := os.Symlink(missing+sep+".."+sep+"elsewhere"+sep, aliased); err != nil {
		t.Fatal(err)
	}
	if !sourcePathOverlaps(aliased, workspace) {
		t.Fatal("unresolved traversal did not fail closed")
	}
}

func TestBatchDanglingSourceWithLeadingCurrentDirectory(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "source")
	sep := string(filepath.Separator)
	if err := os.Symlink("."+sep+"."+sep+"removed-volume"+sep, link); err != nil {
		t.Skipf("cannot create source symlink: %v", err)
	}
	if sourcePathOverlaps(link, filepath.Join(root, "workspace")) {
		t.Fatal("a disjoint dangling relative source was refused")
	}
	if !sourcePathOverlaps(link, filepath.Join(root, "removed-volume", "workspace")) {
		t.Fatal("a workspace inside the dangling relative source was admitted")
	}
}

// A path that later writes go through must not cross a dangling link: only
// the configured source may, and only one.
func TestBatchMutationPathThroughDanglingLinkFailsClosed(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "state")
	if err := os.Symlink(filepath.Join(root, "removed-volume"), link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if !pathsOverlap(filepath.Join(link, "batch"), filepath.Join(root, "elsewhere")) {
		t.Fatal("a mutation path through a dangling link was proven disjoint")
	}
	if !sourcePathOverlaps(filepath.Join(root, "source"), filepath.Join(link, "batch")) {
		t.Fatal("a source beside a dangling state link was proven disjoint")
	}
}

func TestSameRemoteCredentialFoldsPathCase(t *testing.T) {
	config := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(config, nil, 0600); err != nil {
		t.Fatal(err)
	}
	c := func(remote string) Config { return Config{Remote: remote, RcloneConfig: config} }
	if !sameRemoteCredential(c("cloud:Backups/fc"), c("cloud:backups/FC")) {
		t.Fatal("case-variant paths on one remote were treated as two destinations")
	}
	if sameRemoteCredential(c("cloud:backups"), c("Cloud:backups")) {
		t.Fatal("differently named remotes were treated as one")
	}
}
