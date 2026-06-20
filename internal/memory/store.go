// Package memory is the pure store for the terva memory extension: a small,
// agent-curated markdown file of durable facts. It depends only on the standard
// library + the extutil helpers, so it is fully unit-testable without the terva
// SDK (see store_test.go). Keep the split the template recommends: pure logic
// here, thin SDK glue in app.go.
//
// Two scopes share this one type, distinguished only by the file they bind to:
//   - PROJECT memory (NewStore) lives at <ProjectDataDir>/memory.md — facts
//     about one repo, keyed by the host's per-project dir.
//   - USER memory (NewUserStore) lives at <DataDir>/user.md — cross-project
//     facts about the person, shared by every project.
//
// An empty bound dir ("") means "no target" (e.g. --no-session) and the store
// stays in memory, writing nothing.
//
// Multi-process safety: the in-memory entries are a cache, never the source of
// truth. Every mutation takes a cross-process advisory lock (see lock.go),
// RELOADS the file, applies the change to that fresh state, and writes it back
// atomically — so two terva sessions sharing a file MERGE their edits instead of
// the last writer clobbering the other's whole delta. Reads are lock-free
// because writes are atomic (temp+rename), so a reader never sees a half file.
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"terva-ext-memory/internal/extutil"
)

// Bounds keep the injected block small enough to fit the host's static context
// budget (8 KiB) with headroom once both scopes plus the policy header are
// combined (see render.go), and keep any single entry terse.
const (
	// MaxEntryLen bounds one entry. Entries are meant to be one or two short
	// lines; we store each as a single sanitized line.
	MaxEntryLen = 500
	// MaxEntries caps the count so a runaway curator can't unbounded-grow.
	MaxEntries = 100
	// MaxMemoryBytes caps the serialized PROJECT file. ~6 KiB leaves headroom
	// under the 8 KiB static budget once the user section + policy are added.
	MaxMemoryBytes = 6144
	// userMaxBytes caps the serialized USER file. Smaller than project memory:
	// user-level facts are few and short (role, preferences, environment), and
	// the combined block must fit alongside project memory under 8 KiB.
	userMaxBytes = 1536

	fileName     = "memory.md"
	userFileName = "user.md"
)

// fileHeader / userFileHeader are written at the top of each file. Informational
// only; parsing keys off the "- " bullet prefix and ignores everything else, so
// the header (or any hand-edit that isn't a bullet) is tolerated.
const fileHeader = `# Project memory
#
# Agent-curated, durable notes about this project. Managed by the model via the
# memory tool and by you via /memory. One fact per bullet; keep them terse.
`

const userFileHeader = `# User memory
#
# Agent-curated, durable cross-project notes about the user (you). Managed by the
# model via the memory tool (scope=user) and by you via /memory. One fact per
# bullet; keep them terse.
`

// Store is one scope's memory list. It is safe for concurrent use within a
// process (s.mu) and across processes (a file lock taken per mutation).
type Store struct {
	mu         sync.Mutex
	name       string // base filename (memory.md / user.md)
	header     string // file header for this scope
	maxEntries int
	maxBytes   int
	dir        string   // bound dir; "" => in-memory only
	entries    []string // cache of the on-disk list; reloaded on every mutation
}

// NewStore returns an empty, unbound PROJECT store (memory.md). Bind it to a
// project dir with Rebind (typically from an OnSession handler).
func NewStore() *Store {
	return &Store{name: fileName, header: fileHeader, maxEntries: MaxEntries, maxBytes: MaxMemoryBytes}
}

// NewUserStore returns an empty, unbound USER store (user.md). Bind it to the
// data-dir root (Host().DataDir) so it is shared across all projects.
func NewUserStore() *Store {
	return &Store{name: userFileName, header: userFileHeader, maxEntries: MaxEntries, maxBytes: userMaxBytes}
}

// Rebind points the store at a directory and loads its file (an absent file is
// not an error — the scope simply has no memory yet). An empty dir unbinds the
// store to in-memory mode. Binding to the already-bound dir is a no-op (so
// repeated session events are cheap and don't clobber an in-session write); use
// Reload to force a re-read of the same dir.
func (s *Store) Rebind(dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if dir == s.dir {
		return nil
	}
	s.dir = dir
	s.entries = nil
	if dir == "" {
		return nil
	}
	entries, err := s.load()
	if err != nil {
		return err
	}
	s.entries = entries
	return nil
}

// Reload re-reads the bound file from disk into the cache, picking up writes
// another terva session (or a hand-edit) made since this store last loaded.
// Unlike Rebind it does NOT skip when the dir is unchanged — that is the point.
// A no-op in in-memory mode. Lock-free: writes are atomic, so a concurrent
// writer is never observed half-applied.
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" {
		return nil
	}
	entries, err := s.load()
	if err != nil {
		return err
	}
	s.entries = entries
	return nil
}

// List returns a copy of the current entries in order.
func (s *Store) List() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.entries...)
}

// Add appends text as a new entry. The text is sanitized to one safe line and
// bounded; the add is rejected (with a model-readable error) if it would push
// the file past the scope's byte or count cap, evaluated against the freshly
// reloaded on-disk state so a concurrent session's entries count too.
func (s *Store) Add(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := extutil.CleanOneLine(text, MaxEntryLen)
	if t == "" {
		return fmt.Errorf("entry text is required")
	}
	return s.mutateLocked(func(cur []string) ([]string, error) {
		if m, exact := findSimilar(cur, t); m != "" {
			if exact {
				return nil, fmt.Errorf("already saved: %q", m)
			}
			return nil, fmt.Errorf("very similar to an existing entry: %q — use replace to update it, or rephrase if it's a distinct fact", m)
		}
		if len(cur) >= s.maxEntries {
			return nil, fmt.Errorf("memory is full (%d entries max); remove a stale entry first", s.maxEntries)
		}
		next := append(append([]string(nil), cur...), t)
		if n := len(serialize(s.header, next)); n > s.maxBytes {
			return nil, fmt.Errorf("memory would exceed its %d-byte budget (%d); remove a stale entry first", s.maxBytes, n)
		}
		return next, nil
	})
}

// Replace swaps the single entry containing match for text. It errors if no
// entry contains match, or if more than one does (ambiguous — pass a more
// specific substring). Resolved against the freshly reloaded on-disk state.
func (s *Store) Replace(match, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := extutil.CleanOneLine(text, MaxEntryLen)
	if t == "" {
		return fmt.Errorf("replacement text is required")
	}
	return s.mutateLocked(func(cur []string) ([]string, error) {
		idx, err := find(cur, match)
		if err != nil {
			return nil, err
		}
		next := append([]string(nil), cur...)
		next[idx] = t
		if n := len(serialize(s.header, next)); n > s.maxBytes {
			return nil, fmt.Errorf("memory would exceed its %d-byte budget (%d); shorten the entry or remove another", s.maxBytes, n)
		}
		return next, nil
	})
}

// Remove deletes the single entry containing match (same matching rules as
// Replace), resolved against the freshly reloaded on-disk state.
func (s *Store) Remove(match string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mutateLocked(func(cur []string) ([]string, error) {
		idx, err := find(cur, match)
		if err != nil {
			return nil, err
		}
		next := append([]string(nil), cur...)
		return append(next[:idx], next[idx+1:]...), nil
	})
}

// Clear removes all entries.
func (s *Store) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mutateLocked(func(cur []string) ([]string, error) {
		return nil, nil
	})
}

// mutateLocked applies fn to the CURRENT on-disk entries and persists the
// result. The caller must hold s.mu. For a bound store it takes a cross-process
// flock, reloads the file (so concurrent sessions merge instead of clobber —
// fn's caps and lookups run against the true on-disk state), writes atomically,
// then refreshes the cache. In-memory mode (no bound dir) skips the lock and
// disk and mutates the cache directly. On any fn error nothing is written.
func (s *Store) mutateLocked(fn func(cur []string) ([]string, error)) error {
	if s.dir == "" {
		next, err := fn(s.entries)
		if err != nil {
			return err
		}
		s.entries = next
		return nil
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	cur, err := s.load()
	if err != nil {
		return err
	}
	next, err := fn(cur)
	if err != nil {
		return err
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.entries = next
	return nil
}

// load reads and parses the bound file. A missing file is not an error (the
// scope simply has no memory yet) and yields a nil slice.
func (s *Store) load() ([]string, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, s.name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return parse(string(b)), nil
}

// save atomically writes entries to the bound file (temp + rename). The temp is
// removed if the rename fails, so a botched write never strands a *.tmp file.
func (s *Store) save(entries []string) error {
	data := serialize(s.header, entries)
	tmp := filepath.Join(s.dir, s.name+".tmp")
	if err := os.WriteFile(tmp, []byte(data), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, s.name)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// find returns the index of the unique entry containing match. match is required
// and compared as a plain (case-sensitive) substring.
func find(entries []string, match string) (int, error) {
	m := strings.TrimSpace(match)
	if m == "" {
		return -1, fmt.Errorf("match is required (a unique substring of the target entry)")
	}
	found := -1
	count := 0
	for i, e := range entries {
		if strings.Contains(e, m) {
			found = i
			count++
		}
	}
	switch {
	case count == 0:
		return -1, fmt.Errorf("no entry contains %q", m)
	case count > 1:
		return -1, fmt.Errorf("%q matches %d entries; use a more specific substring", m, count)
	}
	return found, nil
}

// serialize renders entries to the on-disk form for the given file header.
func serialize(header string, entries []string) string {
	var b strings.Builder
	b.WriteString(header)
	if len(entries) > 0 {
		b.WriteString("\n")
		for _, e := range entries {
			b.WriteString("- ")
			b.WriteString(e)
			b.WriteString("\n")
		}
	}
	return b.String()
}

// parse extracts entries from a memory file: every line beginning with "- " is
// one entry (sanitized again defensively); all other lines are ignored.
func parse(content string) []string {
	var out []string
	for _, line := range strings.Split(content, "\n") {
		if rest, ok := strings.CutPrefix(line, "- "); ok {
			e := extutil.CleanOneLine(rest, MaxEntryLen)
			if e != "" {
				out = append(out, e)
			}
		}
	}
	return out
}
