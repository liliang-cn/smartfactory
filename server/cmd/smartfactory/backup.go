package main

// smartfactory backup / restore: online hot backup and safe restore of the data directory.
//
//	smartfactory backup [-data ./data] [-out smartfactory-backup-YYYYMMDD-HHMMSS.tar.gz] [-keep N]
//	smartfactory restore -in BACKUP.tar.gz -data ./data [-force]
//
// SQLite databases (*.db) are snapshotted via VACUUM INTO so the server can keep running while
// the backup is taken. Sidecar files (*-wal, *-shm, *-journal) and *.tmp files are skipped.
// Restore rejects path traversal, absolute paths, and symlinks before touching the target dir,
// and preserves exact POSIX file permissions (such as 0600 key/credential files).

import (
	"archive/tar"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	backupPrefix   = "smartfactory-backup-"
	backupSuffix   = ".tar.gz"
	backupManifest = "manifest.json"
	sqliteMagic    = "SQLite format 3\x00"
)

type backupManifestDoc struct {
	CreatedAt string `json:"created_at"`
	Version   string `json:"version"`
	FileCount int    `json:"file_count"`
	DBCount   int    `json:"db_count"`
}

func runBackup(args []string) error {
	fsFlags := flag.NewFlagSet("backup", flag.ContinueOnError)
	dataDir := fsFlags.String("data", "./data", "source data directory")
	out := fsFlags.String("out", "", "output .tar.gz file path or directory (default: smartfactory-backup-YYYYMMDD-HHMMSS.tar.gz)")
	keep := fsFlags.Int("keep", 0, "keep newest N smartfactory-backup-*.tar.gz files in output directory (0 = keep all)")
	if err := fsFlags.Parse(args); err != nil {
		return err
	}
	if *keep < 0 {
		return errors.New("-keep must be >= 0")
	}

	srcInfo, err := os.Stat(*dataDir)
	if err != nil {
		return fmt.Errorf("data directory %s: %w", *dataDir, err)
	}
	if !srcInfo.IsDir() {
		return fmt.Errorf("data path %s is not a directory", *dataDir)
	}

	outPath, err := resolveBackupOutPath(*out, time.Now())
	if err != nil {
		return err
	}
	outDir := filepath.Dir(outPath)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output directory %s: %w", outDir, err)
	}

	absOutPath, err := filepath.Abs(outPath)
	if err != nil {
		return err
	}

	// Stage SQLite snapshots in a private temp directory.
	stageDir, err := os.MkdirTemp("", "smartfactory-backup-stage-*")
	if err != nil {
		return fmt.Errorf("create staging dir: %w", err)
	}
	defer os.RemoveAll(stageDir)

	// Write archive atomically via temp file in the same directory + rename.
	tmpFile, err := os.CreateTemp(outDir, ".smartfactory-backup-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp archive: %w", err)
	}
	tmpPath := tmpFile.Name()
	absTmpPath, _ := filepath.Abs(tmpPath)
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	gw := gzip.NewWriter(tmpFile)
	tw := tar.NewWriter(gw)

	var fileCount, dbCount int
	var stageSeq int

	walkErr := filepath.WalkDir(*dataDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == *dataDir {
			return nil
		}

		// Skip symlinks and other non-regular, non-directory entries.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}

		// Avoid archiving our own output or temp file if -out lives inside -data.
		if absP, err := filepath.Abs(p); err == nil {
			if absP == absOutPath || absP == absTmpPath {
				return nil
			}
		}

		name := d.Name()
		if shouldSkipBackupFile(name) {
			return nil
		}

		rel, err := filepath.Rel(*dataDir, p)
		if err != nil {
			return err
		}
		tarName := filepath.ToSlash(rel)
		if tarName == backupManifest {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		if strings.HasSuffix(strings.ToLower(name), ".db") {
			isDB, err := isSQLiteFile(p)
			if err != nil {
				return fmt.Errorf("inspect %s: %w", rel, err)
			}
			if isDB {
				stageSeq++
				stagePath := filepath.Join(stageDir, fmt.Sprintf("db-%d.db", stageSeq))
				if err := vacuumInto(p, stagePath); err != nil {
					return fmt.Errorf("snapshot %s: %w", rel, err)
				}
				err = writeTarFile(tw, stagePath, tarName, info.Mode().Perm(), info.ModTime())
				_ = os.Remove(stagePath)
				if err != nil {
					return fmt.Errorf("archive %s: %w", rel, err)
				}
				fileCount++
				dbCount++
				return nil
			}
		}

		if err := writeTarFile(tw, p, tarName, info.Mode().Perm(), info.ModTime()); err != nil {
			return fmt.Errorf("archive %s: %w", rel, err)
		}
		fileCount++
		return nil
	})
	if walkErr != nil {
		return walkErr
	}

	manifest := backupManifestDoc{
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Version:   version,
		FileCount: fileCount,
		DBCount:   dbCount,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	manifestBytes = append(manifestBytes, '\n')
	if err := tw.WriteHeader(&tar.Header{
		Name:    backupManifest,
		Mode:    0o644,
		Size:    int64(len(manifestBytes)),
		ModTime: time.Now().UTC(),
	}); err != nil {
		return fmt.Errorf("write manifest header: %w", err)
	}
	if _, err := tw.Write(manifestBytes); err != nil {
		return fmt.Errorf("write manifest body: %w", err)
	}

	if err := tw.Close(); err != nil {
		return fmt.Errorf("close tar: %w", err)
	}
	if err := gw.Close(); err != nil {
		return fmt.Errorf("close gzip: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("sync temp archive: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp archive: %w", err)
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		return fmt.Errorf("finalize archive %s: %w", outPath, err)
	}
	cleanupTmp = false

	if *keep > 0 {
		if err := pruneOldBackups(outDir, *keep); err != nil {
			return fmt.Errorf("prune old backups: %w", err)
		}
	}

	fmt.Printf("backup written to %s (%d files, %d databases)\n", outPath, fileCount, dbCount)
	return nil
}

func resolveBackupOutPath(out string, now time.Time) (string, error) {
	defaultName := backupPrefix + now.Format("20060102-150405") + backupSuffix
	if out == "" {
		return defaultName, nil
	}
	if strings.HasSuffix(out, "/") || strings.HasSuffix(out, string(os.PathSeparator)) {
		return filepath.Join(out, defaultName), nil
	}
	if fi, err := os.Stat(out); err == nil && fi.IsDir() {
		return filepath.Join(out, defaultName), nil
	}
	return out, nil
}

func shouldSkipBackupFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, "-wal") ||
		strings.HasSuffix(lower, "-shm") ||
		strings.HasSuffix(lower, "-journal") ||
		strings.HasSuffix(lower, ".tmp")
}

func isSQLiteFile(p string) (bool, error) {
	f, err := os.Open(p)
	if err != nil {
		return false, err
	}
	defer f.Close()
	var hdr [16]byte
	n, err := io.ReadFull(f, hdr[:])
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		return false, err
	}
	return n == len(sqliteMagic) && string(hdr[:]) == sqliteMagic, nil
}

func vacuumInto(srcPath, dstPath string) error {
	db, err := sql.Open("sqlite", srcPath+"?_pragma=busy_timeout(10000)")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`VACUUM INTO ?`, dstPath); err != nil {
		return err
	}
	return nil
}

func writeTarFile(tw *tar.Writer, srcPath, tarName string, mode fs.FileMode, modTime time.Time) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	if mode == 0 {
		mode = 0o644
	}
	hdr := &tar.Header{
		Name:    tarName,
		Mode:    int64(mode.Perm()),
		Size:    info.Size(),
		ModTime: modTime,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := io.CopyN(tw, f, info.Size()); err != nil {
		return err
	}
	return nil
}

func pruneOldBackups(dir string, keep int) error {
	if keep <= 0 {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type backupFile struct {
		name    string
		modTime time.Time
	}
	var backups []backupFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, backupPrefix) || !strings.HasSuffix(name, backupSuffix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		backups = append(backups, backupFile{name: name, modTime: info.ModTime()})
	}
	if len(backups) <= keep {
		return nil
	}
	sort.Slice(backups, func(i, j int) bool {
		if !backups[i].modTime.Equal(backups[j].modTime) {
			return backups[i].modTime.After(backups[j].modTime)
		}
		return backups[i].name > backups[j].name
	})
	for _, old := range backups[keep:] {
		if err := os.Remove(filepath.Join(dir, old.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func runRestore(args []string) error {
	fsFlags := flag.NewFlagSet("restore", flag.ContinueOnError)
	in := fsFlags.String("in", "", "path to backup .tar.gz archive (required)")
	dataDir := fsFlags.String("data", "", "target data directory (required)")
	force := fsFlags.Bool("force", false, "allow restoring into a non-empty directory")
	if err := fsFlags.Parse(args); err != nil {
		return err
	}
	if *in == "" || *dataDir == "" {
		return errors.New("usage: smartfactory restore -in BACKUP.tar.gz -data DIR [-force]")
	}

	// Refuse non-empty target directory unless -force is set.
	if fi, err := os.Stat(*dataDir); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("target path %s exists and is not a directory", *dataDir)
		}
		entries, err := os.ReadDir(*dataDir)
		if err != nil {
			return fmt.Errorf("read target directory %s: %w", *dataDir, err)
		}
		if len(entries) > 0 && !*force {
			return fmt.Errorf("target directory %s is not empty (use -force to overwrite)", *dataDir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat target directory %s: %w", *dataDir, err)
	}

	absDataDir, err := filepath.Abs(*dataDir)
	if err != nil {
		return err
	}

	// Pass 1: validate the entire archive before creating or modifying any target files.
	if err := validateBackupArchive(*in, absDataDir); err != nil {
		return err
	}

	// Pass 2: extract validated entries into target directory.
	if err := os.MkdirAll(absDataDir, 0o755); err != nil {
		return fmt.Errorf("create target directory %s: %w", *dataDir, err)
	}

	restoredCount, err := extractBackupArchive(*in, absDataDir)
	if err != nil {
		return err
	}

	fmt.Printf("restored %d files from %s to %s\n", restoredCount, *in, *dataDir)
	return nil
}

func validateBackupArchive(archivePath, absRoot string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open archive %s: %w", archivePath, err)
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("read gzip archive %s: %w", archivePath, err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}
		if err := validateTarHeader(hdr, absRoot); err != nil {
			return err
		}
	}
	return nil
}

func validateTarHeader(hdr *tar.Header, absRoot string) error {
	switch hdr.Typeflag {
	case tar.TypeReg, tar.TypeRegA, tar.TypeDir:
	case tar.TypeSymlink, tar.TypeLink:
		return fmt.Errorf("unsafe archive entry %q: symlinks and hardlinks are not allowed", hdr.Name)
	default:
		return fmt.Errorf("unsafe archive entry %q: unsupported entry type %q", hdr.Name, hdr.Typeflag)
	}
	if hdr.Size < 0 {
		return fmt.Errorf("unsafe archive entry %q: negative size", hdr.Name)
	}
	if _, err := safeArchiveRelPath(hdr.Name, absRoot); err != nil {
		return err
	}
	return nil
}

func safeArchiveRelPath(name, absRoot string) (string, error) {
	if name == "" || strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("unsafe archive entry %q: invalid path", name)
	}
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) || filepath.IsAbs(name) {
		return "", fmt.Errorf("unsafe archive entry %q: absolute paths are not allowed", name)
	}
	if len(name) >= 2 && name[1] == ':' {
		return "", fmt.Errorf("unsafe archive entry %q: drive-qualified paths are not allowed", name)
	}
	if strings.Contains(name, `\`) {
		return "", fmt.Errorf("unsafe archive entry %q: backslashes are not allowed", name)
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return "", fmt.Errorf("unsafe archive entry %q: path traversal is not allowed", name)
		}
	}
	cleaned := path.Clean(name)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("unsafe archive entry %q: path traversal is not allowed", name)
	}
	if cleaned == "." {
		return ".", nil
	}
	rel := filepath.FromSlash(cleaned)
	dst := filepath.Join(absRoot, rel)
	prefix := absRoot + string(filepath.Separator)
	if !strings.HasPrefix(dst, prefix) {
		return "", fmt.Errorf("unsafe archive entry %q: escapes target directory", name)
	}
	return rel, nil
}

func extractBackupArchive(archivePath, absRoot string) (int, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return 0, fmt.Errorf("open archive %s: %w", archivePath, err)
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		return 0, fmt.Errorf("read gzip archive %s: %w", archivePath, err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	restored := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return restored, fmt.Errorf("read tar header: %w", err)
		}
		if err := validateTarHeader(hdr, absRoot); err != nil {
			return restored, err
		}
		rel, err := safeArchiveRelPath(hdr.Name, absRoot)
		if err != nil {
			return restored, err
		}
		if rel == "." || rel == backupManifest {
			continue
		}

		dstPath := filepath.Join(absRoot, rel)
		switch hdr.Typeflag {
		case tar.TypeDir:
			mode := fs.FileMode(hdr.Mode).Perm()
			if mode == 0 {
				mode = 0o755
			}
			if err := os.MkdirAll(dstPath, mode|0o700); err != nil {
				return restored, fmt.Errorf("create dir %s: %w", rel, err)
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := extractRegularFile(tr, hdr, dstPath); err != nil {
				return restored, fmt.Errorf("extract %s: %w", rel, err)
			}
			restored++
		}
	}
	return restored, nil
}

func extractRegularFile(r io.Reader, hdr *tar.Header, dstPath string) error {
	parent := filepath.Dir(dstPath)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}

	// Remove any stale SQLite sidecar files before replacing a .db file (critical under -force).
	if strings.HasSuffix(strings.ToLower(dstPath), ".db") {
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			_ = os.Remove(dstPath + suffix)
		}
	}

	perm := fs.FileMode(hdr.Mode).Perm()
	if perm == 0 {
		perm = 0o644
	}

	tmp, err := os.CreateTemp(parent, ".sf-restore-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, r); err != nil {
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if !hdr.ModTime.IsZero() {
		_ = os.Chtimes(tmpPath, hdr.ModTime, hdr.ModTime)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
