package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAddListRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := NewStore()
	if err := s.Rebind(dir); err != nil {
		t.Fatalf("rebind: %v", err)
	}
	if err := s.Add("uses pnpm, not npm"); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := s.Add("the API gateway lives in services/edge"); err != nil {
		t.Fatalf("add: %v", err)
	}
	got := s.List()
	if len(got) != 2 || got[0] != "uses pnpm, not npm" {
		t.Fatalf("unexpected entries: %#v", got)
	}

	// Persisted: a fresh store bound to the same dir reloads the entries.
	s2 := NewStore()
	if err := s2.Rebind(dir); err != nil {
		t.Fatalf("rebind 2: %v", err)
	}
	if g := s2.List(); len(g) != 2 || g[1] != "the API gateway lives in services/edge" {
		t.Fatalf("reload mismatch: %#v", g)
	}
}

func TestAddSanitizesAndRejectsEmpty(t *testing.T) {
	s := NewStore()
	_ = s.Rebind(t.TempDir())
	if err := s.Add("  \n\t  "); err == nil {
		t.Fatal("expected error on empty/whitespace entry")
	}
	if err := s.Add("line one\nline two\twith\ttabs"); err != nil {
		t.Fatalf("add: %v", err)
	}
	if g := s.List(); len(g) != 1 || strings.ContainsAny(g[0], "\n\t") {
		t.Fatalf("entry not collapsed to one line: %#v", g)
	}
}

func TestReplace(t *testing.T) {
	s := NewStore()
	_ = s.Rebind(t.TempDir())
	_ = s.Add("db is postgres 14")
	_ = s.Add("cache is redis")

	if err := s.Replace("postgres", "db is postgres 16 (upgraded)"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if g := s.List(); g[0] != "db is postgres 16 (upgraded)" {
		t.Fatalf("replace did not take: %#v", g)
	}

	// No match.
	if err := s.Replace("mysql", "x"); err == nil {
		t.Fatal("expected error for non-matching replace")
	}
	// Ambiguous match.
	_ = s.Add("redis is also used for queues")
	if err := s.Replace("redis", "x"); err == nil {
		t.Fatal("expected ambiguity error when match hits multiple entries")
	}
}

func TestRemove(t *testing.T) {
	s := NewStore()
	_ = s.Rebind(t.TempDir())
	_ = s.Add("keep me")
	_ = s.Add("delete me")
	if err := s.Remove("delete"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if g := s.List(); len(g) != 1 || g[0] != "keep me" {
		t.Fatalf("remove wrong entry: %#v", g)
	}
	if err := s.Remove("nope"); err == nil {
		t.Fatal("expected error removing a missing entry")
	}
}

func TestCapEnforced(t *testing.T) {
	s := NewStore()
	_ = s.Rebind(t.TempDir())
	added := 0
	var lastErr error
	for i := 0; i < MaxEntries+5; i++ {
		// Distinct max-length entries so the near-duplicate guard doesn't trip
		// before the byte cap does.
		if err := s.Add(fmt.Sprintf("%0*d", MaxEntryLen, i)); err != nil {
			lastErr = err
			break
		}
		added++
	}
	if lastErr == nil {
		t.Fatal("expected the cap to trip before unbounded growth")
	}
	if n := len(serialize(fileHeader, s.List())); n > MaxMemoryBytes {
		t.Fatalf("serialized memory %d exceeds cap %d", n, MaxMemoryBytes)
	}
}

func TestAtomicWriteLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	s := NewStore()
	_ = s.Rebind(dir)
	if err := s.Add("hello"); err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, fileName+".tmp")); !os.IsNotExist(err) {
		t.Fatalf("temp file should not remain after atomic write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, fileName)); err != nil {
		t.Fatalf("memory.md not written: %v", err)
	}
}

func TestPerProjectIsolation(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	s := NewStore()
	_ = s.Rebind(a)
	_ = s.Add("project A fact")
	// Switch projects: entries must not bleed across.
	if err := s.Rebind(b); err != nil {
		t.Fatalf("rebind b: %v", err)
	}
	if g := s.List(); len(g) != 0 {
		t.Fatalf("project B should start empty, got %#v", g)
	}
	_ = s.Add("project B fact")
	// Back to A: original fact still there, B's fact absent.
	_ = s.Rebind(a)
	if g := s.List(); len(g) != 1 || g[0] != "project A fact" {
		t.Fatalf("project A memory not isolated: %#v", g)
	}
}

func TestNoProjectInMemoryOnly(t *testing.T) {
	s := NewStore()
	if err := s.Rebind(""); err != nil {
		t.Fatalf("rebind empty: %v", err)
	}
	if err := s.Add("ephemeral"); err != nil {
		t.Fatalf("add in-memory: %v", err)
	}
	if g := s.List(); len(g) != 1 {
		t.Fatalf("in-memory add failed: %#v", g)
	}
}

func TestUserStoreIsolatedAndCapped(t *testing.T) {
	dir := t.TempDir()
	u := NewUserStore()
	if err := u.Rebind(dir); err != nil {
		t.Fatalf("rebind user: %v", err)
	}
	if err := u.Add("prefers Go, terse comments"); err != nil {
		t.Fatalf("user add: %v", err)
	}
	// Persisted to user.md (not memory.md), and a project store on the same dir
	// sees nothing — different file.
	if _, err := os.Stat(filepath.Join(dir, userFileName)); err != nil {
		t.Fatalf("user.md not written: %v", err)
	}
	p := NewStore()
	_ = p.Rebind(dir)
	if g := p.List(); len(g) != 0 {
		t.Fatalf("project store should not see user entries: %#v", g)
	}
	// The user store has a smaller byte cap than project memory. Distinct
	// max-length entries so the byte cap (not the dup guard) is what trips.
	var lastErr error
	for i := 0; i < MaxEntries; i++ {
		if err := u.Add(fmt.Sprintf("%0*d", MaxEntryLen, i)); err != nil {
			lastErr = err
			break
		}
	}
	if lastErr == nil {
		t.Fatal("expected the user byte cap to trip before MaxEntries")
	}
	if n := len(serialize(userFileHeader, u.List())); n > userMaxBytes {
		t.Fatalf("serialized user memory %d exceeds cap %d", n, userMaxBytes)
	}
}

func TestClearPersists(t *testing.T) {
	dir := t.TempDir()
	s := NewStore()
	_ = s.Rebind(dir)
	_ = s.Add("a")
	_ = s.Add("b")
	if err := s.Clear(); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if g := s.List(); len(g) != 0 {
		t.Fatalf("expected empty after clear, got %#v", g)
	}
	// A fresh store bound to the same dir reloads empty.
	s2 := NewStore()
	_ = s2.Rebind(dir)
	if g := s2.List(); len(g) != 0 {
		t.Fatalf("clear not persisted: %#v", g)
	}
}

// TestConcurrentAddsAcrossStoresMerge is the regression test for the multi-process
// clobber: many goroutines spread across several Store instances bound to the
// SAME dir each add a unique fact. The cross-process flock + reload-on-mutate
// must serialize them so every fact survives — none lost to a last-writer-wins
// rewrite. (Run under -race, as `just test` does.)
func TestConcurrentAddsAcrossStoresMerge(t *testing.T) {
	dir := t.TempDir()
	const stores, perStore = 4, 5 // 20 adds total — under MaxEntries
	var wg sync.WaitGroup
	for s := 0; s < stores; s++ {
		st := NewStore()
		if err := st.Rebind(dir); err != nil {
			t.Fatalf("rebind store %d: %v", s, err)
		}
		for i := 0; i < perStore; i++ {
			wg.Add(1)
			go func(st *Store, fact string) {
				defer wg.Done()
				if err := st.Add(fact); err != nil {
					t.Errorf("add %q: %v", fact, err)
				}
			}(st, fmt.Sprintf("fact s%d-%d", s, i))
		}
	}
	wg.Wait()

	final := NewStore()
	if err := final.Rebind(dir); err != nil {
		t.Fatalf("rebind final: %v", err)
	}
	if got := final.List(); len(got) != stores*perStore {
		t.Fatalf("want %d merged entries, got %d: %#v", stores*perStore, len(got), got)
	}
}

// TestMutationReloadsCrossStoreState shows a single mutation reconciles against
// another store's earlier write instead of clobbering it, even though the second
// store's cache is stale (it loaded before the first store wrote).
func TestMutationReloadsCrossStoreState(t *testing.T) {
	dir := t.TempDir()
	a, b := NewStore(), NewStore()
	if err := a.Rebind(dir); err != nil {
		t.Fatalf("rebind a: %v", err)
	}
	if err := b.Rebind(dir); err != nil { // both load empty
		t.Fatalf("rebind b: %v", err)
	}
	if err := a.Add("from A"); err != nil {
		t.Fatalf("a add: %v", err)
	}
	// b's cache is still empty, but its next mutation must reload and keep A's entry.
	if err := b.Add("from B"); err != nil {
		t.Fatalf("b add: %v", err)
	}
	final := NewStore()
	_ = final.Rebind(dir)
	if got := final.List(); len(got) != 2 {
		t.Fatalf("want both entries after concurrent stores, got %#v", got)
	}
}

// TestReloadPicksUpExternalWrites confirms Reload re-reads disk for a store whose
// cache predates another store's write.
func TestReloadPicksUpExternalWrites(t *testing.T) {
	dir := t.TempDir()
	a, b := NewStore(), NewStore()
	_ = a.Rebind(dir)
	_ = b.Rebind(dir)
	if err := b.Add("written by B"); err != nil {
		t.Fatalf("b add: %v", err)
	}
	if g := a.List(); len(g) != 0 {
		t.Fatalf("A should still be stale-empty before Reload, got %#v", g)
	}
	if err := a.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if g := a.List(); len(g) != 1 || g[0] != "written by B" {
		t.Fatalf("Reload did not pick up B's write: %#v", g)
	}
}

// TestRemoveReloadsBeforeMatching shows a remove resolves its match against fresh
// on-disk state: an entry another store already deleted is reported gone, and the
// surviving entry is still removable.
func TestRemoveReloadsBeforeMatching(t *testing.T) {
	dir := t.TempDir()
	a := NewStore()
	_ = a.Rebind(dir)
	_ = a.Add("keep")
	_ = a.Add("doomed")

	b := NewStore()
	_ = b.Rebind(dir) // b loads [keep, doomed]

	if err := a.Remove("doomed"); err != nil { // a deletes it out from under b
		t.Fatalf("a remove: %v", err)
	}
	if err := b.Remove("doomed"); err == nil {
		t.Fatal("expected no-match: 'doomed' was removed before b's remove")
	}
	if err := b.Remove("keep"); err != nil {
		t.Fatalf("b remove keep: %v", err)
	}
	final := NewStore()
	_ = final.Rebind(dir)
	if g := final.List(); len(g) != 0 {
		t.Fatalf("want empty after both removed, got %#v", g)
	}
}
