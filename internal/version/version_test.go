package version

import (
	"encoding/json"
	"os"
	"testing"
)

// TestManifestVersionMatchesCode pins extension.json's version (what the host
// shows in `ext list`) equal to Version (what ext.New sends in the protocol
// hello). They are two sources for the same fact; bump them together at release.
// This guard fails the build if they drift — the silent failure mode otherwise.
//
// The path is relative to this package dir, which is where `go test` runs it
// from, so it resolves the repo-root extension.json under `just test`/`just ci`
// (both run ./internal/...).
func TestManifestVersionMatchesCode(t *testing.T) {
	b, err := os.ReadFile("../../extension.json")
	if err != nil {
		t.Fatalf("read extension.json: %v", err)
	}
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("parse extension.json: %v", err)
	}
	if m.Version != Version {
		t.Errorf("extension.json version %q != internal/version.Version %q — bump them together", m.Version, Version)
	}
}
