// Command terva-ext-memory is the terva memory extension: agent-curated,
// long-term memory in two scopes — PROJECT (per-repo) and USER (cross-project
// facts about the person). The model saves non-obvious facts with the `memory`
// tool (`scope` selects which); they are injected into the system prompt at
// session start as a frozen block (cache-preserving) and persist across
// sessions. The user manages them with /memory.
//
// Design note (why a frozen block): memory is injected once per session via
// RefreshContext, not rebuilt every turn. A mid-session write updates the file
// immediately (durable) but does NOT re-inject — so the provider prompt cache
// survives. The model still sees its own write because the tool returns the
// updated list inline. Re-injection happens at the next session boundary and
// after a compaction (which would otherwise summarize the write out of view).
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"terva-ext-memory/internal/memory"
	"terva-ext-memory/internal/version"

	"terva.sh/terva/packages/agent/ext"
)

func main() {
	// version.Version is pinned equal to extension.json's "version" by a test;
	// bump both together on release.
	e := ext.New("memory", version.Version)

	// Protocol 3: refresh_context (the frozen-snapshot injection) is a v3
	// feature, and per-project state rides session_start's project_id. A host
	// too old refuses to load with a clear message instead of silently never
	// injecting memory.
	e.RequireProtocol(3)

	// Standing curation policy, the pre-session value of the single static
	// block. Every RefreshContext re-renders this policy at the head of the
	// combined block (see app.injectBlock), so the policy is never lost when the
	// memory sections are swapped in. The tool description mirrors the essentials
	// so the tool is usable if context injection is disabled.
	e.ContributeContext(contextPolicy)

	a := newApp(e, memory.NewStore(), memory.NewUserStore())

	e.Command("memory", "view/manage this project's saved memory", a.handleCommand)
	// local-data authority: the tool reads and writes ONLY this extension's own
	// per-project data dir (memory.md), never the user's workspace, network, or
	// anything external. The host treats that as auto-allowable (like local-read),
	// so saving a fact needs no approval prompt and works in plan / read-only
	// modes. This is the honest classification — declaring ReadOnly() would lie
	// (the tool writes); local-data says "writes, but only my own state".
	e.Tool("memory", descMemory, schemaMemory(), a.handleMemory, ext.WithAuthority(ext.AuthorityLocalData))
	e.OnPanelKey(panelID, a.handleKey, a.handleClose)

	// Re-snapshot the active project's memory into the system prompt whenever
	// the session opens or changes (resume / fork / /new / /cd). Delivered in
	// interactive AND headless modes.
	e.OnSession(a.onSession)

	// Also re-snapshot after the host compacts the transcript. Compaction
	// summarizes away the tool-results that showed mid-session memory writes, so
	// the frozen session-start snapshot would otherwise leave the model unable to
	// see what it saved this session. Purely additive/opt-in: an older terva that
	// never emits the event just degrades to the session-boundary refresh above.
	e.OnCompaction(a.onCompaction)

	if err := e.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// contextPolicy is the standing curation heuristic the model sees (until a user
// opts out via disable_context_extensions). It heads the injected block, ahead
// of the user + project memory sections. Mirrors Hermes's MEMORY/USER split.
const contextPolicy = "You have a durable memory shown to you here at session start, in two " +
	"scopes. PROJECT memory: facts about this repo — conventions, gotchas, architecture " +
	"decisions, where things live. USER memory: cross-project facts about the person you " +
	"work with — their preferences, environment, and how they like to work. Curate both with " +
	"the memory tool (scope defaults to project; pass scope=user for facts about the user). " +
	"Save non-obvious, durable facts proactively after discovering something a future session " +
	"would otherwise re-learn; skip the trivial or obvious; keep entries to one or two lines; " +
	"remove stale ones. The tool returns the updated list so you see your change immediately; " +
	"this block refreshes at the next session and after a compaction."

// descMemory stays terse — the policy lives in contextPolicy — but keeps the
// essentials so the tool works with context injection disabled.
const descMemory = "Curate durable memory. scope: project (default; facts about this repo) or " +
	"user (cross-project facts about the person you work with). action: add (append `text` as a " +
	"new entry), replace (swap the entry containing `match` for `text`), remove (delete the entry " +
	"containing `match`). Save non-obvious, durable facts; keep entries terse. Returns the updated " +
	"memory for that scope."

func schemaMemory() json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"add", "replace", "remove"},
				"description": "add | replace | remove",
			},
			"scope": map[string]any{
				"type":        "string",
				"enum":        []string{"project", "user"},
				"description": "project (default) | user — which memory to curate",
			},
			"text": map[string]any{
				"type":        "string",
				"description": "the entry to add, or the new text for replace",
			},
			"match": map[string]any{
				"type":        "string",
				"description": "a unique substring identifying the entry to replace/remove",
			},
		},
		"required": []string{"action"},
	})
	return b
}
