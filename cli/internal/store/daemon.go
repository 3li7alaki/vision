// Daemon state that readers check without a round trip: whether the daemon is running (a
// lock it holds for its lifetime) and the daemon-wide pending count it last wrote.
package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

func daemonFile(name string) (string, error) {
	home, err := StateHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, name), nil
}

// An fcntl lock drops when its process exits or closes any descriptor of the file, and a
// process never sees its own lock through F_GETLK: https://man7.org/linux/man-pages/man2/fcntl.2.html
func LockDaemon() (*os.File, error) {
	path, err := daemonFile("daemon.lock")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		f.Close()
		return nil, errors.New("another vision daemon holds " + path)
	}
	return f, nil
}

func DaemonRunning() bool {
	path, err := daemonFile("daemon.lock")
	if err != nil {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_RDLCK, Whence: 0}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil {
		return false
	}
	return lk.Type != syscall.F_UNLCK
}

type pendingFile struct {
	Pending int `json:"pending"`
}

func WritePending(n int) error {
	path, err := daemonFile("pending.json")
	if err != nil {
		return err
	}
	if old, ok := ReadPending(); ok && old == n {
		return nil
	}
	b, err := json.Marshal(pendingFile{Pending: n})
	if err != nil {
		return err
	}
	tmp := path + ".tmp" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func ReadPending() (int, bool) {
	path, err := daemonFile("pending.json")
	if err != nil {
		return 0, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	var p pendingFile
	if json.Unmarshal(b, &p) != nil {
		return 0, false
	}
	return p.Pending, true
}
