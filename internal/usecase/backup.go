package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aleX13999/gosync/internal/adapter/manifestjson"
	"github.com/aleX13999/gosync/internal/domain"
)

var ErrInvalidConfig = errors.New("invalid config")

const copyBufferSize = 128 * 1024

type BackupInput struct {
	Source      string
	Destination string
	DryRun      bool
	Checksum    bool
}

type Action struct {
	Path string
	Op   string
}

type Failure struct {
	Path string
	Op   string
	Err  error
}

type BackupOutput struct {
	Scanned     int
	Copied      int
	Skipped     int
	Failed      int
	BytesCopied int64
	Actions     []Action
	Failures    []Failure
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func Backup(ctx context.Context, in BackupInput) (BackupOutput, error) {
	var out BackupOutput
	if err := ctx.Err(); err != nil {
		return out, err
	}

	src, dst, err := validate(in)
	if err != nil {
		return out, err
	}

	if !in.DryRun {
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return out, fmt.Errorf("create destination: %w", err)
		}
	}
	manifest, err := manifestjson.Load(ctx, dst)
	if err != nil {
		return out, fmt.Errorf("load destination manifest: %w", err)
	}
	if manifest.Source != src {
		manifest = domain.Manifest{Version: domain.ManifestVersion, Source: src, CreatedAt: time.Now().UTC()}
	}
	entries := make(map[string]domain.FileEntry, len(manifest.Files))
	for _, entry := range manifest.Files {
		entries[entry.Path] = entry
	}

	fail := func(path, op string, err error) {
		out.Failed++
		out.Failures = append(out.Failures, Failure{Path: path, Op: op, Err: err})
	}

	walkErr := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}

		if err != nil {
			if path == src {
				return err
			}
			fail(path, "scan", err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}

		if path == src {
			return nil
		}

		rel, err := filepath.Rel(src, path)
		if err != nil {
			fail(path, "scan", err)
			return nil
		}
		key := filepath.ToSlash(rel)
		if domain.IsMetadataPath(key) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // skip directories, symbolic links, sockets, and devices.
		}

		out.Scanned++
		local, err := filepath.Localize(key)
		if err != nil {
			fail(rel, "path", err)
			return nil
		}

		info, err := d.Info()
		if err != nil {
			fail(rel, "stat", err)
			return nil
		}

		entry, exists := entries[key]
		unchanged := false
		if exists && info.Size() == entry.Size {
			if in.Checksum {
				hash, err := hashFile(ctx, path)
				if err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return ctxErr
					}
					fail(rel, "checksum", err)
					return nil
				}
				unchanged = strings.EqualFold(hash, entry.SHA256)
			} else {
				unchanged = info.ModTime().Equal(entry.ModTime)
			}
		}
		if unchanged {
			out.Skipped++
			out.Actions = append(out.Actions, Action{Path: rel, Op: "skip"})
			return nil
		}

		out.Actions = append(out.Actions, Action{Path: rel, Op: "copy"})
		if in.DryRun {
			return nil
		}

		n, hash, err := copyFile(ctx, path, filepath.Join(dst, local), info)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			fail(rel, "copy", err)
			return nil
		}
		out.Copied++
		out.BytesCopied += n
		entries[key] = domain.FileEntry{
			Path: key, Size: n, ModTime: info.ModTime().UTC(), Mode: uint32(info.Mode().Perm()),
			SHA256: hash, BackedUpAt: time.Now().UTC(),
		}

		return nil
	})

	if walkErr != nil {
		return out, fmt.Errorf("walk source: %w", walkErr)
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if !in.DryRun {
		manifest.Files = make([]domain.FileEntry, 0, len(entries))
		for _, entry := range entries {
			manifest.Files = append(manifest.Files, entry)
		}
		sort.Slice(manifest.Files, func(i, j int) bool { return manifest.Files[i].Path < manifest.Files[j].Path })
		manifest.UpdatedAt = time.Now().UTC()
		if err := manifestjson.Save(ctx, dst, manifest); err != nil {
			return out, fmt.Errorf("save destination manifest: %w", err)
		}
	}

	return out, nil
}

func copyFile(ctx context.Context, src, path string, info os.FileInfo) (int64, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, "", fmt.Errorf("create destination directory: %w", err)
	}

	in, err := os.Open(src)
	if err != nil {
		return 0, "", fmt.Errorf("open source: %w", err)
	}
	defer in.Close()

	tmp, err := os.CreateTemp(dir, ".gosync-tmp-*")
	if err != nil {
		return 0, "", fmt.Errorf("create temp: %w", err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	hasher := sha256.New()
	n, err := streamFile(ctx, io.MultiWriter(tmp, hasher), in)
	if err != nil {
		return 0, "", fmt.Errorf("copy data: %w", err)
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return 0, "", fmt.Errorf("chmod: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return 0, "", fmt.Errorf("sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return 0, "", fmt.Errorf("close: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return 0, "", fmt.Errorf("rename: %w", err)
	}
	committed = true
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		return 0, "", fmt.Errorf("chtimes: %w", err)
	}
	return n, hex.EncodeToString(hasher.Sum(nil)), nil
}

func validate(in BackupInput) (src, dst string, err error) {
	if in.Source == "" || in.Destination == "" {
		return "", "", fmt.Errorf("%w: source and destination are required", ErrInvalidConfig)
	}

	src, err = filepath.Abs(in.Source)
	if err != nil {
		return "", "", fmt.Errorf("%w: source: %v", ErrInvalidConfig, err)
	}

	dst, err = filepath.Abs(in.Destination)
	if err != nil {
		return "", "", fmt.Errorf("%w: destination: %v", ErrInvalidConfig, err)
	}

	info, err := os.Stat(src)
	if err != nil {
		return "", "", fmt.Errorf("%w: source: %v", ErrInvalidConfig, err)
	}

	if !info.IsDir() {
		return "", "", fmt.Errorf("%w: source is not a directory", ErrInvalidConfig)
	}

	if dstInfo, err := os.Stat(dst); err == nil && !dstInfo.IsDir() {
		return "", "", fmt.Errorf("%w: destination is not a directory", ErrInvalidConfig)
	}

	if src == dst {
		return "", "", fmt.Errorf("%w: source and destination are the same", ErrInvalidConfig)
	}

	if isInside(src, dst) {
		return "", "", fmt.Errorf("%w: destination is inside source", ErrInvalidConfig)
	}

	return src, dst, nil
}

func isInside(src, dst string) bool {
	rel, err := filepath.Rel(src, dst)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func hashFile(ctx context.Context, path string) (string, error) {
	in, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open source: %w", err)
	}
	defer in.Close()
	hasher := sha256.New()
	if _, err := streamFile(ctx, hasher, in); err != nil {
		return "", fmt.Errorf("read source: %w", err)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func streamFile(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	return io.CopyBuffer(dst, ctxReader{ctx: ctx, r: src}, make([]byte, copyBufferSize))
}
