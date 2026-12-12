package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"testing"

	"vision/internal/store"
)

// Runs only as the child that holds the lock: F_GETLK never reports the caller's own lock,
// https://man7.org/linux/man-pages/man2/fcntl.2.html
func TestHelperHoldDaemonLockForStatus(t *testing.T) {
	if os.Getenv("VISION_HOLD_LOCK") != "1" {
		t.Skip("helper process only")
	}
	if _, err := store.LockDaemon(); err != nil {
		os.Exit(2)
	}
	os.Stdout.WriteString("locked\n")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	os.Exit(0)
}

func TestStatusReadsLocalFilesWithoutARequest(t *testing.T) {
	t.Setenv("VISION_STATE_HOME", t.TempDir())
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldDaemonLockForStatus$")
	cmd.Env = append(os.Environ(), "VISION_HOLD_LOCK=1")
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdin.Close(); _ = cmd.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("helper never locked: %q %v", line, err)
	}
	if err := store.WritePending(5); err != nil {
		t.Fatal(err)
	}
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("status sent %s %s", r.Method, r.URL.Path)
		return nil, errors.New("no request expected")
	})
	out, err := commandOutput(t, func() error { return status([]string{"--session", "mine", "--json"}) })
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	var result struct {
		Running    bool
		PendingAll int
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || !result.Running || result.PendingAll != 5 {
		t.Fatalf("status from local files: %s (%v)", out, err)
	}
}
