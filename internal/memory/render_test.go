package memory

import (
	"strings"
	"testing"
)

func TestRenderBlockNeverDropsPolicy(t *testing.T) {
	// Empty memory must still carry the policy — the block is never "", so the
	// curation policy can't be lost when RefreshContext swaps it in.
	got := RenderBlock("POLICY", nil, nil)
	if got != "POLICY" {
		t.Fatalf("empty block should be just the policy, got %q", got)
	}
}

func TestRenderBlockSections(t *testing.T) {
	got := RenderBlock("POLICY", []string{"u1"}, []string{"p1", "p2"})
	for _, want := range []string{"POLICY", "User memory", "- u1", "Project memory", "- p1", "- p2"} {
		if !strings.Contains(got, want) {
			t.Errorf("block missing %q:\n%s", want, got)
		}
	}
	// A scope with no entries omits its header.
	noUser := RenderBlock("POLICY", nil, []string{"p1"})
	if strings.Contains(noUser, "User memory") {
		t.Errorf("empty user section should be omitted:\n%s", noUser)
	}
}

func TestRenderBlockClamps(t *testing.T) {
	huge := make([]string, 0, 400)
	for i := 0; i < 400; i++ {
		huge = append(huge, strings.Repeat("x", 60))
	}
	if n := len(RenderBlock("POLICY", nil, huge)); n > blockMaxBytes+len("\n…(truncated)") {
		t.Fatalf("block not clamped: %d bytes", n)
	}
}

func TestStatusGlance(t *testing.T) {
	cases := []struct {
		project, user []string
		want          string
	}{
		{nil, nil, ""},
		{[]string{"a"}, nil, "memory 1"},
		{nil, []string{"a", "b"}, "user 2"},
		{[]string{"a", "b"}, []string{"c"}, "memory 2 · user 1"},
	}
	for _, c := range cases {
		if got := StatusGlance(c.project, c.user); got != c.want {
			t.Errorf("StatusGlance(%v,%v)=%q want %q", c.project, c.user, got, c.want)
		}
	}
}

func TestPanelLinesSelectionSpansBothScopes(t *testing.T) {
	user := []string{"u1"}
	project := []string{"p1", "p2"}
	// Flat index 0 = u1, 1 = p1, 2 = p2. Caret on index 2 (p2).
	lines := PanelLines(user, project, 2)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "USER") || !strings.Contains(joined, "PROJECT") {
		t.Fatalf("missing section headers:\n%s", joined)
	}
	var caretLine string
	for _, l := range lines {
		if strings.HasPrefix(l, "> ") {
			caretLine = l
		}
	}
	if !strings.Contains(caretLine, "p2") {
		t.Errorf("caret should be on p2 (flat index 2), got %q", caretLine)
	}
}

func TestPanelLinesEmpty(t *testing.T) {
	lines := PanelLines(nil, nil, 0)
	joined := strings.Join(lines, "\n")
	if strings.Count(joined, "(none)") != 2 {
		t.Fatalf("expected both scopes to show (none):\n%s", joined)
	}
	if PanelFooter() == "" {
		t.Error("PanelFooter should not be empty")
	}
}

func TestRenderForTool(t *testing.T) {
	if got := RenderForTool("User memory", nil); got != "User memory is empty." {
		t.Errorf("empty: %q", got)
	}
	got := RenderForTool("Project memory", []string{"x", "y"})
	for _, want := range []string{"Project memory", "2 entries", " 1. x", " 2. y"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if one := RenderForTool("Project memory", []string{"only"}); !strings.Contains(one, "1 entry") {
		t.Errorf("singular noun: %q", one)
	}
}
