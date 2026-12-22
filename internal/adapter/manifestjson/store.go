package manifestjson

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/aleX13999/gosync/internal/domain"
)

const manifestName = "manifest.json"

// Load reads the existing manifest. A missing manifest returns a zero Manifest.
func Load(ctx context.Context, dst string) (domain.Manifest, error) {
	var manifest domain.Manifest
	if err := ctx.Err(); err != nil {
		return manifest, err
	}
	dir := filepath.Join(dst, domain.MetadataDir)
	if err := checkMetadataDir(dir); err != nil {
		return manifest, err
	}
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	if errors.Is(err, fs.ErrNotExist) {
		return manifest, nil
	}
	if err != nil {
		return manifest, fmt.Errorf("read manifest: %w", err)
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return domain.Manifest{}, fmt.Errorf("decode manifest: %w", err)
	}
	if manifest.Version != domain.ManifestVersion || manifest.Source == "" || manifest.Files == nil {
		return domain.Manifest{}, fmt.Errorf("invalid manifest header (version %d)", manifest.Version)
	}
	seen := make(map[string]struct{}, len(manifest.Files))
	for _, entry := range manifest.Files {
		if err := ctx.Err(); err != nil {
			return domain.Manifest{}, err
		}
		local, pathErr := filepath.Localize(entry.Path)
		if pathErr != nil || local == "." || domain.IsMetadataPath(entry.Path) {
			return domain.Manifest{}, fmt.Errorf("invalid manifest path %q", entry.Path)
		}
		if _, exists := seen[entry.Path]; exists {
			return domain.Manifest{}, fmt.Errorf("duplicate manifest path %q", entry.Path)
		}
		seen[entry.Path] = struct{}{}
		hash, hashErr := hex.DecodeString(entry.SHA256)
		if entry.Size < 0 || entry.Mode > 0o777 || hashErr != nil || len(hash) != sha256.Size {
			return domain.Manifest{}, fmt.Errorf("invalid manifest metadata for %q", entry.Path)
		}
	}
	return manifest, nil
}

// Save stages a manifest alongside the final file and only replaces it after
// the staged data has been synced and closed.
func Save(ctx context.Context, dst string, manifest domain.Manifest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Join(dst, domain.MetadataDir)
	if err := checkMetadataDir(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create manifest directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".manifest-*.tmp")
	if err != nil {
		return fmt.Errorf("create manifest temp file: %w", err)
	}
	name := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	if err := enc.Encode(manifest); err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync manifest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close manifest: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(name, filepath.Join(dir, manifestName)); err != nil {
		return fmt.Errorf("replace manifest: %w", err)
	}
	committed = true
	return nil
}

func checkMetadataDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect manifest directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("manifest directory %q is not a directory", dir)
	}
	return nil
}
