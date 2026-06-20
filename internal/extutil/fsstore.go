package extutil

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FileStore is the minimal persistence surface a session-keyed store needs:
// read, write, and resolve-to-a-writable-path, all by relative name. Keeping it
// an interface lets the store stay SDK-independent and unit-testable.
//
// In production, inject the terva SDK's ext.DataFS (Host().DataFS()) — a
// read-through view that layers the writable DataDir over the read-only install
// dir. It satisfies this interface as-is, and its copy-on-write is what
// auto-migrates state written under the OLD DataDir (which became the install
// dir when terva, in v0.105.2, split the writable data dir out): a read falls
// through to the old copy, and the next write rewrites it into the new DataDir.
// Tests inject a DirFS.
type FileStore interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm os.FileMode) error
	// Path is the writable path a WriteFile(name) would target, created by
	// nothing — used to quarantine a corrupt file aside.
	Path(name string) (string, error)
}

// DirFS is a single-directory FileStore: every name resolves under root. It is
// the test double and a usable fallback for any context without the SDK's
// layered DataFS. Names are relative and must not escape root; callers should
// pass traversal-safe names (see SessionFileName), and DirFS guards regardless.
type DirFS struct{ root string }

// NewDirFS returns a FileStore rooted at dir.
func NewDirFS(dir string) DirFS { return DirFS{root: dir} }

func (d DirFS) resolve(name string) (string, error) {
	if name == "" || filepath.IsAbs(name) || name == ".." ||
		strings.HasPrefix(name, ".."+string(filepath.Separator)) ||
		strings.Contains(name, string(filepath.Separator)) {
		return "", fmt.Errorf("invalid data file name %q", name)
	}
	return filepath.Join(d.root, name), nil
}

// ReadFile reads name from root.
func (d DirFS) ReadFile(name string) ([]byte, error) {
	p, err := d.resolve(name)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

// WriteFile writes name under root, creating root if needed.
func (d DirFS) WriteFile(name string, data []byte, perm os.FileMode) error {
	p, err := d.resolve(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, perm)
}

// Path returns root/name without creating anything.
func (d DirFS) Path(name string) (string, error) { return d.resolve(name) }
