package memory

import (
	"fmt"
	"strings"

	"terva-ext-memory/internal/extutil"
)

// blockMaxBytes bounds the injected block. The host's static context budget is
// 8 KiB; we stay under it with headroom. The per-scope file caps already keep
// the two sections small (project ~6 KiB, user ~1.5 KiB, minus headers), so this
// is a belt-and-suspenders clamp against the combined header + sections.
const blockMaxBytes = 8000

// RenderBlock is the single static block injected into the cached system prompt
// via RefreshContext at session start and after a compaction. It is ALWAYS
// non-empty: it leads with the standing curation policy (so the policy is never
// lost — RefreshContext replaces the whole block, including what ContributeContext
// set), then appends a User section and a Project section, each omitted when
// empty. The user section comes first: it is short and stable, so if the rare
// clamp ever fires it trims the longer project tail rather than the user facts.
func RenderBlock(policy string, user, project []string) string {
	var b strings.Builder
	b.WriteString(policy)
	writeSection(&b, "User memory (cross-project facts about the person you work with):", user)
	writeSection(&b, "Project memory (durable facts about this repo):", project)
	out := b.String()
	if len(out) > blockMaxBytes {
		out = strings.ToValidUTF8(out[:blockMaxBytes], "") + "\n…(truncated)"
	}
	return out
}

func writeSection(b *strings.Builder, header string, entries []string) {
	if len(entries) == 0 {
		return
	}
	b.WriteString("\n\n")
	b.WriteString(header)
	b.WriteString("\n")
	for _, e := range entries {
		b.WriteString("- ")
		b.WriteString(e)
		b.WriteString("\n")
	}
}

// RenderForTool is what a memory tool call returns inline, so the model sees the
// result of its own write within the session (without re-injecting, which would
// bust the prompt cache). label names the mutated scope ("Project memory" /
// "User memory").
func RenderForTool(label string, entries []string) string {
	if len(entries) == 0 {
		return label + " is empty."
	}
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = fmt.Sprintf("%2d. %s", i+1, e)
	}
	noun := "entries"
	if len(entries) == 1 {
		noun = "entry"
	}
	return fmt.Sprintf("%s (%d %s):\n%s", label, len(entries), noun, strings.Join(lines, "\n"))
}

// StatusGlance is the short TUI status-line segment (not model-facing): the
// per-scope counts, e.g. "memory 4 · user 2". Empty when both scopes are empty.
func StatusGlance(project, user []string) string {
	var parts []string
	if len(project) > 0 {
		parts = append(parts, fmt.Sprintf("memory %d", len(project)))
	}
	if len(user) > 0 {
		parts = append(parts, fmt.Sprintf("user %d", len(user)))
	}
	return strings.Join(parts, " · ")
}

// PanelLines renders the interactive /memory panel body as two sections (User
// then Project). The selection index sel spans the flat entry list user++project
// (user first), so a caret on row sel marks the matching entry; section headers
// and "(none)" placeholders are display-only and never selected.
func PanelLines(user, project []string, sel int) []string {
	var lines []string
	lines = append(lines, "  USER — cross-project")
	if len(user) == 0 {
		lines = append(lines, "    (none)")
	}
	for i, e := range user {
		lines = append(lines, panelRow(i == sel, i+1, e))
	}
	lines = append(lines, "")
	lines = append(lines, "  PROJECT — this repo")
	if len(project) == 0 {
		lines = append(lines, "    (none)")
	}
	for j, e := range project {
		lines = append(lines, panelRow(len(user)+j == sel, j+1, e))
	}
	return lines
}

func panelRow(selected bool, num int, e string) string {
	marker := "  "
	if selected {
		marker = "> "
	}
	return fmt.Sprintf("%s%2d. %s", marker, num, extutil.CleanOneLine(e, 116))
}

// PanelFooter is the static key-hint line. `c` clears the scope the cursor is in.
func PanelFooter() string {
	return "↑/↓ select · d delete · c clear scope · r refresh · esc close"
}
