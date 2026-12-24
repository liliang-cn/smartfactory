package main

import (
	"archive/tar"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func openWALTestDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", dbPath, err)
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	// Disable auto-checkpoint so writes stay in the -wal file until explicitly checkpointed.
	if _, err := db.Exec(`PRAGMA wal_autocheckpoint = 0`); err != nil {
		db.Close()
		t.Fatalf("disable wal_autocheckpoint on %s: %v", dbPath, err)
	}
	return db
}

func TestBackupAndRestoreOnlineWAL(t *testing.T) {
	srcDir := t.TempDir()

	// 1. Live root WAL SQLite DB: erp.db
	erpDB := openWALTestDB(t, filepath.Join(srcDir, "erp.db"))
	defer erpDB.Close()

	if _, err := erpDB.Exec(`CREATE TABLE orders (id INTEGER PRIMARY KEY, code TEXT NOT NULL)`); err != nil {
		t.Fatalf("create orders table: %v", err)
	}
	if _, err := erpDB.Exec(`INSERT INTO orders(code) VALUES ('WO-001'), ('WO-002')`); err != nil {
		t.Fatalf("insert initial orders: %v", err)
	}
	// Checkpoint once, then add more rows that remain strictly in -wal.
	if _, err := erpDB.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatalf("checkpoint erp.db: %v", err)
	}
	if _, err := erpDB.Exec(`INSERT INTO orders(code) VALUES ('WO-003-WAL'), ('WO-004-WAL')`); err != nil {
		t.Fatalf("insert wal orders: %v", err)
	}
	walInfo, err := os.Stat(filepath.Join(srcDir, "erp.db-wal"))
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty erp.db-wal before backup, err=%v", err)
	}

	// 2. Live nested WAL SQLite DB: knowledge/huaduan.db
	kbDB := openWALTestDB(t, filepath.Join(srcDir, "knowledge", "huaduan.db"))
	defer kbDB.Close()

	if _, err := kbDB.Exec(`CREATE TABLE facts (k TEXT PRIMARY KEY, v TEXT NOT NULL)`); err != nil {
		t.Fatalf("create facts table: %v", err)
	}
	if _, err := kbDB.Exec(`INSERT INTO facts(k, v) VALUES ('press_1', '800T'), ('die_temp', '220C')`); err != nil {
		t.Fatalf("insert facts: %v", err)
	}

	// 3. Empty (0-byte) .db file to verify fallback to direct file copy.
	emptyDBPath := filepath.Join(srcDir, "empty.db")
	if err := os.WriteFile(emptyDBPath, nil, 0o644); err != nil {
		t.Fatalf("write empty.db: %v", err)
	}

	// 4. Temp file that must be skipped by backup.
	if err := os.WriteFile(filepath.Join(srcDir, "scratch.tmp"), []byte("ignore me"), 0o644); err != nil {
		t.Fatalf("write scratch.tmp: %v", err)
	}

	// 5. Secret file with strict 0600 permissions.
	secretRel := filepath.Join("pipelines", "huaduan.json")
	secretPath := filepath.Join(srcDir, secretRel)
	if err := os.MkdirAll(filepath.Dir(secretPath), 0o755); err != nil {
		t.Fatalf("mkdir pipelines: %v", err)
	}
	secretContent := `{"dsn":"postgres://user:supersecret@10.0.0.5/erp"}`
	if err := os.WriteFile(secretPath, []byte(secretContent), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}
	if err := os.Chmod(secretPath, 0o600); err != nil {
		t.Fatalf("chmod secret file: %v", err)
	}

	// 6. Regular nested file.
	docRel := filepath.Join("docs", "sop", "forging.txt")
	docPath := filepath.Join(srcDir, docRel)
	if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
		t.Fatalf("mkdir docs/sop: %v", err)
	}
	docContent := "SOP: preheat die to 220C before first stroke.\n"
	if err := os.WriteFile(docPath, []byte(docContent), 0o644); err != nil {
		t.Fatalf("write doc file: %v", err)
	}

	// Run online hot backup while both WAL databases remain open and writable!
	archivePath := filepath.Join(t.TempDir(), "hot-backup.tar.gz")
	if err := runBackup([]string{"-data", srcDir, "-out", archivePath}); err != nil {
		t.Fatalf("runBackup failed: %v", err)
	}

	// Verify live DB is still open and writable after backup.
	if _, err := erpDB.Exec(`INSERT INTO orders(code) VALUES ('WO-005-AFTER')`); err != nil {
		t.Fatalf("live erp.db should remain writable after backup: %v", err)
	}

	// Inspect archive entries and manifest.json.
	entries, manifest := inspectArchive(t, archivePath)
	if manifest.DBCount != 2 {
		t.Errorf("manifest.DBCount = %d, want 2", manifest.DBCount)
	}
	if manifest.FileCount != 5 {
		t.Errorf("manifest.FileCount = %d, want 5 (entries: %v)", manifest.FileCount, entries)
	}
	if manifest.CreatedAt == "" || manifest.Version == "" {
		t.Errorf("manifest missing metadata: %+v", manifest)
	}
	for _, name := range entries {
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, "-wal") || strings.HasSuffix(lower, "-shm") || strings.HasSuffix(lower, "-journal") || strings.HasSuffix(lower, ".tmp") {
			t.Errorf("archive should not contain sidecar/temp file %q", name)
		}
	}

	// Restore into a fresh directory.
	restoreDir := filepath.Join(t.TempDir(), "restored")
	if err := runRestore([]string{"-in", archivePath, "-data", restoreDir}); err != nil {
		t.Fatalf("runRestore into fresh dir failed: %v", err)
	}

	// manifest.json must not be extracted into target data directory.
	if _, err := os.Stat(filepath.Join(restoreDir, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("manifest.json should not be extracted into target dir")
	}

	// Verify restored erp.db has all 4 rows (including uncheckpointed WAL writes), not the post-backup row.
	verifyErpOrders := func(dir string) {
		t.Helper()
		db, err := sql.Open("sqlite", filepath.Join(dir, "erp.db"))
		if err != nil {
			t.Fatalf("open restored erp.db: %v", err)
		}
		defer db.Close()
		rows, err := db.Query(`SELECT code FROM orders ORDER BY id`)
		if err != nil {
			t.Fatalf("query restored orders: %v", err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var code string
			if err := rows.Scan(&code); err != nil {
				t.Fatalf("scan order: %v", err)
			}
			got = append(got, code)
		}
		want := []string{"WO-001", "WO-002", "WO-003-WAL", "WO-004-WAL"}
		if len(got) != len(want) {
			t.Fatalf("restored orders = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("restored orders[%d] = %q, want %q", i, got[i], want[i])
			}
		}
	}
	verifyErpOrders(restoreDir)

	// Verify restored nested knowledge/huaduan.db has all committed WAL rows.
	restoredKB, err := sql.Open("sqlite", filepath.Join(restoreDir, "knowledge", "huaduan.db"))
	if err != nil {
		t.Fatalf("open restored huaduan.db: %v", err)
	}
	defer restoredKB.Close()
	var pressVal, dieVal string
	if err := restoredKB.QueryRow(`SELECT v FROM facts WHERE k = 'press_1'`).Scan(&pressVal); err != nil || pressVal != "800T" {
		t.Fatalf("restored press_1 = %q (err=%v), want 800T", pressVal, err)
	}
	if err := restoredKB.QueryRow(`SELECT v FROM facts WHERE k = 'die_temp'`).Scan(&dieVal); err != nil || dieVal != "220C" {
		t.Fatalf("restored die_temp = %q (err=%v), want 220C", dieVal, err)
	}

	// Verify secret file content and exact 0600 permissions.
	restoredSecret := filepath.Join(restoreDir, secretRel)
	gotSecret, err := os.ReadFile(restoredSecret)
	if err != nil {
		t.Fatalf("read restored secret: %v", err)
	}
	if string(gotSecret) != secretContent {
		t.Errorf("restored secret content = %q, want %q", string(gotSecret), secretContent)
	}
	secretInfo, err := os.Stat(restoredSecret)
	if err != nil {
		t.Fatalf("stat restored secret: %v", err)
	}
	if perm := secretInfo.Mode().Perm(); perm != 0o600 {
		t.Errorf("restored secret permissions = %04o, want 0600", perm)
	}

	// Verify regular nested file and 0-byte .db fallback file.
	gotDoc, err := os.ReadFile(filepath.Join(restoreDir, docRel))
	if err != nil || string(gotDoc) != docContent {
		t.Fatalf("restored doc = %q (err=%v), want %q", string(gotDoc), err, docContent)
	}
	emptyInfo, err := os.Stat(filepath.Join(restoreDir, "empty.db"))
	if err != nil || emptyInfo.Size() != 0 {
		t.Fatalf("restored empty.db stat err=%v size=%v, want 0-byte file", err, emptyInfo)
	}

	// Non-empty directory MUST fail without -force.
	if err := runRestore([]string{"-in", archivePath, "-data", restoreDir}); err == nil {
		t.Fatalf("expected runRestore into non-empty dir without -force to fail")
	}

	// Modify file, loosen mode, and plant a stale -wal file; restore WITH -force must succeed cleanly.
	if err := os.WriteFile(restoredSecret, []byte("corrupted"), 0o644); err != nil {
		t.Fatalf("tamper secret: %v", err)
	}
	if err := os.Chmod(restoredSecret, 0o644); err != nil {
		t.Fatalf("chmod tampered secret: %v", err)
	}
	staleWAL := filepath.Join(restoreDir, "erp.db-wal")
	if err := os.WriteFile(staleWAL, []byte("stale garbage wal"), 0o644); err != nil {
		t.Fatalf("plant stale wal: %v", err)
	}

	if err := runRestore([]string{"-in", archivePath, "-data", restoreDir, "-force"}); err != nil {
		t.Fatalf("runRestore with -force failed: %v", err)
	}
	if _, err := os.Stat(staleWAL); !os.IsNotExist(err) {
		t.Errorf("expected stale erp.db-wal to be removed on -force restore")
	}
	gotSecret, err = os.ReadFile(restoredSecret)
	if err != nil || string(gotSecret) != secretContent {
		t.Fatalf("restored secret after -force = %q (err=%v), want %q", string(gotSecret), err, secretContent)
	}
	secretInfo, err = os.Stat(restoredSecret)
	if err != nil || secretInfo.Mode().Perm() != 0o600 {
		t.Fatalf("restored secret mode after -force = %04o (err=%v), want 0600", secretInfo.Mode().Perm(), err)
	}
	verifyErpOrders(restoreDir)
}

func TestRestoreRejectsUnsafeArchives(t *testing.T) {
	cases := []struct {
		name string
		hdr  *tar.Header
		body string
	}{
		{
			name: "dotdot_traversal",
			hdr:  &tar.Header{Name: "../escape.txt", Mode: 0o644, Typeflag: tar.TypeReg},
			body: "boom",
		},
		{
			name: "nested_traversal",
			hdr:  &tar.Header{Name: "sub/../../escape.txt", Mode: 0o644, Typeflag: tar.TypeReg},
			body: "boom",
		},
		{
			name: "absolute_path",
			hdr:  &tar.Header{Name: "/tmp/escape.txt", Mode: 0o644, Typeflag: tar.TypeReg},
			body: "boom",
		},
		{
			name: "backslash_traversal",
			hdr:  &tar.Header{Name: `..\escape.txt`, Mode: 0o644, Typeflag: tar.TypeReg},
			body: "boom",
		},
		{
			name: "symlink",
			hdr:  &tar.Header{Name: "evil-link", Mode: 0o777, Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		},
		{
			name: "hardlink",
			hdr:  &tar.Header{Name: "evil-hardlink", Mode: 0o644, Typeflag: tar.TypeLink, Linkname: "ok.txt"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archivePath := filepath.Join(t.TempDir(), tc.name+".tar.gz")
			writeCustomArchive(t, archivePath, []struct {
				hdr  *tar.Header
				body string
			}{
				// Include a benign entry BEFORE the malicious one to confirm nothing is extracted pre-validation.
				{hdr: &tar.Header{Name: "ok.txt", Mode: 0o644, Typeflag: tar.TypeReg}, body: "hello"},
				{hdr: tc.hdr, body: tc.body},
			})

			targetDir := filepath.Join(t.TempDir(), "target")
			if err := runRestore([]string{"-in", archivePath, "-data", targetDir}); err == nil {
				t.Fatalf("expected runRestore to reject %s, but it succeeded", tc.name)
			}
			// Nothing should have been extracted.
			if _, err := os.Stat(filepath.Join(targetDir, "ok.txt")); !os.IsNotExist(err) {
				t.Fatalf("benign file ok.txt should not have been extracted when archive failed validation")
			}
		})
	}
}

func TestBackupKeepPruning(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "state.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatalf("write state.json: %v", err)
	}

	backupDir := t.TempDir()

	// Seed 3 older backups with distinct mtimes plus an unrelated file.
	baseTime := time.Now().Add(-10 * time.Minute)
	oldNames := []string{
		"smartfactory-backup-20260101-000001.tar.gz",
		"smartfactory-backup-20260101-000002.tar.gz",
		"smartfactory-backup-20260101-000003.tar.gz",
	}
	for i, name := range oldNames {
		p := filepath.Join(backupDir, name)
		if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		ts := baseTime.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatalf("chtimes %s: %v", name, err)
		}
	}
	unrelated := filepath.Join(backupDir, "notes.txt")
	if err := os.WriteFile(unrelated, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write unrelated file: %v", err)
	}

	// Run backup targeting the directory with -keep 2.
	if err := runBackup([]string{"-data", srcDir, "-out", backupDir, "-keep", "2"}); err != nil {
		t.Fatalf("runBackup with -keep 2 failed: %v", err)
	}

	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", backupDir, err)
	}
	var keptBackups []string
	hasNotes := false
	for _, e := range entries {
		if e.Name() == "notes.txt" {
			hasNotes = true
			continue
		}
		if strings.HasPrefix(e.Name(), backupPrefix) && strings.HasSuffix(e.Name(), backupSuffix) {
			keptBackups = append(keptBackups, e.Name())
		}
	}
	if !hasNotes {
		t.Errorf("unrelated file notes.txt should not be deleted by -keep")
	}
	if len(keptBackups) != 2 {
		t.Fatalf("kept %d backups (%v), want 2", len(keptBackups), keptBackups)
	}
	for _, pruned := range oldNames[:2] {
		if _, err := os.Stat(filepath.Join(backupDir, pruned)); !os.IsNotExist(err) {
			t.Errorf("expected old backup %s to be pruned", pruned)
		}
	}
	if _, err := os.Stat(filepath.Join(backupDir, oldNames[2])); err != nil {
		t.Errorf("expected newest pre-existing backup %s to be kept: %v", oldNames[2], err)
	}

	// Also verify -keep 2 when -out is an explicit file path in that directory.
	explicitOut := filepath.Join(backupDir, "smartfactory-backup-20991231-235959.tar.gz")
	if err := runBackup([]string{"-data", srcDir, "-out", explicitOut, "-keep", "2"}); err != nil {
		t.Fatalf("runBackup explicit -out with -keep 2 failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupDir, oldNames[2])); !os.IsNotExist(err) {
		t.Errorf("expected %s to be pruned after creating newer explicit backup", oldNames[2])
	}
	if _, err := os.Stat(explicitOut); err != nil {
		t.Errorf("expected explicit backup %s to exist: %v", explicitOut, err)
	}
}

func inspectArchive(t *testing.T, archivePath string) ([]string, backupManifestDoc) {
	t.Helper()
	f, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	var names []string
	var manifest backupManifestDoc
	foundManifest := false

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		if hdr.Name == backupManifest {
			raw, err := io.ReadAll(tr)
			if err != nil {
				t.Fatalf("read manifest: %v", err)
			}
			if err := json.Unmarshal(raw, &manifest); err != nil {
				t.Fatalf("unmarshal manifest: %v", err)
			}
			foundManifest = true
			continue
		}
		names = append(names, hdr.Name)
	}
	if !foundManifest {
		t.Fatalf("manifest.json missing from archive")
	}
	return names, manifest
}

func writeCustomArchive(t *testing.T, archivePath string, items []struct {
	hdr  *tar.Header
	body string
}) {
	t.Helper()
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create archive: %v", err)
	}
	defer f.Close()

	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for _, it := range items {
		hdr := *it.hdr
		if hdr.Typeflag == tar.TypeReg {
			hdr.Size = int64(len(it.body))
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatalf("write header %q: %v", hdr.Name, err)
		}
		if hdr.Size > 0 {
			if _, err := io.WriteString(tw, it.body); err != nil {
				t.Fatalf("write body %q: %v", hdr.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
}
