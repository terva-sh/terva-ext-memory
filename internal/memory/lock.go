package memory

import (
	"os"
	"path/filepath"
	"syscall"
)

// lock takes an exclusive, advisory, cross-process lock keyed to the store's
// bound file (a sibling "<name>.lock") and returns a release func the caller
// defers. It mirrors the worktree extension's registry flock: hold LOCK_EX for
// the whole read-reconcile-write so two terva sessions sharing a file serialize
// instead of racing. flock is advisory and auto-released if the process dies, so
// a crash can't strand the lock. The lock file's contents are unused (the lock
// lives in the kernel), so it stays empty.
//
// POSIX only (darwin/linux) — the same assumption terva-git-worktree already
// bakes in; terva targets those platforms. The call blocks while another process
// (or, within this process, another goroutine that opened the lock) holds it.
func (s *Store) lock() (func(), error) {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, s.name+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
