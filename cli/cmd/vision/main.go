package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"vision/internal/base"
	"vision/internal/capture"
	"vision/internal/server"
	"vision/internal/store"
	"vision/internal/version"
)

const endpoint = "http://127.0.0.1:4747"
const galleryURL = "http://vision.test:4747"

const (
	healthProbeTimeout = 300 * time.Millisecond
	daemonStartBudget  = 5 * time.Second
)

func viewURL(project, thread string) string {
	if project == "" {
		return galleryURL
	}
	view := galleryURL + "/p/" + url.PathEscape(project)
	if thread != "" {
		view += "/t/" + url.PathEscape(thread)
	}
	return view
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "vision:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	switch base.Command(args) {
	case "help":
		fmt.Println(usageText)
		return nil
	case "version":
		fmt.Println(version.Version)
		return nil
	}
	switch args[0] {
	case "snap":
		return snap(args[1:])
	case "add":
		return add(args[1:])
	case "discard":
		return discard(args[1:])
	case "retire":
		return retire(args[1:])
	case "session":
		return session(args[1:])
	case "notes":
		return notes(args[1:])
	case "on":
		return on(args[1:])
	case "off":
		return off(args[1:])
	case "status":
		return status(args[1:])
	case "_serve":
		return server.New().ListenAndServe()
	default:
		return usage()
	}
}

const usageText = "usage: vision snap <key> [--as <variant> | --dim k=v...] [--selector <css>] [--meta k=v...] [--note <text>] [--json] | vision add <key> <file> [--as <variant>] [--meta k=v...] [--note <text>] [--json] | vision discard <key> [--as <variant>] [--json] [--dim k=v... instead of --as] | vision retire <key|glob> [--as <variant>] --reason <text> [--json] [--dim k=v... instead of --as] | vision notes [--unread | --since <duration> | --open (requires --session) | --wait <duration>] [--flagged] [--session <id>] [--json] | vision on | off | vision status [--session <id>] [--json] | vision session join <thread> | vision session thread [--json] | vision --version"

func usage() error {
	return errors.New(usageText)
}

// The harness already gives every shell a stable session identity. Requiring a separate
// export left ordinary agent captures anonymous, so use the harness values as fallbacks
// while keeping VISION_SESSION_ID as the explicit override for other callers.
func sessionID() string {
	for _, name := range []string{"VISION_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"} {
		if id := os.Getenv(name); id != "" {
			return id
		}
	}
	return ""
}

func sessionFlag(fs *flag.FlagSet) *string {
	var session string
	fs.Func("session", "agent session id", func(value string) error {
		if value == "" {
			return errors.New("session must not be empty")
		}
		session = value
		return nil
	})
	return &session
}

func session(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	fs := flag.NewFlagSet("session "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "JSON output")
	switch args[0] {
	case "join":
		if len(args) != 2 {
			return usage()
		}
	case "thread":
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
			return usage()
		}
	default:
		return usage()
	}
	id := sessionID()
	if id == "" {
		return errors.New("no session id; set VISION_SESSION_ID, CLAUDE_CODE_SESSION_ID, or CODEX_THREAD_ID")
	}
	project, err := store.Identify(".")
	if err != nil {
		return err
	}
	if args[0] == "join" {
		thread, err := store.JoinThread(project.ID, id, args[1])
		if err != nil {
			return err
		}
		fmt.Println("joined", thread)
		return nil
	}
	thread, err := store.ThreadFor(project.ID, id)
	if err != nil {
		return err
	}
	if *asJSON {
		snaps, err := store.Snaps(project.ID)
		if err != nil {
			return err
		}
		count := 0
		for _, snap := range snaps {
			if snap.ThreadID() == thread {
				count++
			}
		}
		return printJSON(map[string]any{"schemaVersion": store.SchemaVersion, "session": id, "thread": thread, "snaps": count})
	}
	fmt.Println(thread)
	return nil
}

// unknownDimension is what a derived dimension holds when the browser could not tell us its
// value. It is a real value rather than a blank, so it sorts, encodes, and names a baseline
// like any other, and can never be read as "this shot had no such dimension".
const unknownDimension = "unknown"

// deriveDims fills in the dimensions the tool can measure for itself, which is the point of
// the whole feature: the reviewer stops typing values the capture already recorded, so a
// light page can no longer be filed under scheme=dark by a slip of the hand. An explicit
// --dim always wins, because the human overriding a measurement is a deliberate act.
//
// The browser does not always answer. capture.scheme returns "" when its eval fails, and a
// capture response missing its viewport leaves Width at 0. Neither gap may be dropped: a
// shot with no scheme dimension shares a baseline with shots of both schemes, which is the
// exact collision this encoding exists to prevent. Neither may be guessed either, since
// ViewportClass(0) would confidently call a desktop shot "mobile". Unknown is recorded
// instead, so the gap is visible in the gallery and still cannot collide with a real value.
func deriveDims(dims map[string]string, conditions store.Conditions) {
	if _, ok := dims["scheme"]; !ok {
		dims["scheme"] = unknownDimension
		if conditions.Scheme != "" {
			dims["scheme"] = conditions.Scheme
		}
	}
	if _, ok := dims["vp"]; !ok {
		dims["vp"] = unknownDimension
		if conditions.Width > 0 {
			dims["vp"] = store.ViewportClass(conditions.Width)
		}
	}
}

func validateSelector(selector string) error {
	if selector == "" || len(selector) > 500 {
		return errors.New("selector must be non-empty and at most 500 bytes")
	}
	for _, r := range selector {
		if unicode.IsControl(r) {
			return errors.New("selector must not contain control characters")
		}
	}
	return nil
}

func viewportClaim(variant string, dims map[string]string) string {
	if len(dims) != 0 {
		return dims["vp"]
	}
	claim := ""
	for _, token := range strings.FieldsFunc(strings.ToLower(variant), func(r rune) bool {
		return strings.ContainsRune("-_,=@.", r)
	}) {
		switch token {
		case "mobile", "tablet", "desktop":
			// A label naming multiple classes cannot justify rejecting one viewport class.
			if claim != "" && claim != token {
				return ""
			}
			claim = token
		}
	}
	return claim
}

func checkViewportClaim(claim string, conditions store.Conditions) error {
	if claim == "" || conditions.Width <= 0 {
		return nil
	}
	actual := store.ViewportClass(conditions.Width)
	if claim == actual {
		return nil
	}
	size := map[string]string{"mobile": "390 844", "tablet": "820 1180", "desktop": "1440 900"}[claim]
	hint := "set the viewport first"
	if size != "" {
		hint += " (pinchtab set viewport " + size + ")"
	}
	return fmt.Errorf("variant says %s but the viewport is %dx%d (%s); %s, then snap again", claim, conditions.Width, conditions.Height, actual, hint)
}

type keyValueFlag map[string]string

func (values keyValueFlag) String() string { return "" }

func (values keyValueFlag) Set(value string) error {
	key, item, ok := strings.Cut(value, "=")
	if !ok || key == "" || item == "" {
		return errors.New("want k=v with a non-empty key and value")
	}
	values[key] = item
	return nil
}

func snap(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	key := args[0]
	if err := store.ParseKey(key); err != nil {
		return err
	}
	fs := flag.NewFlagSet("snap", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dims, meta := keyValueFlag{}, keyValueFlag{}
	variant, note, asJSON := fs.String("as", "default", "variant"), fs.String("note", "", "note"), fs.Bool("json", false, "JSON output")
	selector := fs.String("selector", "", "CSS selector to capture")
	fs.Var(dims, "dim", "visual dimension k=v")
	fs.Var(meta, "meta", "provenance k=v")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage()
	}
	asSet, selectorSet := false, false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "as" {
			asSet = true
		}
		if f.Name == "selector" {
			selectorSet = true
		}
	})
	if selectorSet {
		if err := validateSelector(*selector); err != nil {
			return err
		}
	}
	if asSet && len(dims) != 0 {
		return errors.New("--as and --dim are mutually exclusive")
	}
	if len(dims) != 0 {
		if _, err := store.EncodeVariant(dims); err != nil {
			return err
		}
	} else if err := store.ParseVariant(*variant); err != nil {
		return err
	}
	project, err := filingProject()
	if err != nil {
		return err
	}
	id := sessionID()
	thread, err := store.ThreadFor(project.ID, id)
	if err != nil {
		return err
	}
	if err := healthy(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	shot, err := capture.Take(ctx, *selector)
	if err != nil {
		return err
	}
	// Check before deriving dimensions because measured values are not caller claims.
	if err := checkViewportClaim(viewportClaim(*variant, dims), shot.Conditions); err != nil {
		return err
	}
	if len(dims) != 0 {
		deriveDims(dims, shot.Conditions)
		*variant, err = store.EncodeVariant(dims)
		if err != nil {
			return err
		}
	}
	req := server.SnapRequest{Project: project, Key: key, Variant: *variant, Dims: dims, Meta: meta, Note: *note, Session: id, Thread: thread, PNG: base64.StdEncoding.EncodeToString(shot.PNG), Capture: shot.Conditions, Elements: shot.Elements}
	return submitSnap(req, *asJSON)
}

func filingProject() (store.Project, error) {
	project, err := store.Identify(".")
	if err != nil || project.Branch != "" || project.SHA != "" {
		return project, err
	}
	for _, tmp := range []string{os.TempDir(), "/tmp"} {
		root, err := filepath.EvalSymlinks(tmp)
		if err == nil && (project.Root == root || strings.HasPrefix(project.Root, root+string(filepath.Separator))) {
			return store.Project{}, fmt.Errorf("%s is a temporary folder, not a project: run vision from the folder of the project you are shooting", project.Root)
		}
	}
	return project, nil
}

// Base64 of 15 MB leaves room for JSON under the daemon's 20 MB request cap.
const maxVideoBytes = 15_000_000

func readVideo(file string) ([]byte, string, error) {
	info, err := os.Stat(file)
	if err != nil {
		return nil, "", err
	}
	tooLarge := errors.New("file over the 15 MB limit; record shorter or with --scale 0.5")
	if info.Size() > maxVideoBytes {
		return nil, "", tooLarge
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	// Bound the read because the recorder could still be writing after the size check.
	data, err := io.ReadAll(io.LimitReader(f, maxVideoBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxVideoBytes {
		return nil, "", tooLarge
	}
	media := ""
	switch {
	case len(data) >= 8 && string(data[4:8]) == "ftyp":
		media = "video/mp4"
	case bytes.HasPrefix(data, []byte("\x1a\x45\xdf\xa3")):
		media = "video/webm"
	default:
		// Screenshots must come from vision's capture to record conditions for the conditions guard.
		return nil, "", errors.New("vision add files recorded video (.mp4 or .webm); use vision snap for a screenshot")
	}
	ext, err := store.MediaExtension(media)
	if err != nil {
		return nil, "", err
	}
	if actual := strings.ToLower(filepath.Ext(file)); actual != ext {
		return nil, "", fmt.Errorf("file extension %q disagrees with %s bytes (want %s); check that you filed the right recording", actual, media, ext)
	}
	return data, media, nil
}

func add(args []string) error {
	if len(args) < 2 {
		return usage()
	}
	key, file := args[0], args[1]
	if err := store.ParseKey(key); err != nil {
		return err
	}
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	variant, note, asJSON := fs.String("as", "default", "variant"), fs.String("note", "", "note"), fs.Bool("json", false, "JSON output")
	meta := keyValueFlag{}
	fs.Var(meta, "meta", "provenance k=v")
	if err := fs.Parse(args[2:]); err != nil || fs.NArg() != 0 {
		return usage()
	}
	if err := store.ParseVariant(*variant); err != nil {
		return err
	}
	data, media, err := readVideo(file)
	if err != nil {
		return err
	}
	project, err := filingProject()
	if err != nil {
		return err
	}
	id := sessionID()
	thread, err := store.ThreadFor(project.ID, id)
	if err != nil {
		return err
	}
	if err := healthy(); err != nil {
		return err
	}
	req := server.SnapRequest{Project: project, Key: key, Variant: *variant, Meta: meta, Note: *note, Session: id, Thread: thread, Media: media, PNG: base64.StdEncoding.EncodeToString(data), Capture: store.Conditions{}}
	return submitSnap(req, *asJSON)
}

func submitSnap(req server.SnapRequest, asJSON bool) error {
	var result map[string]any
	if err := post("/api/snap", req, &result); err != nil {
		return err
	}
	result["url"] = viewURL(req.Project.Name, req.Thread)
	if asJSON {
		return printJSON(result)
	}
	if warning, _ := result["warning"].(string); warning != "" {
		fmt.Fprintln(os.Stderr, "warning:", warning)
	}
	queued, _ := result["queued"].(bool)
	if queued {
		fmt.Printf("queued %s@%s\n", req.Key, req.Variant)
		fmt.Println(viewURL(req.Project.Name, req.Thread))
	} else {
		why := map[string]string{"baseline": ": matches the approved baseline", "reviewed": ": this exact shot was already reviewed"}
		reason, _ := result["reason"].(string)
		fmt.Printf("archived unchanged %s@%s%s\n", req.Key, req.Variant, why[reason])
	}
	return nil
}

func discard(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	key := args[0]
	if err := store.ParseKey(key); err != nil {
		return err
	}
	fs := flag.NewFlagSet("discard", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dims := keyValueFlag{}
	fs.Var(dims, "dim", "visual dimension k=v")
	variant := fs.String("as", "default", "variant")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage()
	}
	asSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "as" {
			asSet = true
		}
	})
	if asSet && len(dims) != 0 {
		return usage()
	}
	label := *variant
	if len(dims) != 0 {
		var err error
		label, err = store.EncodeVariant(dims)
		if err != nil {
			return err
		}
		*variant = ""
	} else if err := store.ParseVariant(*variant); err != nil {
		return err
	}
	id := sessionID()
	if id == "" {
		return errors.New("no session id; set VISION_SESSION_ID, CLAUDE_CODE_SESSION_ID, or CODEX_THREAD_ID")
	}
	project, err := store.Identify(".")
	if err != nil {
		return err
	}
	thread, err := store.ThreadFor(project.ID, id)
	if err != nil {
		return err
	}
	if err := healthy(); err != nil {
		return err
	}
	var result struct {
		SchemaVersion int      `json:"schemaVersion"`
		Withdrawn     []string `json:"withdrawn"`
	}
	if err := post("/api/withdraw", server.WithdrawRequest{Project: project.ID, Key: key, Variant: *variant, Dims: dims, Session: id, Thread: thread}, &result); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(result)
	}
	fmt.Printf("withdrew %s@%s (%d shot(s))\n", key, label, len(result.Withdrawn))
	return nil
}

func retire(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	fs := flag.NewFlagSet("retire", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dims := keyValueFlag{}
	fs.Var(dims, "dim", "visual dimension k=v")
	variant := fs.String("as", "", "variant")
	reason := fs.String("reason", "", "reason for retiring the key")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage()
	}
	reasonSet, asSet := false, false
	var variantErr error
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "reason" {
			reasonSet = true
		}
		if f.Name == "as" {
			asSet = true
			variantErr = store.ParseVariant(*variant)
		}
	})
	if !reasonSet || (asSet && len(dims) != 0) {
		return usage()
	}
	if variantErr != nil {
		return variantErr
	}
	req := server.RetireRequest{Pattern: args[0], Variant: *variant, Reason: *reason}
	if len(dims) != 0 {
		req.Dims = dims
	}
	if err := req.ValidateTarget(); err != nil {
		return err
	}
	req.Reason = strings.TrimSpace(req.Reason)
	id := sessionID()
	if id == "" {
		return errors.New("no session id; set VISION_SESSION_ID, CLAUDE_CODE_SESSION_ID, or CODEX_THREAD_ID")
	}
	project, err := store.Identify(".")
	if err != nil {
		return err
	}
	thread, err := store.ThreadFor(project.ID, id)
	if err != nil {
		return err
	}
	if err := healthy(); err != nil {
		return err
	}
	req.Project, req.Session, req.Thread = project.ID, id, thread
	var result server.RetireResponse
	if err := post("/api/retire", req, &result); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(result)
	}
	flags, pending, closed := 0, 0, 0
	keys := make(map[string]bool)
	pairs := make(map[[2]string]bool)
	var lines []string
	for _, review := range result.Retired {
		switch review.Kind {
		case "flag":
			flags++
		case "pending":
			pending++
		case "closed":
			closed++
		}
		keys[review.Key] = true
		pair := [2]string{review.Key, review.Variant}
		if !pairs[pair] {
			lines = append(lines, review.Key+"@"+review.Variant)
			pairs[pair] = true
		}
	}
	fmt.Printf("retired %d flag(s), %d pending shot(s) and %d closed shot(s) on %d key(s): %s\n", flags, pending, closed, len(keys), result.Reason)
	for _, line := range lines {
		fmt.Println(line)
	}
	return nil
}

func notes(args []string) error {
	fs := flag.NewFlagSet("notes", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	unread, since, flagged, asJSON := fs.Bool("unread", false, "unread notes"), fs.Duration("since", 0, "notes since duration"), fs.Bool("flagged", false, "flagged notes"), fs.Bool("json", false, "JSON output")
	open := fs.Bool("open", false, "open flags on the session's thread")
	wait := fs.Duration("wait", 0, "wait for unread verdicts on the session's thread")
	session := sessionFlag(fs)
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || (*unread && *since != 0) {
		return usage()
	}
	// Even --since=0 names a conflicting mode; checking only its duration loses that.
	invalid := *open && *session == ""
	waitSet, otherModeSet := false, false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "wait" {
			waitSet = true
		}
		if f.Name == "unread" || f.Name == "since" || f.Name == "open" {
			otherModeSet = true
		}
		if *open && (f.Name == "since" || f.Name == "unread") {
			invalid = true
		}
	})
	if waitSet {
		if *session == "" {
			*session = sessionID()
		}
		// A backgrounded wait that is forgotten must still end.
		invalid = invalid || otherModeSet || *session == "" || *wait <= 0 || *wait > 24*time.Hour
	}
	if invalid {
		return usage()
	}
	deadline := time.Now().Add(*wait)
	project, projectErr := store.Identify(".")
	scopes := []store.SessionProject{{ID: project.ID}}
	if *session != "" {
		var err error
		if scopes, err = sessionProjects(*session, project, projectErr); err != nil {
			return err
		}
	} else if projectErr != nil {
		return projectErr
	}
	var values []sessionNote
	if *session != "" {
		values = []sessionNote{}
	}
	var failures []error
	if waitSet {
		found, failed, err := waitNotes(scopes, *session, deadline, *wait)
		failures = failed
		if err != nil {
			reportFailures(failures)
			return err
		}
		values = append(values, found...)
	} else {
		for _, scope := range scopes {
			found, err := readNotes(scope.ID, *session, *open, *unread)
			if err != nil && *session == "" {
				return err
			} else if err != nil {
				failures = append(failures, fmt.Errorf("project %s: %w", scope.Name, err))
			}
			for _, n := range found {
				values = append(values, sessionNote{Note: n, Project: scope.Name, projectID: scope.ID})
			}
		}
	}
	if len(failures) == len(scopes) {
		return errors.Join(failures...)
	}
	reportFailures(failures)
	if len(scopes) > 1 {
		slices.SortStableFunc(values, func(a, b sessionNote) int { return a.TS.Compare(b.TS) })
	}
	if *since != 0 {
		cutoff := time.Now().Add(-*since)
		filtered := values[:0]
		for _, n := range values {
			if !n.TS.Before(cutoff) {
				filtered = append(filtered, n)
			}
		}
		values = filtered
	}
	// Filtering happens after the read, never instead of it. With --unread the cursor has
	// already advanced past every note fetched above, so "--unread --flagged" marks the ok
	// verdicts read as well and simply does not print them. That is the honest behaviour for
	// a cursor that means "seen", but it does mean this pair is a one-shot view, not a query
	// you can run twice.
	if *flagged {
		filtered := values[:0]
		for _, n := range values {
			if n.Verdict == "flag" {
				filtered = append(filtered, n)
			}
		}
		values = filtered
	}
	if *asJSON {
		return printJSON(map[string]any{"schemaVersion": 1, "notes": values})
	}
	var printed []store.SessionProject
	for _, n := range values {
		if !slices.ContainsFunc(printed, func(p store.SessionProject) bool { return p.ID == n.projectID }) {
			printed = append(printed, store.SessionProject{ID: n.projectID, Name: n.Project})
		}
	}
	labels := projectLabels(printed)
	for _, n := range values {
		if len(printed) > 1 {
			fmt.Printf("%s: ", labels[n.projectID])
		}
		fmt.Printf("%s %s@%s: %s", n.Verdict, n.Key, n.Variant, n.Digest)
		if text := n.Note.Note; text != "" {
			fmt.Printf(" %s", strings.ReplaceAll(text, "\n", "\n    "))
		}
		fmt.Println()
	}
	return nil
}

type sessionNote struct {
	store.Note
	Project   string `json:"project,omitempty"`
	projectID string
}

func reportFailures(failures []error) {
	for _, err := range failures {
		fmt.Fprintln(os.Stderr, "vision:", err)
	}
}

func projectLabels(projects []store.SessionProject) map[string]string {
	names := make(map[string]int)
	for _, p := range projects {
		names[p.Name]++
	}
	labels := make(map[string]string, len(projects))
	for _, p := range projects {
		labels[p.ID] = p.Name
		if names[p.Name] > 1 {
			labels[p.ID] = fmt.Sprintf("%s (%s)", p.Name, p.ID[:min(8, len(p.ID))])
		}
	}
	used := make(map[string]bool, len(labels))
	for _, p := range projects {
		label := labels[p.ID]
		if used[label] {
			label = fmt.Sprintf("%s (%s)", p.Name, p.ID)
		}
		for n := 2; used[label]; n++ {
			label = fmt.Sprintf("%s (%s) %d", p.Name, p.ID, n)
		}
		used[label] = true
		labels[p.ID] = label
	}
	return labels
}

func sessionProjects(session string, cwd store.Project, cwdErr error) ([]store.SessionProject, error) {
	found, err := store.SessionProjects(session)
	if err != nil {
		return nil, err
	}
	if cwdErr != nil {
		if len(found) == 0 {
			return nil, cwdErr
		}
		return found, nil
	}
	out := []store.SessionProject{{ID: cwd.ID, Name: cwd.Name}}
	for _, p := range found {
		if p.ID != cwd.ID {
			out = append(out, p)
		}
	}
	return out, nil
}

func readNotes(project, session string, open, unread bool) ([]store.Note, error) {
	switch {
	case open:
		thread, err := store.ActiveThreadFor(project, session)
		if err != nil {
			return nil, err
		}
		return store.OpenFlags(project, thread)
	case unread && session != "":
		return store.UnreadNotesForSession(project, session)
	case unread:
		return store.UnreadNotes(project)
	case session != "":
		return store.NotesForSession(project, session)
	default:
		return store.Notes(project)
	}
}

func waitNotes(projects []store.SessionProject, session string, deadline time.Time, duration time.Duration) ([]sessionNote, []error, error) {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	lastSize := make(map[string]int64)
	var failures []error
	timeout := fmt.Errorf("no new verdicts after %s", duration)
	for {
		var out []sessionNote
		var live []store.SessionProject
		expired := false
		for _, project := range projects {
			if expired = !time.Now().Before(deadline); expired {
				break
			}
			values, err := pollNotes(project.ID, session, lastSize)
			if err != nil {
				failures = append(failures, fmt.Errorf("project %s: %w", project.Name, err))
				continue
			}
			live = append(live, project)
			for _, n := range values {
				out = append(out, sessionNote{Note: n, Project: project.Name, projectID: project.ID})
			}
		}
		switch {
		case len(out) > 0:
			return out, failures, nil
		case expired:
			return nil, failures, timeout
		case len(live) == 0:
			return nil, failures, nil
		}
		projects = live
		select {
		case <-timer.C:
			return nil, failures, timeout
		case <-poll.C:
		}
	}
}

func pollNotes(project, session string, lastSize map[string]int64) ([]store.Note, error) {
	dir, err := store.ProjectDir(project)
	if err != nil {
		return nil, err
	}
	size := int64(0)
	info, err := os.Stat(filepath.Join(dir, "notes.jsonl"))
	if err == nil {
		size = info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if last, seen := lastSize[project]; seen && last == size {
		return nil, nil
	}
	values, err := store.UnreadNotesForSession(project, session)
	if err == nil {
		lastSize[project] = size
	}
	return values, err
}

func post(path string, input, output any) error {
	b, err := json.Marshal(input)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Post(endpoint+path, "application/json", bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("daemon unavailable, run `vision on`: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("daemon returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(output)
}

func on(args []string) error {
	asJSON, err := jsonOnly(args)
	if err != nil {
		return usage()
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	warning, err := installService(exe)
	if err != nil {
		return err
	}
	if err := waitHealthy(endpoint+"/health", daemonStartBudget); err != nil {
		log := "~/Library/Logs/vision.log"
		if runtime.GOOS == "linux" {
			log = "journalctl --user -u vision.service"
		}
		return fmt.Errorf("%w; check %s", err, log)
	}
	if asJSON {
		out := map[string]any{"schemaVersion": 1, "running": true, "url": galleryURL}
		if warning != "" {
			out["warning"] = warning
		}
		return printJSON(out)
	}
	if warning != "" {
		fmt.Fprintln(os.Stderr, "vision:", warning)
	}
	fmt.Println("vision on at", galleryURL)
	return nil
}

func off(args []string) error {
	asJSON, err := jsonOnly(args)
	if err != nil {
		return usage()
	}
	if err := removeService(); err != nil {
		return err
	}
	client := &http.Client{Timeout: healthProbeTimeout}
	if resp, err := client.Get(endpoint + "/health"); err == nil {
		resp.Body.Close()
		fmt.Fprintln(os.Stderr, "vision: something still answers on 127.0.0.1:4747 (a hand-started vision _serve?); find it with: lsof -iTCP:4747 -sTCP:LISTEN")
	}
	if asJSON {
		return printJSON(map[string]any{"schemaVersion": 1, "running": false})
	}
	fmt.Println("vision off")
	return nil
}

func status(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "JSON output")
	session := sessionFlag(fs)
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return usage()
	}
	openFlags := 0
	var flagged []store.SessionProject
	openByID := make(map[string]int)
	view := galleryURL
	project, projectErr := store.Identify(".")
	if projectErr == nil {
		view = viewURL(project.Name, "")
	}
	if *session != "" {
		projects, err := sessionProjects(*session, project, projectErr)
		if err != nil {
			return err
		}
		most := -1
		for _, p := range projects {
			thread, err := store.ActiveThreadFor(p.ID, *session)
			if err != nil {
				return err
			}
			flags, err := store.OpenFlags(p.ID, thread)
			if err != nil {
				return err
			}
			openFlags += len(flags)
			if len(flags) > 0 {
				flagged = append(flagged, p)
				openByID[p.ID] = len(flags)
			}
			if (projectErr == nil && p.ID == project.ID) || (projectErr != nil && len(flags) > most) {
				view, most = viewURL(p.Name, thread), len(flags)
			}
		}
	}
	addOpenFlags := func(out map[string]any) {
		out["session"] = *session
		out["openFlags"] = openFlags
		if len(flagged) > 1 {
			byProject := make(map[string]int)
			for id, label := range projectLabels(flagged) {
				byProject[label] = openByID[id]
			}
			out["openFlagsByProject"] = byProject
		}
	}
	daemonPending, err := daemonPendingCount()
	if err != nil {
		if *asJSON {
			out := map[string]any{"schemaVersion": 1, "running": false, "pending": 0, "url": view}
			if *session != "" {
				addOpenFlags(out)
			}
			_ = printJSON(out)
			return errors.New("daemon unavailable, run `vision on`")
		}
		fmt.Println("vision off at", view)
		return errors.New("daemon unavailable, run `vision on`")
	}
	// A review waiting in another repo is not this repo's work. Inside a project, `pending`
	// is that project's count and the daemon-wide figure moves to `pendingAll`; outside one
	// there is nothing to scope to, so `pending` stays the daemon-wide total.
	pending, scope := daemonPending, ""
	if projectErr == nil {
		if n, err := server.PendingCountForSession(project.ID, *session); err == nil {
			pending, scope = n, project.Name
		} else if *session != "" {
			return err
		}
	}
	if *asJSON {
		out := map[string]any{"schemaVersion": 1, "running": true, "pending": pending, "pendingAll": daemonPending, "url": view}
		if *session != "" {
			addOpenFlags(out)
		}
		if scope != "" {
			out["project"] = scope
		}
		return printJSON(out)
	}
	switch {
	case pending > 0 && scope != "":
		fmt.Printf("vision on at %s, %d pending in %s\n", view, pending, scope)
	case pending > 0:
		fmt.Printf("vision on at %s, %d pending\n", view, pending)
	default:
		fmt.Println("vision on at", view)
	}
	return nil
}

func waitHealthy(healthURL string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: healthProbeTimeout}
	for ctx.Err() == nil {
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("daemon did not become healthy within %s", timeout)
}

func daemonPendingCount() (int, error) {
	if store.DaemonRunning() {
		if n, ok := store.ReadPending(); ok {
			return n, nil
		}
	}
	client := &http.Client{Timeout: healthProbeTimeout}
	resp, err := client.Get(endpoint + "/health")
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("daemon unhealthy: %s", resp.Status)
	}
	var health struct {
		Pending int `json:"pending"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&health)
	return health.Pending, nil
}

func healthy() error {
	if store.DaemonRunning() {
		return nil
	}
	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get(endpoint + "/health")
	if err != nil {
		return fmt.Errorf("daemon unavailable, run `vision on`: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("daemon unhealthy, run `vision on`: %s", resp.Status)
	}
	return nil
}

func jsonOnly(args []string) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	if len(args) == 1 && args[0] == "--json" {
		return true, nil
	}
	return false, usage()
}

func printJSON(v any) error {
	b, err := json.Marshal(v)
	if err == nil {
		fmt.Println(string(b))
	}
	return err
}
