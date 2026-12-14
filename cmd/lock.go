package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/MalteKiefer/ledgerline-cli/internal/config"
)

// acquireLock creates an exclusive <config>/<name>.lock holding the pid. A stale
// lock (pid no longer running) is reclaimed. release() removes it.
func acquireLock(name string) (func(), error) {
	path, err := lockFilePath(name)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	file := filepath.Base(path)
	f, err := root.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) && staleLock(root, file) {
		if err := root.Remove(file); err != nil {
			_ = root.Close()
			return nil, err
		}
		f, err = root.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	}
	if err != nil {
		_ = root.Close()
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("another instance holds %s (%s)", name, path)
		}
		return nil, err
	}
	release := func() { _ = root.Remove(file); _ = root.Close() }
	_, err = fmt.Fprintf(f, "%d\n", os.Getpid())
	if err = errors.Join(err, f.Close()); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// lockFilePath returns the path acquireLock(name) would use, for a best-effort
// existence check by callers that want to warn (not refuse) when a service
// instance already holds the lock.
func lockFilePath(name string) (string, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return "", errors.New("invalid lock name")
	}
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+".lock"), nil
}

// staleLock reports whether the pid in path is no longer alive.
func staleLock(root *os.Root, path string) bool {
	b, err := root.ReadFile(path)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(string(trimNL(b)))
	if err != nil || pid <= 0 {
		// A concurrent owner may still be writing its pid.
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	// signal 0 probes liveness on unix without actually signalling the process;
	// the brief's os.Signal(nil) draft does not compile/behave correctly here.
	err = p.Signal(syscall.Signal(0))
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}

func trimNL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}
