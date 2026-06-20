# terva extension patterns

The reasoning behind this template, distilled from building `terva-tasks`. Read
this before you delete things.

## Structure: pure logic + thin glue

Split the code so the domain logic is unit-testable **without** starting the
extension:

- `internal/<feature>/` — the model, persistence, rendering, invariants. Stdlib
  only (plus `extutil`). This is where the tests live and where the real work is.
- `app.go` — thin SDK glue: parse tool args → call the store → push surfaces →
  return an `ext.ToolResult`. Validated end-to-end with a manual wire test or the
  SDK's `io.Pipe` harness, but it should hold almost no logic.
- `main.go` — registration only.

`just test` runs `./internal/...` and needs neither terva nor a network.

## The launcher (run.sh)

terva runs an extension by executing the manifest's `exec` verbatim; it never
compiles Go. `run.sh` bridges that: build the binary on first launch (and after
source changes), then `exec` it. This makes `terva ext install <path|git-url>`
work anywhere with a Go toolchain, with **no committed binary**.

- **stdout is the wire.** All build chatter must go to **stderr** or you corrupt
  the JSON protocol stream.
- `just install` copies the freshly-built binary into the install dir, because
  `terva ext install` is git-aware and skips the (git-ignored) binary.

## Dependency: pin for release, replace for dev

`go.mod` **pins** a released `terva.sh/terva` by default, so the template builds
for anyone. To develop against a local terva checkout (unreleased SDK features),
add a `replace` and drop it before releasing (`just release-overlay` does both).
A binary doesn't care about `go.mod` at runtime, but `run.sh`/`go run` do — so an
installed copy must resolve the dependency, which the pin (not a local replace)
guarantees.

## RequireProtocol — fail cleanly on old hosts

`e.RequireProtocol(2)` declares a floor. A host that's too old (upstream zot or a
pre-v2 terva) refuses to load the extension with a clear message instead of
running it against a wire it half-speaks. Use it whenever you depend on a
protocol-version feature (session identity, context cards — both protocol 2).

Conversely, **don't** raise the floor for a feature you only *optionally* use.
The default posture is **optimistic adoption** — speak the newest revision you
implement, presence-gate the niceties, and degrade on older hosts — reserving
`RequireProtocol` for a genuine correctness floor (this template needs it because
context cards + session identity are protocol-2-only; a tools-only extension
would not). See the *Protocol version negotiation* section of terva's
`write-terva-extension` skill.

## Session identity → per-session state

`session_start` carries `session_id` / `session_path` / `session_title` (and, on
terva v0.105.2+, `cwd` / `project_id`), fires **after** the session opens and
**again on every change** (resume / fork / `/new` / `/cd`), and (as of terva
v0.105.1) is delivered in **headless modes too** (`-p`, `--json`, swarm). RPC is
sessionless (empty id). The struct-shaped `Session` means new fields land on
`s.…` without breaking your handler signature.

```go
e.OnSession(func(s ext.Session) { store.Rebind(s.ID) }) // "" => no session
```

Key your file `<prefix>-<id>.json` (see the data dir below for *where*). The
store's `Rebind` is **transactional** (load into locals, commit on a clean read)
so a corrupt file can't leak the prior session's data; a corrupt file is moved
aside and the session starts empty. On an empty id, stay **in memory** — never
write `<prefix>-.json`.

## The data dir & migration (DataFS)

terva splits an extension's **writable** data dir (`$TERVA_HOME/ext-data/<name>/`,
`Host().DataDir`) from its **read-only** install dir (`Host().ExtensionDir`, your
code + shipped defaults). Don't write under the install dir, and don't build a
path from `Host().DataDir` with raw `os.WriteFile` — inject **`Host().DataFS()`**
instead:

```go
e.OnSession(func(s ext.Session) {
    store.SetFS(e.Host().DataFS()) // stable across sessions; idempotent
    store.Rebind(s.ID)
})
```

`DataFS` is a read-through view: reads prefer `DataDir` and **fall through** to the
install dir; writes always land in `DataDir` (copy-on-write). Two payoffs for free:
ship default assets/config in the install dir and let the user override them in
`DataDir`; and — because the install dir was the *old* `DataDir` before terva split
it — **state written by an earlier build migrates forward** (read falls through to
the old copy, the next write rewrites it into the new dir). Nothing is stranded, no
flag day.

To keep the store SDK-independent, depend on a tiny `FileStore` interface
(`ReadFile` / `WriteFile` / `Path`) that `ext.DataFS` satisfies as-is; inject a
`DirFS` (single directory) in tests. See `internal/extutil/fsstore.go`. Two
subtleties the example handles: migrate a loaded file **lazily** (on its first
mutation, not eagerly on bind), and quarantine-on-corrupt can only rename a file
in the writable layer — a corrupt *legacy* file in the read-only layer is instead
shadowed by the next save. For **per-project** (not per-session) state, use
`Host().ProjectDataDir()` (`DataDir/projects/<project_id>`) off a fresh `Host()`
inside `OnSession` — note `DataFS` fall-through does **not** span it, so do a
one-time legacy sweep if you migrate an old session-keyed layout to it.

## Context surface (the big one)

The host owns wrapping, bounds, ordering, cadence, and cache placement; you supply
content. Gate on `RequireProtocol(2)`.

- `ContributeContext(text)` — **static** standing policy, folded into the *cached*
  system prompt. Put your when/when-not and invariants here. Then **shrink the
  tool descriptions** — but keep a minimal restatement in them, because a user or
  project can opt out with `disable_context_extensions` (which suppresses your
  context but keeps your tools).
- `PushContextCard(Card{...})` — **live** state injected each turn at the
  cache-free tail (never in the transcript, so compaction can't eat it, and it
  survives `/clear`). Call it on every mutation. Keep it compact — it costs tokens
  every turn — and bounded (host cap: ~4 KiB/card). `ClearContextCard` when empty.
- `Card{Blocking:true}` while "open work" remains — the host nudges the model to
  review before declaring the turn done. (Exclude "intentionally parked" states,
  or you'll nag honest stops.)
- `SetStatus(id, text)` — a short TUI status segment (not model-facing); empty
  clears it.

This is what makes an extension feel native: the model sees your state and policy
without calling a tool, and recovers after `/clear` automatically.

## Tools

Tool **descriptions** are model-facing — carry the essential usage policy there
(the full version lives in `ContributeContext`). Generate IDs yourself; never
accept a model-supplied ID. Enforce invariants (e.g. "exactly one active") in the
store and **state them in the result text** so the model sees what changed.

**Approval gating — `ext.ReadOnly()`.** Pass `ext.ReadOnly()` as a trailing
option to a tool that only *inspects* (a lister, a search, a status query) so the
host admits it without a prompt in read-only / workspace approval modes. It's the
MCP read-only hint — a promise about behavior. **Don't** declare it on a tool
that mutates the workspace or reaches the network; those should prompt, and
omitting the option (the default) is the safe choice — the example's `note_add`
writes per-session state, so it carries no `ReadOnly()`.

The host also has a finer *authority* taxonomy, now wrapped as
`ext.WithAuthority(class)` (it supersedes `ReadOnly()`; when both are set,
authority wins): `local-read`, `local-data` (reads/writes ONLY the extension's own
`$TERVA_HOME/ext-data/<name>` dir — auto-allowed like `local-read`, no prompt),
`workspace-mutation`, `process-execution`, `network-read`, `external-mutation`.
Reach for `local-data` on a tool that persists the extension's *own* state (a
memory / notes / board) — it's the honest, prompt-free classification that
`ReadOnly()` can't give a writer. A tool touching the workspace or network
declares the matching class (or omits the hint) and prompts.

## Hardening (cheap, do it up front)

- **Sanitize every model/host/user display field** with `extutil.CleanOneLine` —
  newlines/ANSI/control chars otherwise inject fake lines into tool output and the
  panel. Apply at ingress (so stored data is clean) and defensively at render.
- **Traversal-safe session filenames** (`extutil.SessionFileName`) — never build a
  path from a raw wire string.
- **Caps** on field length, batch size, and item count — bound persisted state and
  per-turn context.
- **Oversized inbound frames**: the host caps a tool-call's args (~1 MiB) and
  returns a normal `is_error` rather than a frame that would kill you; per-frame
  max is 4 MiB both directions and oversized frames are skipped, not fatal. You
  still bound your own output.
- **Declare read-only tools** with `ext.ReadOnly()` (see Tools) so inspect-only
  tools aren't prompted in read-only / workspace modes. For a tool that writes
  only the extension's own data dir, declare `ext.WithAuthority(ext.AuthorityLocalData)`
  instead — auto-allowed without a prompt, the honest label a writer can't get
  from `ReadOnly()`. Workspace/network tools declare the matching class (or omit
  the hint) and prompt — the safe default.

## Panel

`OpenPanel` / `RenderPanel` / `ClosePanel` + `OnPanelKey` (keys: up/down/enter/esc/
backspace/`rune`). It's optional UI; the model never sees it. Update it from the
same `refresh()` that pushes the context card, but only when it's open.

## Release

See [release-process.md](release-process.md) — the key trap: once `main` is
public, re-cut each release as a *child* of the published HEAD; don't `--amend`.
