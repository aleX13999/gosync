package usecase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var ErrInvalidConfig = errors.New("invalid config")

type BackupInput struct {
	Source      string
	Destination string
	DryRun      bool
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

	src, dst, err := validate(in)
	if err != nil {
		return out, err
	}

	if !in.DryRun {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return out, fmt.Errorf("create destination: %w", err)
		}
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
			fail(path, "scan", err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}

		if d.IsDir() {
			return nil
		}

		if !d.Type().IsRegular() {
			return nil // skip symbolic links, sockets, and devices.
		}

		rel, err := filepath.Rel(src, path)
		if err != nil {
			fail(path, "scan", err)
			return nil
		}

		out.Scanned++

		info, err := d.Info()
		if err != nil {
			fail(rel, "stat", err)
			return nil
		}

		target := filepath.Join(dst, rel)

		if upToDate(info, target) {
			out.Skipped++
			out.Actions = append(out.Actions, Action{Path: rel, Op: "skip"})
			return nil
		}

		out.Actions = append(out.Actions, Action{Path: rel, Op: "copy"})
		if in.DryRun {
			return nil
		}

		n, err := copyFile(ctx, path, target, info)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			fail(rel, "copy", err)
			return nil
		}
		out.Copied++
		out.BytesCopied += n

		return nil
	})

	if walkErr != nil {
		return out, fmt.Errorf("walk source: %w", walkErr)
	}

	return out, nil
}

func copyFile(ctx context.Context, src, path string, info os.FileInfo) (n int64, err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, fmt.Errorf("create destination directory: %w", err)
	}

	in, err := os.Open(src)
	if err != nil {
		return 0, fmt.Errorf("open source: %w", err)
	}
	defer func(in *os.File) {
		_ = in.Close()
	}(in)

	tmp, err := os.CreateTemp(dir, ".gosync-tmp-*")
	if err != nil {
		return 0, fmt.Errorf("create temp: %w", err)
	}
	tmpName := tmp.Name()

	defer func() {
		if err != nil {
			err := os.Remove(tmpName)
			if err != nil {
				return
			}
		}
	}()

	defer func(tmp *os.File) {
		err := tmp.Close()
		if err != nil {
			return
		}
	}(tmp)

	n, err = io.Copy(tmp, ctxReader{ctx: ctx, r: in})
	if err != nil {
		return 0, fmt.Errorf("copy data: %w", err)
	}
	if err = tmp.Chmod(info.Mode().Perm()); err != nil {
		return 0, fmt.Errorf("chmod: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		return 0, fmt.Errorf("sync: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return 0, fmt.Errorf("close: %w", err)
	}
	if err = os.Rename(tmpName, path); err != nil {
		return 0, fmt.Errorf("rename: %w", err)
	}
	if err = os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		return 0, fmt.Errorf("chtimes: %w", err)
	}
	return n, nil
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

func upToDate(src os.FileInfo, target string) bool {
	dst, err := os.Stat(target)
	if err != nil || !dst.Mode().IsRegular() {
		return false
	}
	return dst.Size() == src.Size() && dst.ModTime().Equal(src.ModTime())
}
