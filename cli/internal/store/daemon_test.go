package store

import (
	"bufio"
	"os"
	"os/exec"
	"testing"
)

// Runs only as the child that holds the lock: F_GETLK never reports the caller's own lock,
// https://man7.org/linux/man-pages/man2/fcntl.2.html
func TestHelperHoldDaemonLock(t *testing.T) {
	if os.Getenv("VISION_HOLD_LOCK") != "1" {
		t.Skip("helper process only")
	}
	if _, err := LockDaemon(); err != nil {
		os.Exit(2)
	}
	os.Stdout.WriteString("locked\n")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	os.Exit(0)
}

func holdLock(t *testing.T) func() {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldDaemonLock$")
	cmd.Env = append(os.Environ(), "VISION_HOLD_LOCK=1")
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("helper never locked: %q %v", line, err)
	}
	return func() { stdin.Close(); _ = cmd.Wait() }
}

func TestDaemonLockIsSeenFromOutsideAndDiesWithItsHolder(t *testing.T) {
	t.Setenv("VISION_STATE_HOME", t.TempDir())
	if DaemonRunning() {
		t.Fatal("running with no lock file")
	}
	release := holdLock(t)
	if !DaemonRunning() {
		t.Fatal("lock held by another process not seen")
	}
	if _, err := LockDaemon(); err == nil {
		t.Fatal("a second daemon took a held lock")
	}
	release()
	if DaemonRunning() {
		t.Fatal("lock outlived the process that held it")
	}
}

func TestWritePendingSkipsAnUnchangedCount(t *testing.T) {
	t.Setenv("VISION_STATE_HOME", t.TempDir())
	if _, ok := ReadPending(); ok {
		t.Fatal("a count before any was written")
	}
	if err := WritePending(3); err != nil {
		t.Fatal(err)
	}
	path, _ := daemonFile("pending.json")
	before, _ := os.Stat(path)
	if err := WritePending(3); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if !os.SameFile(before, after) {
		t.Fatal("an unchanged count rewrote the file")
	}
	if err := WritePending(4); err != nil {
		t.Fatal(err)
	}
	if n, ok := ReadPending(); !ok || n != 4 {
		t.Fatalf("read %d %v, want 4", n, ok)
	}
}
