package domain

import (
	"strings"
	"time"
)

const (
	ManifestVersion = 1
	MetadataDir     = ".gosync"
)

// Manifest records the files successfully backed up to a destination.
type Manifest struct {
	Version   int         `json:"version"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
	Source    string      `json:"source"`
	Files     []FileEntry `json:"files"`
}

// FileEntry describes the data and permissions captured by a successful copy.
type FileEntry struct {
	Path       string    `json:"path"` // Relative to the backup root, with slash separators.
	Size       int64     `json:"size"`
	ModTime    time.Time `json:"mod_time"`
	Mode       uint32    `json:"mode"`   // Permission bits only (0 through 0o777).
	SHA256     string    `json:"sha256"` // Hex-encoded SHA-256 of the copied bytes.
	BackedUpAt time.Time `json:"backed_up_at"`
}

// IsMetadataPath reports whether a slash-separated path uses the reserved
// namespace. Both backup traversal and any deletion pass must exclude it.
func IsMetadataPath(rel string) bool {
	for part := range strings.SplitSeq(rel, "/") {
		if strings.EqualFold(part, MetadataDir) {
			return true
		}
	}
	return false
}
