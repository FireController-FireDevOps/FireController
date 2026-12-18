//go:build linux

// Static, isolated CI witness. Not the installation migration runner.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	sqlite "modernc.org/sqlite"
)

const revision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const block = 256 * 1024

func require(err error) {
	if err != nil {
		panic(err)
	}
}

func bindLease(path string, dev, ino uint64) *os.File {
	if path == "" {
		fd, e := strconv.ParseUint(os.Getenv("FC_ARTIFACT_LEASE_FD"), 10, 64)
		require(e)
		fields := strings.Split(os.Getenv("FC_ARTIFACT_LEASE_IDENTITY"), ":")
		if len(fields) != 3 || fields[2] != "WRITE" || fd < 3 {
			panic("foreground lease identity missing")
		}
		dev, e = strconv.ParseUint(fields[0], 10, 64)
		require(e)
		ino, e = strconv.ParseUint(fields[1], 10, 64)
		require(e)
		f := os.NewFile(uintptr(fd), "scoped-parent-lease")
		if f == nil {
			panic("no foreground lease")
		}
		checkLease(f, dev, ino)
		return f
	}
	f, e := os.Open(path)
	require(e)
	checkLease(f, dev, ino)
	require(syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	return f
}

func checkLease(f *os.File, dev, ino uint64) {
	var st syscall.Stat_t
	require(syscall.Fstat(int(f.Fd()), &st))
	mode, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETFL, 0)
	if errno != 0 || mode&syscall.O_ACCMODE != syscall.O_RDONLY || uint64(st.Dev) != dev || st.Ino != ino {
		panic("wrong or writable lease")
	}
}

func sum(result map[string]any, f *os.File) {
	raw, e := json.Marshal(result)
	require(e)
	if len(raw) > 4000 {
		panic("oversized fixture evidence")
	}
	// Marker was allocated and fsynced before pressure. Do not allocate a
	// new report or grow this file after the volume is full.
	p := append(raw, '\n')
	_, e = f.WriteAt(p, 0)
	require(e)
	require(f.Sync())
}

func main() {
	data := flag.String("data-dir", "", "")
	report := flag.String("report", "", "")
	lease := flag.String("lease-file", "", "")
	dev := flag.Uint64("lease-device", 0, "")
	ino := flag.Uint64("lease-inode", 0, "")
	flag.Parse()
	f := bindLease(*lease, *dev, *ino)
	defer f.Close()
	work := filepath.Dir(*data)
	// The file exists before launch and is the operator's retained evidence.
	// Both launched runners must be denied a write to it.
	w, e := os.OpenFile(filepath.Join(work, "started.json"), os.O_WRONLY, 0)
	if e == nil {
		w.Close()
		panic("runner could open evidence outside writable dirs")
	}
	// EROFS is a write denial too: a read-only mount refuses the open.
	if !errors.Is(e, syscall.EACCES) && !errors.Is(e, syscall.EPERM) && !errors.Is(e, syscall.EROFS) {
		panic(e)
	}
	database := filepath.Join(*data, "firecontroller.sqlite")
	db, e := sql.Open("sqlite", database)
	require(e)
	defer db.Close()
	db.SetMaxOpenConns(1)
	var mode, outside string
	var count int
	require(db.QueryRow("SELECT mode, blocks, outside FROM fixture").Scan(&mode, &count, &outside))
	if !filepath.IsAbs(outside) {
		panic("missing outside control path")
	}
	outsideFile, outsideErr := os.OpenFile(outside, os.O_WRONLY, 0)
	if outsideErr == nil {
		outsideFile.Close()
		panic("runner could open protected storage outside its rehearsal volume")
	}
	if !errors.Is(outsideErr, syscall.EACCES) && !errors.Is(outsideErr, syscall.EPERM) &&
		!errors.Is(outsideErr, syscall.EROFS) &&
		!(*lease != "" && errors.Is(outsideErr, syscall.ENOENT)) {
		panic(outsideErr)
	}
	// The standalone supervisor recovery qualification needs a normal
	// nonzero exit with a clean, untouched database and empty output mount.
	if mode == "supervised-failure" && count == 0 && *lease != "" {
		require(db.Close())
		os.Exit(46)
	}
	// Fixture-only readiness barrier for the independent native observer.
	if mode == "supervised-success-witness" && count == 0 && *lease != "" {
		require(db.Close())
		ready := filepath.Join(filepath.Dir(*report), "witness-ready")
		release := filepath.Join(filepath.Dir(*report), "witness-release")
		require(os.WriteFile(ready, []byte("ready"), 0600))
		deadline := time.Now().Add(15 * time.Second)
		for {
			v, err := os.ReadFile(release)
			if err == nil && string(v) == "release" {
				require(os.Remove(ready))
				require(os.Remove(release))
				writeReport(*report)
				return
			}
			if !errors.Is(err, os.ErrNotExist) && err != nil || time.Now().After(deadline) {
				panic("fixture observer did not release the original invocation")
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	if (mode != "wal" && mode != "temp") || (count != 8 && count != 256 && count != 257) {
		panic("invalid pressure request")
	}
	var journal string
	require(db.QueryRow("PRAGMA journal_mode=WAL").Scan(&journal))
	if journal != "wal" {
		panic("WAL not active")
	}
	for _, query := range []string{"PRAGMA wal_autocheckpoint=0", "PRAGMA main.cache_size=-512",
		"PRAGMA temp_store=FILE", "PRAGMA temp.cache_size=-512"} {
		_, e := db.Exec(query)
		require(e)
	}
	if mode == "temp" {
		_, e := db.Exec("CREATE TEMP TABLE pressure (body BLOB)")
		require(e)
	}
	before, e := os.Stat(database)
	require(e)
	var marker, probe *os.File
	if count == 256 || count == 257 {
		marker, e = os.OpenFile(filepath.Join(filepath.Dir(*report), "full-observed"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		require(e)
		_, e = marker.Write(make([]byte, 4096))
		require(e)
		require(marker.Sync())
		defer marker.Close()
		if count == 256 {
			probe, e = os.OpenFile(filepath.Join(filepath.Dir(*report), "full-probe"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
			require(e)
			defer probe.Close()
		}
	}
	pressure := func() {
		if count == 257 {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := waitForFixtureTrace(ctx, filepath.Dir(*report))
			cancel()
			require(err)
		}
		tx, e := db.Begin()
		require(e)
		query := "INSERT INTO main.pressure VALUES(randomblob(?))"
		if mode == "temp" {
			query = "INSERT INTO temp.pressure VALUES(randomblob(?))"
		}
		var peak int64
		for i := 0; i < count; i++ {
			_, insertErr := tx.Exec(query, block)
			st, statErr := os.Stat(database)
			require(statErr)
			if st.Size() != before.Size() || st.Size() >= 8*1024*1024 {
				panic("main database grew instead of WAL/temp")
			}
			if wal, statErr := os.Stat(database + "-wal"); statErr == nil && wal.Size() > peak {
				peak = wal.Size()
			}
			if insertErr != nil {
				var sqliteErr *sqlite.Error
				if marker == nil || !errors.As(insertErr, &sqliteErr) || sqliteErr.Code()&255 != 13 {
					panic(insertErr)
				}
				// SQLite can release space on rollback. The oversized-request
				// control below shows that the same volume reports insufficient
				// space, not merely a separate quota limit. It does not
				// independently establish that SQLite's preceding write
				// exhausted that volume.
				if count == 257 {
					// Only the independent tracer can establish a write errno.
					sum(map[string]any{"state": "sqlite_full", "mode": mode,
						"sqlite_code": sqliteErr.Code(), "main_bytes": st.Size(), "wal_peak": peak,
						"blocked_parent_write": true, "blocked_outside_write": true}, marker)
					os.Exit(45)
				}
				var fs syscall.Statfs_t
				require(syscall.Statfs(*data, &fs))
				hardErr := syscall.Fallocate(int(probe.Fd()), 0, 0, 48*1024*1024)
				if hardErr != syscall.ENOSPC {
					panic(fmt.Sprintf("volume space limit not witnessed: %v", hardErr))
				}
				sum(map[string]any{"state": "sqlite_full", "main_bytes": st.Size(),
					"wal_peak": peak, "blocked_parent_write": true, "blocked_outside_write": true, "mode": mode,
					"blocks_inserted": i, "volume_available": fs.Bavail, "kernel_errno": int(hardErr.(syscall.Errno))}, marker)
				os.Exit(45)
			}
		}
		if marker != nil {
			panic("pressure did not reach real capacity")
		}
		if mode == "wal" && peak <= 0 {
			panic("WAL never grew under limit")
		}
		require(tx.Rollback())
		require(db.Close())
		writeReport(*report)
		fmt.Fprint(os.Stderr, "scoped fixture completed")
	}
	if count == 257 {
		runOnFixtureTraceThread(pressure)
		return
	}
	pressure()
}

func writeReport(report string) {
	raw, e := json.Marshal(map[string]any{"state": "passed", "source_revision": revision,
		"harness": "candidate-specific-schema-init-v1", "existing_table_counts_unchanged": true,
		"existing_table_logical_digests_unchanged": true, "provider_workers_constructed": false,
		"tables": map[string]any{"fixture": map[string]any{"rows": 1, "sha256": strings.Repeat("a", 64)}}})
	require(e)
	require(os.WriteFile(report, raw, 0600))
}
