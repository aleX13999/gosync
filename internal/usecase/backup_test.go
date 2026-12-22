package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBackupCopiesAllFilesOnFirstRun(t *testing.T) {
	in := backupInput(t)
	writeBackupFile(t, in.Source, "a.txt", "one")
	writeBackupFile(t, in.Source, "nested/b.txt", "two!")

	out := runBackup(t, in)
	if out.Scanned != 2 || out.Copied != 2 || out.Skipped != 0 || out.BytesCopied != 7 {
		t.Fatalf("unexpected result: %+v", out)
	}
	assertBackupFile(t, in.Destination, "a.txt", "one")
	assertBackupFile(t, in.Destination, "nested/b.txt", "two!")
}

func TestBackupSkipsUnchangedFiles(t *testing.T) {
	in := backupInput(t)
	writeBackupFile(t, in.Source, "a.txt", "same")
	runBackup(t, in)

	out := runBackup(t, in)
	if out.Copied != 0 || out.Skipped != 1 || out.BytesCopied != 0 {
		t.Fatalf("unexpected result: %+v", out)
	}
}

func TestBackupCopiesChangedFile(t *testing.T) {
	in := backupInput(t)
	writeBackupFile(t, in.Source, "a.txt", "old")
	runBackup(t, in)
	writeBackupFile(t, in.Source, "a.txt", "new content")

	out := runBackup(t, in)
	if out.Copied != 1 || out.Skipped != 0 {
		t.Fatalf("unexpected result: %+v", out)
	}
	assertBackupFile(t, in.Destination, "a.txt", "new content")
}

func TestBackupDryRunDoesNotCreateDestination(t *testing.T) {
	in := backupInput(t)
	in.DryRun = true
	writeBackupFile(t, in.Source, "a.txt", "data")

	out := runBackup(t, in)
	if out.Copied != 0 || len(out.Actions) != 1 || out.Actions[0].Op != "copy" {
		t.Fatalf("unexpected result: %+v", out)
	}
	assertMissing(t, in.Destination)
}

func TestBackupRejectsDestinationInsideSource(t *testing.T) {
	in := backupInput(t)
	in.Destination = filepath.Join(in.Source, "backup")
	if _, err := Backup(context.Background(), in); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("got %v, want ErrInvalidConfig", err)
	}
	assertMissing(t, in.Destination)
}

func TestBackupStopsOnCanceledContext(t *testing.T) {
	in := backupInput(t)
	writeBackupFile(t, in.Source, "a.txt", "data")
	in.Destination = filepath.Join(in.Destination, "nested")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out, err := Backup(ctx, in)
	if !errors.Is(err, context.Canceled) || out.Scanned != 0 || out.Copied != 0 {
		t.Fatalf("got %+v, %v; want cancellation before scanning", out, err)
	}
	assertMissing(t, filepath.Dir(in.Destination))
}

func TestBackupUsesManifestInsteadOfDestinationMetadata(t *testing.T) {
	in := backupInput(t)
	source := writeBackupFile(t, in.Source, "nested/a.txt", "data")
	writeBackupFile(t, in.Source, "nested/.gosync/private.json", "ignore")
	target := writeBackupFile(t, in.Destination, "nested/a.txt", "fake")
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	// A destination file with matching size and mtime is not a substitute for a manifest.
	if err := os.Chtimes(target, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if out := runBackup(t, in); out.Scanned != 1 || out.Copied != 1 {
		t.Fatalf("unexpected result: %+v", out)
	}
	assertBackupFile(t, in.Destination, "nested/a.txt", "data")
	assertMissing(t, filepath.Join(in.Destination, "nested", ".gosync"))

	var manifest struct {
		Version int
		Files   []struct {
			Path    string
			Size    int64
			ModTime time.Time `json:"mod_time"`
			Mode    uint32
			SHA256  string
		}
	}
	if err := json.Unmarshal([]byte(readBackupFile(t, in.Destination, ".gosync/manifest.json")), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Version != 1 || len(manifest.Files) != 1 {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
	entry := manifest.Files[0]
	if entry.Path != "nested/a.txt" || entry.Size != 4 || !entry.ModTime.Equal(info.ModTime()) ||
		entry.Mode != uint32(info.Mode().Perm()) || entry.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("data"))) {
		t.Fatalf("unexpected manifest entry: %+v", entry)
	}
}

func TestBackupDryRunLeavesExistingManifestUntouched(t *testing.T) {
	in := backupInput(t)
	writeBackupFile(t, in.Source, "a.txt", "old")
	runBackup(t, in)
	manifest := readBackupFile(t, in.Destination, ".gosync/manifest.json")
	writeBackupFile(t, in.Source, "a.txt", "new content")
	in.DryRun = true

	out := runBackup(t, in)
	if len(out.Actions) != 1 || out.Actions[0].Op != "copy" || out.Copied != 0 {
		t.Fatalf("unexpected result: %+v", out)
	}
	assertBackupFile(t, in.Destination, "a.txt", "old")
	assertBackupFile(t, in.Destination, ".gosync/manifest.json", manifest)
}

func TestBackupRejectsCorruptManifestBeforeCopying(t *testing.T) {
	in := backupInput(t)
	writeBackupFile(t, in.Source, "a.txt", "data")
	writeBackupFile(t, in.Destination, ".gosync/manifest.json", "{")

	if out, err := Backup(context.Background(), in); err == nil || out.Copied != 0 {
		t.Fatalf("got %+v, %v; want fatal manifest error", out, err)
	}
	assertMissing(t, filepath.Join(in.Destination, "a.txt"))
	assertBackupFile(t, in.Destination, ".gosync/manifest.json", "{")
}

func TestBackupChecksumDetectsChangedContentWithSameSizeAndMtime(t *testing.T) {
	in := backupInput(t)
	source := writeBackupFile(t, in.Source, "a.txt", "old")
	mtime := time.Unix(1700000000, 0)
	setBackupMtime(t, source, mtime)
	runBackup(t, in)
	writeBackupFile(t, in.Source, "a.txt", "new")
	setBackupMtime(t, source, mtime)

	if out := runBackup(t, in); out.Skipped != 1 || out.Copied != 0 {
		t.Fatalf("without checksum: %+v", out)
	}
	assertBackupFile(t, in.Destination, "a.txt", "old")

	in.Checksum = true
	if out := runBackup(t, in); out.Copied != 1 || out.Skipped != 0 {
		t.Fatalf("with checksum: %+v", out)
	}
	assertBackupFile(t, in.Destination, "a.txt", "new")

	setBackupMtime(t, source, mtime.Add(time.Hour))
	if out := runBackup(t, in); out.Skipped != 1 || out.Copied != 0 {
		t.Fatalf("with checksum and only mtime changed: %+v", out)
	}
}

func setBackupMtime(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func backupInput(t *testing.T) BackupInput {
	t.Helper()
	return BackupInput{Source: t.TempDir(), Destination: filepath.Join(t.TempDir(), "backup")}
}

func runBackup(t *testing.T, in BackupInput) BackupOutput {
	t.Helper()
	out, err := Backup(context.Background(), in)
	if err != nil || out.Failed != 0 {
		t.Fatalf("backup: %+v, %v", out, err)
	}
	return out
}

func writeBackupFile(t *testing.T, root, rel, content string) string {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertBackupFile(t *testing.T, root, rel, want string) {
	t.Helper()
	if got := readBackupFile(t, root, rel); got != want {
		t.Fatalf("%s: got %q, want %q", rel, got, want)
	}
}

func readBackupFile(t *testing.T, root, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s: got %v, want path not to exist", path, err)
	}
}
