package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vision/internal/store"
)

func projectFolder(t *testing.T, name string) (string, store.Project) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	project, err := store.Identify(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, project
}

func seedVerdicts(t *testing.T, project store.Project, session string, start time.Time, verdicts map[string]string) {
	t.Helper()
	for digest := range verdicts {
		if err := store.AppendSnap(project.ID, store.Snap{Project: project.Name, Key: "page/" + digest, Variant: "default", Digest: digest, Session: session}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i, digest := range []string{"flagged", "approved", "foreign"} {
		verdict, ok := verdicts[digest]
		if !ok {
			continue
		}
		note := store.Note{TS: start.Add(time.Duration(i) * time.Second), Key: "page/" + digest, Variant: "default", Digest: digest, Verdict: verdict}
		if verdict == "flag" {
			note.Note = "fix " + digest
		}
		if err := store.AppendNote(project.ID, note); err != nil {
			t.Fatal(err)
		}
	}
}

type notesResult struct {
	Notes []struct {
		Digest  string
		Verdict string
		Project string
	}
}

func notesJSON(t *testing.T, args ...string) (notesResult, string) {
	t.Helper()
	out, err := commandOutput(t, func() error { return run(append(append([]string{"notes"}, args...), "--json")) })
	if err != nil {
		t.Fatalf("notes %v: %v", args, err)
	}
	var result notesResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("notes %v: %s %v", args, out, err)
	}
	return result, out
}

type statusResult struct {
	URL                string
	OpenFlags          int
	OpenFlagsByProject map[string]int
}

func statusJSON(t *testing.T, args ...string) (statusResult, string) {
	t.Helper()
	out, err := commandOutput(t, func() error { return run(append(append([]string{"status"}, args...), "--json")) })
	if err != nil {
		t.Fatalf("status %v: %v", args, err)
	}
	var result statusResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("status %v: %s %v", args, out, err)
	}
	return result, out
}

func fakeDaemon(t *testing.T) {
	t.Helper()
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"pending":0}`)), Header: make(http.Header)}, nil
	})
}

func TestSessionReadsEveryProjectItSnappedIn(t *testing.T) {
	t.Setenv("VISION_STATE_HOME", t.TempDir())
	fakeDaemon(t)
	start := time.Now().UTC().Add(-time.Hour)
	_, dashboard := projectFolder(t, "dashboard")
	siteDir, site := projectFolder(t, "site")
	seedVerdicts(t, dashboard, "roaming", start, map[string]string{"flagged": "flag", "approved": "ok"})
	seedVerdicts(t, dashboard, "other", start, map[string]string{"foreign": "flag"})
	t.Chdir(siteDir)

	result, _ := notesJSON(t, "--session", "roaming", "--unread")
	if len(result.Notes) != 2 || result.Notes[0].Digest != "flagged" || result.Notes[1].Digest != "approved" {
		t.Fatalf("unread from another folder: %+v", result.Notes)
	}
	for _, n := range result.Notes {
		if n.Project != "dashboard" {
			t.Fatalf("note lost its project: %+v", n)
		}
	}
	if again, out := notesJSON(t, "--session", "roaming", "--unread"); len(again.Notes) != 0 || !strings.Contains(out, `"notes":[]`) {
		t.Fatalf("cursor did not advance: %s", out)
	}

	status, out := statusJSON(t, "--session", "roaming")
	if status.OpenFlags != 1 || status.OpenFlagsByProject != nil {
		t.Fatalf("status from another folder: %s", out)
	}
	if want := viewURL(site.Name, "roaming"); status.URL != want {
		t.Fatalf("status url=%q, want the cwd project's %q", status.URL, want)
	}

	_, admin := projectFolder(t, "admin")
	seedVerdicts(t, admin, "roaming", start.Add(time.Minute), map[string]string{"flagged": "flag"})
	if waited, out := notesJSON(t, "--session", "roaming", "--wait", "5s"); len(waited.Notes) != 1 || waited.Notes[0].Project != "admin" {
		t.Fatalf("wait over two projects: %s", out)
	}
	status, out = statusJSON(t, "--session", "roaming")
	if status.OpenFlags != 2 || status.OpenFlagsByProject["dashboard"] != 1 || status.OpenFlagsByProject["admin"] != 1 {
		t.Fatalf("status over two projects: %s", out)
	}
	if open, out := notesJSON(t, "--session", "roaming", "--open"); len(open.Notes) != 2 || open.Notes[0].Project != "dashboard" || open.Notes[1].Project != "admin" {
		t.Fatalf("open flags over two projects: %s", out)
	}
	text, err := commandOutput(t, func() error { return run([]string{"notes", "--session", "roaming", "--flagged"}) })
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if err != nil || len(lines) != 2 || !strings.HasPrefix(lines[0], "dashboard: flag page/flagged@default") || !strings.HasPrefix(lines[1], "admin: flag page/flagged@default") {
		t.Fatalf("text over two projects: %q %v", text, err)
	}
}

func TestNotesAndStatusWithoutSessionStayInTheFolder(t *testing.T) {
	t.Setenv("VISION_STATE_HOME", t.TempDir())
	fakeDaemon(t)
	start := time.Now().UTC().Add(-time.Hour)
	_, dashboard := projectFolder(t, "dashboard")
	siteDir, site := projectFolder(t, "site")
	seedVerdicts(t, dashboard, "roaming", start, map[string]string{"flagged": "flag"})
	seedVerdicts(t, site, "roaming", start, map[string]string{"approved": "ok"})
	t.Chdir(siteDir)

	for _, args := range [][]string{{}, {"--unread"}} {
		result, out := notesJSON(t, args...)
		if len(result.Notes) != 1 || result.Notes[0].Digest != "approved" || strings.Contains(out, `"project"`) {
			t.Fatalf("notes %v left the folder or changed shape: %s", args, out)
		}
	}
	text, err := commandOutput(t, func() error { return run([]string{"notes"}) })
	if err != nil || strings.TrimSpace(text) != "ok page/approved@default: approved" {
		t.Fatalf("text without a session: %q %v", text, err)
	}
	status, out := statusJSON(t)
	if strings.Contains(out, "openFlags") || status.URL != viewURL(site.Name, "") {
		t.Fatalf("status without a session: %s", out)
	}
}

func TestSessionDeliversEveryReadableProjectWhenOneFails(t *testing.T) {
	t.Setenv("VISION_STATE_HOME", t.TempDir())
	start := time.Now().UTC().Add(-time.Hour)
	dashboardDir, dashboard := projectFolder(t, "dashboard")
	siteDir, site := projectFolder(t, "site")
	seedVerdicts(t, site, "roaming", start, map[string]string{"flagged": "flag"})
	seedVerdicts(t, dashboard, "roaming", start, map[string]string{"approved": "ok"})
	breakNotes := func(project store.Project) {
		dir, err := store.ProjectDir(project.ID)
		if err == nil {
			err = errors.Join(os.Remove(filepath.Join(dir, "notes.jsonl")), os.Mkdir(filepath.Join(dir, "notes.jsonl"), 0o755))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	breakNotes(dashboard)
	t.Chdir(siteDir)
	stderr, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	t.Cleanup(func() { os.Stderr = original })
	os.Stderr = stderr
	result, out := notesJSON(t, "--session", "roaming", "--unread")
	os.Stderr = original
	if len(result.Notes) != 1 || result.Notes[0].Digest != "flagged" {
		t.Fatalf("readable project's verdict was not delivered: %s", out)
	}
	if b, _ := os.ReadFile(stderr.Name()); !strings.HasPrefix(string(b), "vision: project dashboard: ") {
		t.Fatalf("failed project not reported: %q", b)
	}
	breakNotes(site)
	if out, err := commandOutput(t, func() error { return run([]string{"notes", "--session", "roaming", "--unread"}) }); err == nil || out != "" {
		t.Fatalf("every project failed: %q %v", out, err)
	}
	t.Chdir(dashboardDir)
	if out, err := commandOutput(t, func() error { return run([]string{"notes", "--unread"}) }); err == nil || out != "" {
		t.Fatalf("without a session a failure must print nothing: %q %v", out, err)
	}
}

func TestWaitNeverReadsPastItsDeadline(t *testing.T) {
	t.Setenv("VISION_STATE_HOME", t.TempDir())
	siteDir, site := projectFolder(t, "site")
	seedVerdicts(t, site, "roaming", time.Now().UTC().Add(-time.Hour), map[string]string{"flagged": "flag"})
	t.Chdir(siteDir)
	if out, err := commandOutput(t, func() error { return run([]string{"notes", "--session", "roaming", "--wait", "1ns"}) }); err == nil || out != "" {
		t.Fatalf("a wait whose deadline passed during discovery returned %q %v", out, err)
	}
	if result, out := notesJSON(t, "--session", "roaming", "--unread"); len(result.Notes) != 1 {
		t.Fatalf("an expired wait consumed the verdict: %s", out)
	}
}

func TestSameNameProjectsStaySeparate(t *testing.T) {
	t.Setenv("VISION_STATE_HOME", t.TempDir())
	fakeDaemon(t)
	start := time.Now().UTC().Add(-time.Hour)
	_, first := projectFolder(t, "site")
	_, second := projectFolder(t, "site")
	homeDir, _ := projectFolder(t, "home")
	seedVerdicts(t, first, "roaming", start, map[string]string{"flagged": "flag"})
	seedVerdicts(t, second, "roaming", start.Add(time.Minute), map[string]string{"flagged": "flag"})
	t.Chdir(homeDir)
	labels := []string{"site (" + first.ID[:8] + ")", "site (" + second.ID[:8] + ")"}
	status, out := statusJSON(t, "--session", "roaming")
	if status.OpenFlags != 2 || len(status.OpenFlagsByProject) != 2 || status.OpenFlagsByProject[labels[0]] != 1 || status.OpenFlagsByProject[labels[1]] != 1 {
		t.Fatalf("same-name projects merged in status: %s", out)
	}
	text, err := commandOutput(t, func() error { return run([]string{"notes", "--session", "roaming", "--flagged"}) })
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if err != nil || len(lines) != 2 || !strings.HasPrefix(lines[0], labels[0]+": flag") || !strings.HasPrefix(lines[1], labels[1]+": flag") {
		t.Fatalf("same-name projects merged in text: %q %v", text, err)
	}
}

func TestProjectLabelsNeverCollide(t *testing.T) {
	projects := []store.SessionProject{
		{ID: "aaaaaaaa11", Name: "site"},
		{ID: "bbbbbbbb22", Name: "site"},
		{ID: "cccccccc33", Name: "site (aaaaaaaa)"},
		{ID: "dddddddd44", Name: "site (aaaaaaaa11)"},
		{ID: "eeeeeeee55", Name: "site (dddddddd44)"},
	}
	labels := projectLabels(projects)
	seen := make(map[string]string)
	for _, p := range projects {
		if other, dup := seen[labels[p.ID]]; dup {
			t.Fatalf("projects %s and %s share label %q", other, p.ID, labels[p.ID])
		}
		seen[labels[p.ID]] = p.ID
	}
}
