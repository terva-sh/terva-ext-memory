// Package wire holds black-box wire/integration tests: they build the extension
// binary once (TestMain) and drive it over the real stdin/stdout protocol,
// exercising the SDK glue (main.go registration, onSession/onCompaction
// injection, the memory tool) that the pure internal/memory unit tests can't
// reach. It lives under internal/ so `just test` / `just ci` (which run
// ./internal/...) pick it up, and it imports nothing from package main — the
// contract under test is the wire.
package wire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/extproto"
)

// extBin is the extension binary built once by TestMain and shared by every
// test (empty under -short, where the tests skip).
var extBin string

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "memory-wire")
	if err != nil {
		fmt.Fprintln(os.Stderr, "wire: mkdir temp:", err)
		os.Exit(1)
	}
	root, err := filepath.Abs("../..") // go test runs in internal/wire; root is two up
	if err != nil {
		fmt.Fprintln(os.Stderr, "wire: abs root:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	extBin = filepath.Join(dir, "memory")
	// Mirror run.sh's `go build -mod=vendor` (vendored, offline) but exec the
	// binary directly, skipping the launcher's build-on-first-launch shell.
	build := exec.Command("go", "build", "-mod=vendor", "-o", extBin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "wire: build ext: %v\n%s", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// harness drives one extension subprocess: send() writes host→ext frames,
// drainUntil() reads ext→host frames until a given type, skipping the rest.
type harness struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan []byte
	stderr *bytes.Buffer
}

func start(t *testing.T) *harness {
	t.Helper()
	cmd := exec.Command(extBin)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var errbuf bytes.Buffer
	cmd.Stderr = &errbuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start ext: %v", err)
	}
	h := &harness{t: t, cmd: cmd, stdin: stdin, lines: make(chan []byte, 64), stderr: &errbuf}
	go func() {
		r := bufio.NewReader(stdout)
		for {
			line, tooLong, err := extproto.ReadFrame(r)
			if tooLong {
				continue
			}
			if err != nil {
				close(h.lines)
				return
			}
			h.lines <- append([]byte(nil), line...)
		}
	}()
	return h
}

func (h *harness) send(v any) {
	h.t.Helper()
	b, err := extproto.Encode(v)
	if err != nil {
		h.t.Fatalf("encode: %v", err)
	}
	if _, err := h.stdin.Write(b); err != nil {
		h.t.Fatalf("write frame: %v", err)
	}
}

// drainUntil returns the raw bytes of the next frame whose "type" == typ.
func (h *harness) drainUntil(typ string) []byte {
	h.t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-h.lines:
			if !ok {
				h.t.Fatalf("ext stream closed waiting for %q; stderr:\n%s", typ, h.stderr.String())
			}
			var f struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(line, &f); err == nil && f.Type == typ {
				return line
			}
		case <-deadline:
			h.t.Fatalf("timeout waiting for %q frame; stderr:\n%s", typ, h.stderr.String())
		}
	}
}

func (h *harness) stop() {
	_ = h.stdin.Close() // EOF on stdin → Run returns → process exits
	done := make(chan struct{})
	go func() { _ = h.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = h.cmd.Process.Kill()
	}
}

// handshake consumes the registration frames, sends hello_ack (so ProjectDataDir
// resolves under dataDir), starts a session for projectID, and consumes the
// session_start refresh_context — after it returns, the ext is ready for tool
// calls. hello_ack must precede session_start: the ext only learns DataDir when
// it processes the ack.
func (h *harness) handshake(t *testing.T, dataDir, projectID string) {
	h.handshakeWith(t, dataDir, projectID, nil)
}

// handshakeWith is handshake with an explicit hello_ack SupportedEvents list
// (the host's advertised events). nil omits it (an older, non-advertising host).
func (h *harness) handshakeWith(t *testing.T, dataDir, projectID string, supportedEvents []string) {
	t.Helper()
	h.drainUntil("ready")
	h.send(extproto.HelloAckFromHost{
		Type: "hello_ack", ProtocolVersion: 3, TervaVersion: "wiretest",
		Provider: "test", Model: "test", CWD: dataDir, DataDir: dataDir,
		SupportedEvents: supportedEvents,
	})
	h.send(extproto.EventFromHost{
		Type: "event", Event: "session_start",
		SessionID: "sess-1", ProjectID: projectID, CWD: dataDir,
	})
	h.drainUntil("refresh_context")
}

func toolCall(id, args string) extproto.ToolCallFromHost {
	return extproto.ToolCallFromHost{Type: "tool_call", ID: id, Name: "memory", Args: json.RawMessage(args)}
}

func (h *harness) toolResult(t *testing.T) extproto.ToolResultFromExt {
	t.Helper()
	var r extproto.ToolResultFromExt
	if err := json.Unmarshal(h.drainUntil("tool_result"), &r); err != nil {
		t.Fatalf("unmarshal tool_result: %v", err)
	}
	return r
}

func resultText(r extproto.ToolResultFromExt) string {
	var s string
	for _, c := range r.Content {
		s += c.Text
	}
	return s
}

// TestWireSessionInjectAndToolPersist drives the full happy path over the wire:
// session_start with a project id injects the project's memory via
// refresh_context, and a memory tool_call returns a tool_result AND merges a new
// entry into the durable, freshly-reloaded file — for both project and user scope.
func TestWireSessionInjectAndToolPersist(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns the extension binary; skipped under -short")
	}
	dataDir := t.TempDir()
	const projectID = "wiretest-proj"
	projDir := filepath.Join(dataDir, "projects", projectID) // ProjectDataDir layout
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}
	memPath := filepath.Join(projDir, "memory.md")
	// Pre-seed one entry so session_start has memory to inject.
	if err := os.WriteFile(memPath, []byte("# Project memory\n\n- seeded fact\n"), 0o644); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	h := start(t)
	defer h.stop()

	// Handshake by hand here (not the helper) so we can inspect the session_start
	// refresh_context and confirm it carries the seeded memory.
	h.drainUntil("ready")
	h.send(extproto.HelloAckFromHost{
		Type: "hello_ack", ProtocolVersion: 3, TervaVersion: "wiretest",
		Provider: "test", Model: "test", CWD: dataDir, DataDir: dataDir,
	})
	h.send(extproto.EventFromHost{
		Type: "event", Event: "session_start",
		SessionID: "sess-1", ProjectID: projectID, CWD: dataDir,
	})
	var refresh extproto.RefreshContextFromExt
	if err := json.Unmarshal(h.drainUntil("refresh_context"), &refresh); err != nil {
		t.Fatalf("unmarshal refresh_context: %v", err)
	}
	if !strings.Contains(refresh.Text, "seeded fact") {
		t.Fatalf("session_start did not inject seeded memory; refresh_context=%q", refresh.Text)
	}

	// Project add → tool_result, durable merge with the seed.
	h.send(toolCall("call-1", `{"action":"add","text":"added fact"}`))
	result := h.toolResult(t)
	if result.ID != "call-1" {
		t.Errorf("tool_result id = %q, want call-1", result.ID)
	}
	if result.IsError || !strings.Contains(resultText(result), "added fact") {
		t.Errorf("project add result: err=%v %q", result.IsError, resultText(result))
	}
	if b, _ := os.ReadFile(memPath); !strings.Contains(string(b), "seeded fact") || !strings.Contains(string(b), "added fact") {
		t.Fatalf("memory.md did not merge both entries:\n%s", b)
	}

	// A scope=user write lands in a separate user.md at the data-dir root and
	// does NOT leak into project memory.
	h.send(toolCall("call-2", `{"action":"add","scope":"user","text":"prefers Go"}`))
	userResult := h.toolResult(t)
	if userResult.IsError || !strings.Contains(resultText(userResult), "User memory") || !strings.Contains(resultText(userResult), "prefers Go") {
		t.Errorf("user add result: err=%v %q", userResult.IsError, resultText(userResult))
	}
	if ub, err := os.ReadFile(filepath.Join(dataDir, "user.md")); err != nil || !strings.Contains(string(ub), "prefers Go") {
		t.Fatalf("user.md missing entry (err=%v):\n%s", err, ub)
	}
	if pb, _ := os.ReadFile(memPath); strings.Contains(string(pb), "prefers Go") {
		t.Fatalf("user entry leaked into project memory.md:\n%s", pb)
	}
}

// TestWireReplaceAndRemove covers the replace and remove actions over the wire.
func TestWireReplaceAndRemove(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns the extension binary; skipped under -short")
	}
	dataDir := t.TempDir()
	const pid = "wt-replace"
	memPath := filepath.Join(dataDir, "projects", pid, "memory.md")

	h := start(t)
	defer h.stop()
	h.handshake(t, dataDir, pid)

	h.send(toolCall("c1", `{"action":"add","text":"db is postgres 14"}`))
	if r := h.toolResult(t); r.IsError {
		t.Fatalf("add errored: %s", resultText(r))
	}
	h.send(toolCall("c2", `{"action":"replace","match":"postgres","text":"db is postgres 16"}`))
	if r := h.toolResult(t); r.IsError || !strings.Contains(resultText(r), "postgres 16") {
		t.Fatalf("replace result: err=%v %q", r.IsError, resultText(r))
	}
	if b, _ := os.ReadFile(memPath); !strings.Contains(string(b), "postgres 16") || strings.Contains(string(b), "postgres 14") {
		t.Fatalf("replace not persisted:\n%s", b)
	}
	h.send(toolCall("c3", `{"action":"remove","match":"postgres 16"}`))
	if r := h.toolResult(t); r.IsError {
		t.Fatalf("remove errored: %s", resultText(r))
	}
	if b, _ := os.ReadFile(memPath); strings.Contains(string(b), "postgres") {
		t.Fatalf("entry not removed:\n%s", b)
	}
}

// TestWireCompactionReinjects proves OnCompaction re-injects the block carrying a
// mid-session write that the transcript summary would otherwise bury.
func TestWireCompactionReinjects(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns the extension binary; skipped under -short")
	}
	dataDir := t.TempDir()
	const pid = "wt-compact"

	h := start(t)
	defer h.stop()
	h.handshake(t, dataDir, pid) // empty memory → session_start block is policy-only

	// Save a fact mid-session. Cache-preserving: no re-inject happens here.
	h.send(toolCall("c1", `{"action":"add","text":"remember the compaction marker"}`))
	if r := h.toolResult(t); r.IsError {
		t.Fatalf("add errored: %s", resultText(r))
	}
	// Compaction must re-inject the block, now carrying the mid-session write.
	h.send(extproto.EventFromHost{Type: "event", Event: "transcript_compacted"})
	var rc extproto.RefreshContextFromExt
	if err := json.Unmarshal(h.drainUntil("refresh_context"), &rc); err != nil {
		t.Fatalf("unmarshal refresh_context: %v", err)
	}
	if !strings.Contains(rc.Text, "remember the compaction marker") {
		t.Fatalf("compaction did not re-inject the mid-session write:\n%s", rc.Text)
	}
}

// TestWireDuplicateRejected proves the near-duplicate guard surfaces over the
// wire as an is_error tool_result, with no second entry persisted.
func TestWireDuplicateRejected(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns the extension binary; skipped under -short")
	}
	dataDir := t.TempDir()
	const pid = "wt-dup"
	memPath := filepath.Join(dataDir, "projects", pid, "memory.md")

	h := start(t)
	defer h.stop()
	h.handshake(t, dataDir, pid)

	h.send(toolCall("c1", `{"action":"add","text":"uses pnpm, not npm"}`))
	if r := h.toolResult(t); r.IsError {
		t.Fatalf("first add errored: %s", resultText(r))
	}
	// Same fact (case + trailing punctuation) → rejected as a duplicate.
	h.send(toolCall("c2", `{"action":"add","text":"Uses pnpm, not npm."}`))
	if r := h.toolResult(t); !r.IsError {
		t.Fatalf("expected duplicate rejection, got: %s", resultText(r))
	}
	if b, _ := os.ReadFile(memPath); strings.Count(string(b), "pnpm") != 1 {
		t.Fatalf("duplicate persisted:\n%s", b)
	}
}

// TestWireCompactionSupportDiagnostic checks the SupportedEvents adoption: the
// ext logs a one-time degradation note only when the host advertises its events
// (hello_ack supported_events) but transcript_compacted isn't among them. An
// advertising host that DOES support it, and a non-advertising (unknown) host,
// stay quiet. The note goes to stderr; stop() waits, flushing it into h.stderr.
func TestWireCompactionSupportDiagnostic(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns the extension binary; skipped under -short")
	}
	const note = "session boundaries only"

	t.Run("advertised without compaction warns", func(t *testing.T) {
		h := start(t)
		defer h.stop()
		h.handshakeWith(t, t.TempDir(), "wt-cap1", []string{extproto.EventSessionStart})
		h.stop() // flush stderr
		if !strings.Contains(h.stderr.String(), note) {
			t.Fatalf("expected the compaction-degradation note; stderr:\n%s", h.stderr.String())
		}
	})

	t.Run("advertised with compaction is quiet", func(t *testing.T) {
		h := start(t)
		defer h.stop()
		h.handshakeWith(t, t.TempDir(), "wt-cap2", []string{extproto.EventSessionStart, extproto.EventTranscriptCompacted})
		h.stop()
		if strings.Contains(h.stderr.String(), note) {
			t.Fatalf("unexpected note when compaction IS supported; stderr:\n%s", h.stderr.String())
		}
	})

	t.Run("not advertised is quiet", func(t *testing.T) {
		h := start(t)
		defer h.stop()
		h.handshakeWith(t, t.TempDir(), "wt-cap3", nil) // unknown host
		h.stop()
		if strings.Contains(h.stderr.String(), note) {
			t.Fatalf("unexpected note on a non-advertising host; stderr:\n%s", h.stderr.String())
		}
	})
}
