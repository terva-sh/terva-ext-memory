# terva-ext-memory

Agent-curated long-term memory for terva, in two scopes: **project** (per-repo)
and **user** (cross-project facts about the person). The model saves non-obvious
facts, decisions, and gotchas with the `memory` tool (`scope` selects which);
they are injected into the system prompt at session start and persist across
sessions. Managed by the user with `/memory`.

The terva analog of Hermes's `MEMORY.md` / `USER.md` split, but with the
cache-preserving **frozen-block** injection: memory is injected once per session
via `refresh_context`, not rebuilt every turn, so a mid-session write never busts
the provider prompt cache.

## How it works

- **`memory` tool** (`add` / `replace` / `remove`, with `scope: project` (default)
  `| user`) — the model curates each scope. A write updates the durable file
  immediately and returns the updated list inline (so the model sees its change),
  but does **not** re-inject the system-prompt block — that refreshes at the next
  session boundary (or after a compaction). This is the cache-preserving design.
- **`OnSession` → `RefreshContext`** — on every session open / resume / fork /
  `/new` / `/cd`, a single block is rendered and injected into the cached system
  prompt: the standing curation **policy**, then a **user** section, then a
  **project** section (each omitted when empty). The block always carries the
  policy, so it is never cleared out from under the model — even with no active
  project, user memory and the policy still inject.
- **`OnCompaction` → `RefreshContext`** — after the host compacts the transcript,
  the block is re-injected. Compaction summarizes away the tool-results that
  showed this session's memory writes, so without this the model would be left
  with only the stale session-start block. Additive and opt-in: an older terva
  that doesn't emit the event simply degrades to the session-boundary refresh —
  and when the host advertises its events (`hello_ack` `supported_events`) but
  `transcript_compacted` isn't among them, that degradation is logged to the
  extension log so it's diagnosable rather than silent.
- **`/memory`** — opens a panel with **User** and **Project** sections (↑/↓ select
  across both, `d` delete the selected entry, `c` clear the cursor's scope, `r`
  refresh, esc close). `/memory list`, `/memory clear`, and `/memory clear user`
  are non-panel fallbacks.

## Storage

Two markdown files, one fact per `- ` bullet, written atomically (temp + rename):

- **Project** — `<DataDir>/projects/<ProjectID>/memory.md`, keyed by the host's
  per-project dir. Capped at ~6 KiB.
- **User** — `<DataDir>/user.md`, shared across every project. Capped smaller
  (~1.5 KiB): user-level facts are few and short.

Both caps keep the **combined** injected block (policy + user + project) under
the host's 8 KiB static context budget with headroom; an `add`/`replace` that
would exceed a scope's cap is rejected with a model-readable error telling it to
remove a stale entry first. An `add` that exactly or near-duplicates an existing
entry (case/punctuation-insensitive, or high word-overlap) is likewise rejected
with the existing entry named — nudging the model to `replace` it or rephrase
rather than bloat the list.

Every mutation takes a cross-process advisory lock (`<file>.lock`) and
**reloads-reconciles-writes**: the on-disk file is the source of truth, the
in-memory list only a cache. So two terva sessions sharing a file **merge**
their edits instead of the last writer clobbering the other's whole delta. Reads
are lock-free (atomic writes mean a reader never sees a half-written file), and
session boundaries / compaction / the panel's `r` key reload from disk.

## Protocol

Requires terva **protocol 3** (`RequireProtocol(3)`) for `refresh_context`; a
pre-v3 host refuses to load it with a clear message. Pinned to and vendored
against **`terva.sh/terva v0.108.1`**, which ships the SDK surface the extension
relies on:

- `refresh_context` — the frozen-block injection;
- the **`local-data`** tool authority — the `memory` tool's data-dir writes
  auto-allow without an approval prompt and stay usable in plan / read-only modes
  (the honest classification for a tool that writes only its own state, which
  `ReadOnly()` can't give a writer);
- **`OnCompaction`** (`transcript_compacted`) — re-inject after a compaction;
- **`supported_events`** discovery (`Host().Emits`) — log when a host can't emit
  `transcript_compacted` instead of degrading silently.

`run.sh` builds with `-mod=vendor`, so the binary builds offline from the
committed `vendor/` tree — no module download, no network.

## Build / test / install

```sh
just test          # unit tests (pure store logic; no terva needed)
just lint          # go vet + gofmt check
just build         # build ./terva-ext-memory (the run.sh exec target)
just try DIR=.     # load into a one-off terva session for manual testing
just install       # build + install into terva's extensions dir
```

`run.sh` builds the binary on first launch (and after source changes), so
`terva ext install <path|git-url>` works on any host with a Go toolchain — no
committed binary. **stdout is the protocol wire**; all build/diagnostic output
goes to stderr (captured to `$TERVA_HOME/logs/ext-memory.log`).

Because `memory` writes per-project state and runs under the host's trust gate,
install it at **user level** for normal use (a project-local `.terva/` extension
doesn't load in an untrusted cwd).

## Layout

```
main.go                  # registration: tool, /memory command, OnSession, RequireProtocol(3)
app.go                   # thin SDK glue: tool/command/panel handlers, the snapshot refresh
internal/memory/         # pure store + render (load/save/add/replace/remove/cap, fully unit-tested)
internal/extutil/        # one-line sanitization (shared helper from the template)
internal/version/        # Version, pinned == extension.json by a test
```
