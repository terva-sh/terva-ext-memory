package memory

import "testing"

func TestAddRejectsExactDuplicate(t *testing.T) {
	s := NewStore()
	_ = s.Rebind(t.TempDir())
	if err := s.Add("uses pnpm, not npm"); err != nil {
		t.Fatalf("first add: %v", err)
	}
	// Same fact, different case + trailing punctuation → exact after normalize.
	if err := s.Add("Uses pnpm, not npm."); err == nil {
		t.Fatal("expected exact-duplicate rejection")
	}
	if g := s.List(); len(g) != 1 {
		t.Fatalf("duplicate should not have been added: %#v", g)
	}
}

func TestAddRejectsNearDuplicate(t *testing.T) {
	s := NewStore()
	_ = s.Rebind(t.TempDir())
	_ = s.Add("the database is postgres 14 in prod")
	// Drops one word — high token overlap, not exact.
	if err := s.Add("database is postgres 14 in prod"); err == nil {
		t.Fatal("expected near-duplicate rejection")
	}
	if g := s.List(); len(g) != 1 {
		t.Fatalf("near-duplicate should not have been added: %#v", g)
	}
}

func TestAddAllowsDistinct(t *testing.T) {
	s := NewStore()
	_ = s.Rebind(t.TempDir())
	if err := s.Add("uses pnpm, not npm"); err != nil {
		t.Fatalf("add: %v", err)
	}
	// Shares no meaningful vocabulary → must go through.
	if err := s.Add("the API gateway lives in services/edge"); err != nil {
		t.Fatalf("distinct add should succeed: %v", err)
	}
	if g := s.List(); len(g) != 2 {
		t.Fatalf("want 2 distinct entries, got %#v", g)
	}
}

func TestFindSimilar(t *testing.T) {
	entries := []string{"the database is postgres 14 in prod", "uses pnpm, not npm"}
	cases := []struct {
		text      string
		wantMatch bool
		wantExact bool
	}{
		{"Uses pnpm, not npm.", true, true},              // exact after normalize
		{"database is postgres 14 in prod", true, false}, // drops "the" → ~0.86 overlap
		{"deploys run on fridays", false, false},         // unrelated
		{"uses yarn, not npm", false, false},             // shared words but distinct (~0.6)
	}
	for _, c := range cases {
		m, exact := findSimilar(entries, c.text)
		if (m != "") != c.wantMatch {
			t.Errorf("findSimilar(%q) match=%q, wantMatch=%v", c.text, m, c.wantMatch)
			continue
		}
		if c.wantMatch && exact != c.wantExact {
			t.Errorf("findSimilar(%q) exact=%v, want %v", c.text, exact, c.wantExact)
		}
	}
}
