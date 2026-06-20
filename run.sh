#!/usr/bin/env bash
# terva-ext-memory launcher.
#
# terva runs an extension by executing the manifest's `exec` verbatim — it never
# compiles Go. This wrapper builds the binary on first launch (and after any
# source change), then execs it, so `terva ext install <path|git-url>` works on
# any host with a Go toolchain, without committing a platform-specific binary.
#
# IMPORTANT: stdout is the protocol wire. Every byte of build chatter must go to
# stderr (terva captures it to $TERVA_HOME/logs/ext-memory.log); a stray
# stdout write corrupts the JSON stream.
set -euo pipefail
cd "$(dirname "$0")"

bin="./terva-ext-memory"

needs_build() {
	[ -x "$bin" ] || return 0
	if [ -n "$(find . -name '*.go' -newer "$bin" -print -quit 2>/dev/null)" ]; then
		return 0
	fi
	if [ go.mod -nt "$bin" ]; then
		return 0
	fi
	if [ -f go.sum ] && [ go.sum -nt "$bin" ]; then
		return 0
	fi
	return 1
}

if needs_build; then
	if ! command -v go >/dev/null 2>&1; then
		echo "[terva-ext-memory] Go toolchain not found on PATH; cannot build." >&2
		echo "[terva-ext-memory] Install Go 1.22+ (https://go.dev/dl/) and relaunch terva." >&2
		exit 1
	fi
	echo "[terva-ext-memory] building $bin (first launch or sources changed)…" >&2
	# -mod=vendor builds against the committed vendor/ tree: offline, no module
	# download, and the local-checkout replace is never consulted — so the
	# installed copy is self-contained and the first launch can't hang on a fetch.
	go build -mod=vendor -o "$bin" . >&2
	echo "[terva-ext-memory] build complete." >&2
fi

exec "$bin" "$@"
