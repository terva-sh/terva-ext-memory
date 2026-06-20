package main

import (
	"encoding/json"
	"strings"
	"sync"

	"terva-ext-memory/internal/memory"

	"terva.sh/terva/packages/agent/ext"
	"terva.sh/terva/packages/agent/extproto"
)

const (
	panelID  = "memory-panel"
	statusID = "memory"
)

// app is the thin SDK glue over the pure memory stores: the memory tool, the
// /memory command + panel, and the re-snapshot on session change / compaction.
// It holds two stores — project (memory.md, per-project) and user (user.md,
// cross-project) — that the tool's `scope` selects between and the injected
// block renders together.
type app struct {
	e         *ext.Extension
	store     *memory.Store // project scope (per-project memory.md)
	userStore *memory.Store // user scope (cross-project user.md)

	mu        sync.Mutex
	panelOpen bool
	sel       int // selected panel row, over the flat user++project list

	compactionWarn sync.Once // one-time "host can't refresh after compaction" log
}

func newApp(e *ext.Extension, store, userStore *memory.Store) *app {
	return &app{e: e, store: store, userStore: userStore}
}

type memoryArgs struct {
	Action string `json:"action"`
	Scope  string `json:"scope"`
	Text   string `json:"text"`
	Match  string `json:"match"`
}

// handleMemory backs the memory tool. It mutates the durable file but does NOT
// re-inject the system-prompt block (that would bust the prompt cache); the
// model sees its change via the returned list instead. The block refreshes at
// the next session boundary or compaction. `scope` selects project (default) or
// user memory.
func (a *app) handleMemory(raw json.RawMessage) ext.ToolResult {
	var in memoryArgs
	if err := json.Unmarshal(raw, &in); err != nil {
		return ext.TextErrorResult("invalid args: " + err.Error())
	}
	store, label := a.store, "Project memory"
	switch strings.ToLower(strings.TrimSpace(in.Scope)) {
	case "", "project":
	case "user":
		store, label = a.userStore, "User memory"
	default:
		return ext.TextErrorResult("scope must be 'project' or 'user'")
	}
	var err error
	switch strings.ToLower(strings.TrimSpace(in.Action)) {
	case "add":
		err = store.Add(in.Text)
	case "replace":
		err = store.Replace(in.Match, in.Text)
	case "remove":
		err = store.Remove(in.Match)
	default:
		return ext.TextErrorResult("action must be one of: add, replace, remove")
	}
	if err != nil {
		return ext.TextErrorResult(err.Error())
	}
	a.refresh()
	return ext.TextResult(memory.RenderForTool(label, store.List()))
}

// handleCommand backs /memory. No args opens the panel; the rest are non-panel
// fallbacks (useful in headless/over-SSH use).
func (a *app) handleCommand(args string) ext.Response {
	switch strings.ToLower(strings.TrimSpace(args)) {
	case "":
		a.mu.Lock()
		a.panelOpen = true
		a.sel = 0
		a.mu.Unlock()
		user, project := a.userStore.List(), a.store.List()
		return ext.OpenPanel(panelID, "Memory", memory.PanelLines(user, project, a.selClamped(len(user)+len(project))), memory.PanelFooter())
	case "list":
		project := memory.RenderForTool("Project memory", a.store.List())
		user := memory.RenderForTool("User memory", a.userStore.List())
		return ext.Display(user + "\n\n" + project)
	case "clear":
		if err := a.store.Clear(); err != nil {
			return ext.Errorf("clear failed: %v", err)
		}
		a.refresh()
		return ext.Display("Project memory cleared.")
	case "clear user":
		if err := a.userStore.Clear(); err != nil {
			return ext.Errorf("clear failed: %v", err)
		}
		a.refresh()
		return ext.Display("User memory cleared.")
	default:
		return ext.Display("usage: /memory [list|clear|clear user] — no args opens the panel")
	}
}

// refresh updates the TUI status segment and, when open, the panel. It does NOT
// touch the model-facing context: that is the frozen block, refreshed only on
// session change / compaction — never per mutation.
func (a *app) refresh() {
	project := a.store.List()
	user := a.userStore.List()
	a.e.SetStatus(statusID, memory.StatusGlance(project, user))

	a.mu.Lock()
	open := a.panelOpen
	a.sel = a.selClampedLocked(len(user) + len(project))
	sel := a.sel
	a.mu.Unlock()
	if open {
		a.e.RenderPanel(panelID, "Memory", memory.PanelLines(user, project, sel), memory.PanelFooter())
	}
}

func (a *app) handleKey(key, text string) {
	user, project := a.userStore.List(), a.store.List()
	n := len(user) + len(project)
	a.mu.Lock()
	switch {
	case key == "up":
		a.sel--
	case key == "down":
		a.sel++
	case (key == "rune" && strings.EqualFold(text, "d")) || key == "backspace":
		a.mu.Unlock()
		a.deleteAt(a.selClamped(n))
		a.refresh()
		return
	case key == "rune" && strings.EqualFold(text, "c"):
		a.mu.Unlock()
		a.clearScopeAt(a.selClamped(n))
		a.refresh()
		return
	case key == "rune" && strings.EqualFold(text, "r"):
		a.mu.Unlock()
		// True refresh: pull writes another session (or a hand-edit) made to
		// either file since we last loaded, then redraw.
		if err := a.userStore.Reload(); err != nil {
			a.e.Logf("panel reload user: %v", err)
		}
		if err := a.store.Reload(); err != nil {
			a.e.Logf("panel reload project: %v", err)
		}
		a.refresh()
		return
	}
	a.sel = a.selClampedLocked(n)
	a.mu.Unlock()
	a.refresh()
}

// deleteAt removes the entry at flat index idx (user rows first, then project)
// from its own scope, matching its exact text (the store matches by substring,
// so the full entry is an unambiguous match). It re-reads both lists so the
// mapping reflects current state.
func (a *app) deleteAt(idx int) {
	user, project := a.userStore.List(), a.store.List()
	if idx < 0 || idx >= len(user)+len(project) {
		return
	}
	if idx < len(user) {
		if err := a.userStore.Remove(user[idx]); err != nil {
			a.e.Logf("panel delete user: %v", err)
		}
		return
	}
	if err := a.store.Remove(project[idx-len(user)]); err != nil {
		a.e.Logf("panel delete project: %v", err)
	}
}

// clearScopeAt clears the scope the selection (flat index idx) currently sits in:
// the user store if idx lands in the user section, else the project store.
func (a *app) clearScopeAt(idx int) {
	if idx < len(a.userStore.List()) {
		if err := a.userStore.Clear(); err != nil {
			a.e.Logf("panel clear user: %v", err)
		}
		return
	}
	if err := a.store.Clear(); err != nil {
		a.e.Logf("panel clear project: %v", err)
	}
}

func (a *app) handleClose() {
	a.mu.Lock()
	a.panelOpen = false
	a.mu.Unlock()
}

func (a *app) selClamped(n int) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.selClampedLocked(n)
}

func (a *app) selClampedLocked(n int) int {
	if n == 0 {
		return 0
	}
	if a.sel < 0 {
		return 0
	}
	if a.sel >= n {
		return n - 1
	}
	return a.sel
}

// onSession re-keys the stores and re-injects the combined block. User memory is
// cross-project (bound to the data-dir root); project memory is keyed to the
// active project. No active project (empty ProjectID) drops project memory but
// still injects the policy + user memory — the block is never cleared, so the
// curation policy is never lost.
func (a *app) onSession(s ext.Session) {
	h := a.e.Host()
	a.compactionWarn.Do(func() {
		// SupportedEvents is the host's advertised event list (from hello_ack).
		// Empty means an older host that doesn't advertise — unknown, so stay
		// quiet and rely on the optimistic OnCompaction subscription. Only warn
		// when the host DOES advertise its events and transcript_compacted isn't
		// among them: then OnCompaction never fires and memory refreshes at
		// session boundaries only (not after a compaction).
		if len(h.SupportedEvents) > 0 && !h.Emits(extproto.EventTranscriptCompacted) {
			a.e.Logf("host does not emit %q; memory refreshes at session boundaries only, not after compaction", extproto.EventTranscriptCompacted)
		}
	})
	if h.DataDir != "" {
		if err := a.userStore.Rebind(h.DataDir); err != nil {
			a.e.Logf("rebind user store: %v", err)
		}
		if err := a.userStore.Reload(); err != nil {
			a.e.Logf("reload user store: %v", err)
		}
	}

	if s.ProjectID == "" {
		_ = a.store.Rebind("")
		a.injectBlock()
		a.refresh()
		return
	}
	dir, err := h.ProjectDataDir()
	if err != nil {
		// Can't resolve this project's data dir. Unbind project memory rather
		// than leave the store pointed at the previous project (a later write
		// would otherwise land there); the policy + user memory still inject.
		a.e.Logf("project data dir: %v", err)
		_ = a.store.Rebind("")
		a.injectBlock()
		a.refresh()
		return
	}
	if err := a.store.Rebind(dir); err != nil {
		a.e.Logf("rebind project %q: %v", s.ProjectID, err)
	}
	// A session boundary is a refresh point: pull any writes another session
	// (or a hand-edit) made since we last loaded, so the re-injected block
	// starts current. Rebind already loads on a dir change; Reload covers the
	// same-dir case (resume / fork) it skips.
	if err := a.store.Reload(); err != nil {
		a.e.Logf("reload project %q: %v", s.ProjectID, err)
	}
	a.injectBlock()
	a.refresh()
}

// onCompaction re-injects the combined block after the host compacts the
// transcript. Compaction summarizes away the tool-results that showed this
// session's memory writes, so without this the model would be left with only the
// stale session-start block. We accept the one re-cache of the (small)
// system-prompt prefix here — the same deal as the session-boundary refresh, at
// a second natural trigger — and otherwise keep the cache-preserving design (no
// refresh per write or per turn). Reload both first to also fold in other
// sessions' writes. Runs on the SDK read goroutine; Reload is lock-free and
// RefreshContext is a fire-and-forget frame, so this is quick (mirrors onSession).
func (a *app) onCompaction(ext.Compaction) {
	if err := a.userStore.Reload(); err != nil {
		a.e.Logf("compaction reload user: %v", err)
	}
	if err := a.store.Reload(); err != nil {
		a.e.Logf("compaction reload project: %v", err)
	}
	a.injectBlock()
	a.refresh()
}

// injectBlock renders the standing policy + user memory + project memory into
// the single static block and swaps it in via RefreshContext.
func (a *app) injectBlock() {
	a.e.RefreshContext(memory.RenderBlock(contextPolicy, a.userStore.List(), a.store.List()))
}
