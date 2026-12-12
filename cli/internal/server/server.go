package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"vision/internal/diff"
	"vision/internal/gallery"
	"vision/internal/icon"
	"vision/internal/store"
)

const Address = "127.0.0.1:4747"

// projectIDPattern permits only the SHA-256 hex ids Identify emits because request ids
// reach store paths. Unchecked ids could otherwise write outside the state directory.
var projectIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]+$`)

type SnapRequest struct {
	Project store.Project     `json:"project"`
	Key     string            `json:"key"`
	Variant string            `json:"variant"`
	Dims    map[string]string `json:"dims,omitempty"`
	Meta    map[string]string `json:"meta,omitempty"`
	Note    string            `json:"note,omitempty"`
	Session string            `json:"session,omitempty"`
	Thread  string            `json:"thread,omitempty"`
	Media   string            `json:"media,omitempty"`
	// PNG is a historical field name; both images and videos travel as base64 here.
	PNG      string           `json:"png"`
	Capture  store.Conditions `json:"conditions"`
	Elements []store.Element  `json:"elements,omitempty"`
}

type VerdictRequest struct {
	Project string         `json:"project"`
	Key     string         `json:"key"`
	Variant string         `json:"variant"`
	Digest  string         `json:"digest"`
	Verdict string         `json:"verdict"`
	Note    string         `json:"note"`
	Regions []store.Region `json:"regions,omitempty"`
}

type WithdrawRequest struct {
	Project string            `json:"project"`
	Key     string            `json:"key"`
	Variant string            `json:"variant"`
	Dims    map[string]string `json:"dims,omitempty"`
	Session string            `json:"session"`
	Thread  string            `json:"thread"`
}

type RetireRequest struct {
	Project string            `json:"project"`
	Pattern string            `json:"pattern"`
	Variant string            `json:"variant,omitempty"`
	Dims    map[string]string `json:"dims,omitempty"`
	Reason  string            `json:"reason"`
	Session string            `json:"session"`
	Thread  string            `json:"thread"`
}

func validateVariantFilter(variant string, dims map[string]string) error {
	if dims != nil {
		if variant != "" {
			return errors.New("variant and dims are mutually exclusive")
		}
		_, err := store.EncodeVariant(dims)
		return err
	}
	if variant != "" {
		return store.ParseVariant(variant)
	}
	return nil
}

func matchesVariant(stored, variant string, dims map[string]string) bool {
	if dims == nil {
		return variant == "" || stored == variant
	}
	decoded := store.DecodeVariant(stored)
	if decoded == nil {
		return false
	}
	for key, value := range dims {
		if decoded[key] != value {
			return false
		}
	}
	return true
}

func filterTarget(key, variant string, dims map[string]string) string {
	if dims != nil {
		variant, _ = store.EncodeVariant(dims)
	}
	if variant != "" {
		return key + "@" + variant
	}
	return key
}

func openHere(snaps []store.Snap, closed map[store.Review]bool, flags []store.Note, thread string, matchesKey func(string) bool) string {
	entries := make(map[string]bool)
	for _, snap := range snaps {
		if snap.ThreadID() == thread && matchesKey(snap.Key) && !closed[snap.Review()] {
			entries[snap.Key+"@"+snap.Variant+" (pending)"] = true
		}
	}
	for _, flag := range flags {
		if matchesKey(flag.Key) {
			entries[flag.Key+"@"+flag.Variant+" (flag)"] = true
		}
	}
	if len(entries) == 0 {
		return ""
	}
	var sorted []string
	for entry := range entries {
		sorted = append(sorted, entry)
	}
	sort.Strings(sorted)
	// Miss hints are bounded even when a pattern covers a large project.
	const limit = 10
	if len(sorted) > limit {
		sorted = append(sorted[:limit], fmt.Sprintf("and %d more", len(sorted)-limit))
	}
	return "; open here: " + strings.Join(sorted, ", ")
}

// ValidateTarget shares the retirement text rules with the CLI before it contacts the daemon.
func (req RetireRequest) ValidateTarget() error {
	if _, err := path.Match(req.Pattern, ""); err != nil {
		return err
	}
	if !strings.ContainsAny(req.Pattern, "*?[\\") {
		if err := store.ParseKey(req.Pattern); err != nil {
			return err
		}
	}
	if err := validateVariantFilter(req.Variant, req.Dims); err != nil {
		return err
	}
	if reason := strings.TrimSpace(req.Reason); reason == "" || len(reason) > 500 {
		return errors.New("reason must be non-empty and at most 500 bytes")
	}
	for _, r := range req.Reason {
		if unicode.IsControl(r) {
			return errors.New("reason must not contain control characters")
		}
	}
	return nil
}

type RetiredReview struct {
	Key     string `json:"key"`
	Variant string `json:"variant"`
	Digest  string `json:"digest"`
	Kind    string `json:"kind"`
}

type RetireResponse struct {
	SchemaVersion int             `json:"schemaVersion"`
	Retired       []RetiredReview `json:"retired"`
	Reason        string          `json:"reason"`
}

type Item struct {
	Project         string            `json:"project"`
	ProjectID       string            `json:"projectId"`
	Branch          string            `json:"branch"`
	Thread          string            `json:"thread,omitempty"`
	Key             string            `json:"key"`
	Variant         string            `json:"variant"`
	Dims            map[string]string `json:"dims,omitempty"`
	Meta            map[string]string `json:"meta,omitempty"`
	Group           string            `json:"group"`
	Digest          string            `json:"digest"`
	Media           string            `json:"media,omitempty"`
	Status          string            `json:"status"`
	ChangedFraction float64           `json:"changedFraction,omitempty"`
	Incomparable    string            `json:"incomparable,omitempty"`
	Changes         []string          `json:"changes,omitempty"`
	ShotURL         string            `json:"shotUrl"`
	BaselineURL     string            `json:"baselineUrl,omitempty"`
	DiffURL         string            `json:"diffUrl,omitempty"`
	TS              time.Time         `json:"ts"`
	Steps           []Step            `json:"steps,omitempty"`
}

// Step names its key as well as its digest, because two steps of a flow can show
// identical pixels and are still two reviews.
type Step struct {
	Key      string `json:"key"`
	Digest   string `json:"digest"`
	Media    string `json:"media,omitempty"`
	ThumbURL string `json:"thumbUrl,omitempty"`
}

type Server struct {
	// Serialize ledger writes so a verdict cannot land between a withdrawal's check and append.
	ledger  sync.Mutex
	mux     sync.Mutex
	clients map[chan Item]struct{}
	// trustedUser names the one tailnet login allowed to review from another device (remote.go).
	trustedUser func() string
	pending     pendingCounts
}

const pendingRefresh = time.Hour

type pendingCounts struct {
	mu     sync.Mutex
	byID   map[string]int
	loaded bool
}

func (c *pendingCounts) loadLocked() error {
	ids, err := store.ProjectIDs()
	if err != nil {
		return err
	}
	byID := make(map[string]int, len(ids))
	for _, id := range ids {
		n, err := PendingCountFor(id)
		if err != nil {
			return err
		}
		byID[id] = n
	}
	c.byID, c.loaded = byID, true
	return nil
}

func (c *pendingCounts) sumLocked() int {
	total := 0
	for _, n := range c.byID {
		total += n
	}
	return total
}

func (c *pendingCounts) total() (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded {
		if err := c.loadLocked(); err != nil {
			return 0, err
		}
	}
	return c.sumLocked(), nil
}

func (c *pendingCounts) touched(project string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded {
		if err := c.loadLocked(); err != nil {
			fmt.Fprintln(os.Stderr, "vision: count pending:", err)
			return
		}
	} else if n, err := PendingCountFor(project); err == nil {
		c.byID[project] = n
	} else {
		fmt.Fprintln(os.Stderr, "vision: count pending:", err)
		return
	}
	if err := store.WritePending(c.sumLocked()); err != nil {
		fmt.Fprintln(os.Stderr, "vision: write pending count:", err)
	}
}

func (c *pendingCounts) reload() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.loadLocked(); err != nil {
		fmt.Fprintln(os.Stderr, "vision: count pending:", err)
		return
	}
	if err := store.WritePending(c.sumLocked()); err != nil {
		fmt.Fprintln(os.Stderr, "vision: write pending count:", err)
	}
}

func New() *Server {
	return &Server{clients: make(map[chan Item]struct{}), trustedUser: readTrustedUser}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.gallery)
	mux.HandleFunc("GET /p/{project}", s.gallery)
	mux.HandleFunc("GET /p/{project}/b/{branch...}", s.gallery)
	mux.HandleFunc("GET /p/{project}/t/{thread}", s.gallery)
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("GET /api/queue", s.queue)
	mux.HandleFunc("POST /api/snap", s.snap)
	mux.HandleFunc("POST /api/verdict", s.verdict)
	mux.HandleFunc("POST /api/withdraw", s.withdraw)
	mux.HandleFunc("POST /api/retire", s.retire)
	mux.HandleFunc("GET /media/{kind}/{project}/{digest}", s.media)
	mux.HandleFunc("GET /media/icon/{project}", s.projectIcon)
	mux.HandleFunc("GET /events", s.events)
	mux.HandleFunc("GET /manifest.webmanifest", asset("application/manifest+json"))
	mux.HandleFunc("GET /icon.svg", asset("image/svg+xml"))
	for _, png := range []string{"/icon-180.png", "/icon-192.png", "/icon-512.png"} {
		mux.HandleFunc("GET "+png, asset("image/png"))
	}
	return mux
}

func (s *Server) ListenAndServe() error {
	lock, err := store.LockDaemon()
	if err != nil {
		return err
	}
	defer lock.Close()
	// Only the daemon owns retention. CLI reads must never sweep another session's
	// state, and handler-only callers (including tests) must not start background work.
	sweep := func(now time.Time) {
		removed, err := store.SweepSessionState(now, store.SessionStateMaxAge)
		if removed > 0 {
			fmt.Fprintf(os.Stderr, "vision: removed %d expired session state files\n", removed)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "vision: session state sweep:", err)
		}
	}
	sweep(time.Now())
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	done := make(chan struct{})
	defer close(done)
	s.pending.reload()
	refresh := time.NewTicker(pendingRefresh)
	defer refresh.Stop()
	go func() {
		for {
			select {
			case <-refresh.C:
				s.pending.reload()
			case <-done:
				return
			}
		}
	}()
	go func() {
		for {
			select {
			case now := <-ticker.C:
				sweep(now)
			case <-done:
				return
			}
		}
	}()
	return http.ListenAndServe(Address, s.guard(s.Handler()))
}

// asset serves one embedded home-screen file by its request path.
func asset(contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := gallery.Assets.ReadFile(strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Write(data)
	}
}

func (s *Server) gallery(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(gallery.HTML)
}

func (s *Server) snap(w http.ResponseWriter, r *http.Request) {
	var req SnapRequest
	if !decode(w, r, &req) {
		return
	}
	if !projectIDPattern.MatchString(req.Project.ID) {
		problem(w, http.StatusBadRequest, errors.New("invalid project id"))
		return
	}
	if err := store.ParseKey(req.Key); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	if err := store.ParseVariant(req.Variant); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	if err := store.ValidateMedia(req.Media); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	data, err := base64.StdEncoding.DecodeString(req.PNG)
	if err != nil {
		problem(w, http.StatusBadRequest, errors.New("invalid file encoding"))
		return
	}
	if !matchesMedia(req.Media, data) {
		media := req.Media
		if media == "" {
			media = "image/png"
		}
		problem(w, http.StatusBadRequest, fmt.Errorf("file is not %s", media))
		return
	}
	digest := diff.Digest(data)
	s.ledger.Lock()
	defer s.ledger.Unlock()
	record := store.Snap{SchemaVersion: store.SchemaVersion, TS: time.Now().UTC(), Project: req.Project.Name, Key: req.Key, Variant: req.Variant, Dims: req.Dims, Meta: req.Meta, Digest: digest, Media: req.Media, Branch: req.Project.Branch, SHA: req.Project.SHA, Dirty: req.Project.Dirty, Worktree: req.Project.Worktree, Session: req.Session, Thread: req.Thread, Note: req.Note, Conditions: req.Capture}
	if req.Media == "" || req.Media == "image/png" {
		if err := store.WriteElements(req.Project.ID, digest, req.Elements); err != nil {
			problem(w, http.StatusInternalServerError, err)
			return
		}
	}
	if err := store.AppendSnap(req.Project.ID, record, data); err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	s.pending.touched(req.Project.ID)
	snaps, err := store.Snaps(req.Project.ID)
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	closed, err := store.Closed(req.Project.ID, snaps)
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	item, pending, err := makeItem(req.Project.ID, req.Project.Name, record)
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	// Say why a shot was not queued: a caller whose output went nowhere (a loop into
	// /dev/null) otherwise reads "archived" as a lost snap. makeItem only declines a shot
	// whose bytes match the approved baseline; closed means this exact shot already has a
	// verdict or was withdrawn.
	response := map[string]any{"schemaVersion": 1, "digest": digest, "item": item, "warning": variantWarning(req.Project.ID, req.Key, req.Variant)}
	switch {
	case !pending:
		response["reason"] = "baseline"
	case closed[record.Review()]:
		response["reason"] = "reviewed"
		pending = false
	}
	if pending {
		s.publish(item)
	}
	response["queued"] = pending
	writeJSON(w, http.StatusCreated, response)
}

func (s *Server) verdict(w http.ResponseWriter, r *http.Request) {
	var req VerdictRequest
	if !decode(w, r, &req) {
		return
	}
	if !projectIDPattern.MatchString(req.Project) {
		problem(w, http.StatusBadRequest, errors.New("invalid project id"))
		return
	}
	// ReadElements opens shots/<digest>.json, and CopyBaseline also opens a file by digest.
	// An unchecked digest permits path traversal on this unauthenticated endpoint.
	if !digestPattern.MatchString(req.Digest) {
		problem(w, http.StatusBadRequest, errors.New("invalid digest"))
		return
	}
	// These are trust-boundary caps on an unauthenticated local endpoint, not product limits.
	if len(req.Regions) > 50 {
		problem(w, http.StatusBadRequest, errors.New("at most 50 regions are allowed"))
		return
	}
	for i := range req.Regions {
		region := &req.Regions[i]
		if region.Tone != "issue" && region.Tone != "praise" && region.Tone != "question" {
			problem(w, http.StatusBadRequest, errors.New("region tone must be issue, praise or question"))
			return
		}
		region.Text = strings.TrimSpace(region.Text)
		if region.Text == "" || utf8.RuneCountInString(region.Text) > 2000 {
			problem(w, http.StatusBadRequest, errors.New("region text must be non-empty and at most 2000 runes"))
			return
		}
		if region.X < 0 || region.Y < 0 || region.W < 0 || region.H < 0 {
			problem(w, http.StatusBadRequest, errors.New("region coordinates and dimensions must be non-negative"))
			return
		}
		if region.T != nil && (*region.T < 0 || math.IsNaN(*region.T) || math.IsInf(*region.T, 0)) {
			problem(w, http.StatusBadRequest, errors.New("region time must be non-negative and finite"))
			return
		}
		region.Element = ""
	}
	if req.Verdict != "ok" && req.Verdict != "flag" {
		problem(w, http.StatusBadRequest, errors.New("verdict must be ok or flag"))
		return
	}
	s.ledger.Lock()
	defer s.ledger.Unlock()
	// Naming a mark is optional context, so a missing or unreadable snapshot must never
	// fail a verdict the human already gave.
	if len(req.Regions) > 0 {
		elements, err := store.ReadElements(req.Project, req.Digest)
		if err == nil {
			snaps, err := store.Snaps(req.Project)
			if err == nil {
				for i := len(snaps) - 1; i >= 0; i-- {
					if snaps[i].Digest != req.Digest {
						continue
					}
					for j := range req.Regions {
						if req.Regions[j].T == nil {
							req.Regions[j].Element = resolve(elements, req.Regions[j], snaps[i].Conditions.DPR)
						}
					}
					break
				}
			}
		}
	}
	rendered := render(strings.TrimSpace(req.Note), req.Regions)
	if req.Verdict == "flag" && rendered == "" {
		problem(w, http.StatusBadRequest, errors.New("flag requires a note"))
		return
	}
	note := store.Note{SchemaVersion: store.SchemaVersion, TS: time.Now().UTC(), Key: req.Key, Variant: req.Variant, Digest: req.Digest, Verdict: req.Verdict, Note: rendered, Regions: req.Regions}
	if err := store.AppendNote(req.Project, note); err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	s.pending.touched(req.Project)
	if req.Verdict == "ok" {
		snaps, err := store.Snaps(req.Project)
		if err != nil {
			problem(w, http.StatusInternalServerError, err)
			return
		}
		media := ""
		for i := len(snaps) - 1; i >= 0; i-- {
			if snaps[i].Key == req.Key && snaps[i].Variant == req.Variant && snaps[i].Digest == req.Digest {
				media = snaps[i].Media
				break
			}
		}
		if err := store.CopyBaselineMedia(req.Project, req.Key, req.Variant, req.Digest, media); err != nil {
			problem(w, http.StatusInternalServerError, err)
			return
		}
	}
	// Approving is the moment a shot stops being the baseline, so it is the moment old
	// shots become reclaimable. A failed prune costs disk and nothing else, so it must
	// never fail a verdict the human already gave.
	_ = store.Prune(req.Project)
	writeJSON(w, http.StatusCreated, note)
}

func (s *Server) withdraw(w http.ResponseWriter, r *http.Request) {
	var req WithdrawRequest
	if !decode(w, r, &req) {
		return
	}
	if !projectIDPattern.MatchString(req.Project) {
		problem(w, http.StatusBadRequest, errors.New("invalid project id"))
		return
	}
	if err := store.ParseKey(req.Key); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	if err := validateVariantFilter(req.Variant, req.Dims); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	if req.Dims == nil && req.Variant == "" {
		problem(w, http.StatusBadRequest, store.ParseVariant(req.Variant))
		return
	}
	if req.Thread == "" {
		problem(w, http.StatusBadRequest, errors.New("thread must not be empty"))
		return
	}
	s.ledger.Lock()
	defer s.ledger.Unlock()
	snaps, err := store.Snaps(req.Project)
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	closed, err := store.Closed(req.Project, snaps)
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	var pending []store.Snap
	variants := make(map[string]bool)
	seen := make(map[string]bool)
	for _, snap := range snaps {
		if snap.Key != req.Key || snap.ThreadID() != req.Thread || closed[snap.Review()] || !matchesVariant(snap.Variant, req.Variant, req.Dims) {
			continue
		}
		variants[snap.Variant] = true
		id := store.ReviewID(snap.Key, snap.Variant, snap.Digest)
		if !seen[id] {
			pending = append(pending, snap)
			seen[id] = true
		}
	}
	if len(variants) > 1 {
		var sorted []string
		for variant := range variants {
			sorted = append(sorted, variant)
		}
		sort.Strings(sorted)
		problem(w, http.StatusConflict, fmt.Errorf("%s matches several pending variants on this thread: %s; pass --as with one", req.Key, strings.Join(sorted, ", ")))
		return
	}
	if len(pending) == 0 {
		flags, err := store.OpenFlags(req.Project, req.Thread)
		if err != nil {
			problem(w, http.StatusInternalServerError, err)
			return
		}
		tail := openHere(snaps, closed, flags, req.Thread, func(key string) bool { return key == req.Key })
		problem(w, http.StatusNotFound, fmt.Errorf("nothing pending for %s on this thread%s", filterTarget(req.Key, req.Variant, req.Dims), tail))
		return
	}
	req.Variant = pending[0].Variant
	digests := make([]string, 0, len(pending))
	defer s.pending.touched(req.Project)
	for _, snap := range pending {
		withdrawal := store.Withdrawal{SchemaVersion: store.SchemaVersion, TS: time.Now().UTC(), Key: req.Key, Variant: req.Variant, Digest: snap.Digest, Session: req.Session, Thread: req.Thread}
		if err := store.AppendWithdrawal(req.Project, withdrawal); err != nil {
			problem(w, http.StatusInternalServerError, err)
			return
		}
		digests = append(digests, snap.Digest)
	}
	_ = store.Prune(req.Project)
	for _, snap := range pending {
		name := snap.Project
		if name == "" {
			name = ProjectName(req.Project)
		}
		s.publish(Item{ProjectID: req.Project, Project: name, Thread: req.Thread, Key: req.Key, Variant: req.Variant, Digest: snap.Digest, Status: "withdrawn"})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"schemaVersion": store.SchemaVersion, "withdrawn": digests})
}

func (s *Server) retire(w http.ResponseWriter, r *http.Request) {
	var req RetireRequest
	if !decode(w, r, &req) {
		return
	}
	if !projectIDPattern.MatchString(req.Project) {
		problem(w, http.StatusBadRequest, errors.New("invalid project id"))
		return
	}
	if err := req.ValidateTarget(); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	if req.Thread == "" {
		problem(w, http.StatusBadRequest, errors.New("thread must not be empty"))
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	s.ledger.Lock()
	defer s.ledger.Unlock()
	snaps, err := store.Snaps(req.Project)
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	closed, err := store.Closed(req.Project, snaps)
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	// Retirement closes every open flagged digest; OpenFlags exposes only the newest per pair.
	notes, err := store.Notes(req.Project)
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	withdrawals, err := store.Withdrawals(req.Project)
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	matching := make(map[[2]string]store.Snap)
	snapped := make(map[string]bool)
	latestSnap := make(map[[2]string]time.Time)
	retiredAt := make(map[[2]string]time.Time)
	withdrawn := make(map[string]bool)
	seen := make(map[string]bool)
	for _, withdrawal := range withdrawals {
		if withdrawal.Thread == req.Thread {
			withdrawn[store.ReviewID(withdrawal.Key, withdrawal.Variant, withdrawal.Digest)] = true
			pair := [2]string{withdrawal.Key, withdrawal.Variant}
			if ts, ok := retiredAt[pair]; withdrawal.Reason != "" && (!ok || withdrawal.TS.After(ts)) {
				retiredAt[pair] = withdrawal.TS
			}
		}
	}
	var retired []RetiredReview
	for _, snap := range snaps {
		if snap.ThreadID() != req.Thread || !matchesVariant(snap.Variant, req.Variant, req.Dims) {
			continue
		}
		if match, _ := path.Match(req.Pattern, snap.Key); !match {
			continue
		}
		id := store.ReviewID(snap.Key, snap.Variant, snap.Digest)
		snapped[id] = true
		pair := [2]string{snap.Key, snap.Variant}
		if ts, ok := latestSnap[pair]; !ok || !snap.TS.Before(ts) {
			matching[pair] = snap
			latestSnap[pair] = snap.TS
		}
		if !closed[snap.Review()] && !seen[id] {
			retired = append(retired, RetiredReview{Key: snap.Key, Variant: snap.Variant, Digest: snap.Digest, Kind: "pending"})
			seen[id] = true
		}
	}
	if len(matching) == 0 {
		entries := make(map[string]bool)
		for _, snap := range snaps {
			if snap.ThreadID() != req.Thread {
				continue
			}
			if match, _ := path.Match(req.Pattern, snap.Key); match {
				entries[snap.Key+"@"+snap.Variant] = true
			}
		}
		var sorted []string
		for entry := range entries {
			sorted = append(sorted, entry)
		}
		sort.Strings(sorted)
		const limit = 10
		if len(sorted) > limit {
			sorted = append(sorted[:limit], fmt.Sprintf("and %d more", len(sorted)-limit))
		}
		tail := ""
		if len(sorted) != 0 {
			tail = "; snapped here: " + strings.Join(sorted, ", ")
		}
		problem(w, http.StatusNotFound, fmt.Errorf("nothing matches %s on this thread%s", filterTarget(req.Pattern, req.Variant, req.Dims), tail))
		return
	}
	for _, flag := range notes {
		// A newer snap already closed flags raised before it, matching OpenFlags.
		if ts, ok := latestSnap[[2]string{flag.Key, flag.Variant}]; ok && ts.After(flag.TS) {
			continue
		}
		id := store.ReviewID(flag.Key, flag.Variant, flag.Digest)
		if flag.Verdict == "flag" && snapped[id] && !withdrawn[id] && !seen[id] {
			retired = append(retired, RetiredReview{Key: flag.Key, Variant: flag.Variant, Digest: flag.Digest, Kind: "flag"})
			seen[id] = true
		}
	}
	// Record retirement even when a human verdict or plain discard already closed the pair.
	for pair, snap := range matching {
		id := store.ReviewID(snap.Key, snap.Variant, snap.Digest)
		if ts, ok := retiredAt[pair]; seen[id] || (ok && !ts.Before(snap.TS)) {
			continue
		}
		retired = append(retired, RetiredReview{Key: snap.Key, Variant: snap.Variant, Digest: snap.Digest, Kind: "closed"})
	}
	if len(retired) == 0 {
		problem(w, http.StatusNotFound, fmt.Errorf("%s is already retired on this thread", filterTarget(req.Pattern, req.Variant, req.Dims)))
		return
	}
	defer s.pending.touched(req.Project)
	for _, review := range retired {
		withdrawal := store.Withdrawal{SchemaVersion: store.SchemaVersion, TS: time.Now().UTC(), Key: review.Key, Variant: review.Variant, Digest: review.Digest, Session: req.Session, Thread: req.Thread, Reason: req.Reason}
		if err := store.AppendWithdrawal(req.Project, withdrawal); err != nil {
			problem(w, http.StatusInternalServerError, err)
			return
		}
	}
	_ = store.Prune(req.Project)
	for _, review := range retired {
		name := matching[[2]string{review.Key, review.Variant}].Project
		if name == "" {
			name = ProjectName(req.Project)
		}
		s.publish(Item{ProjectID: req.Project, Project: name, Thread: req.Thread, Key: review.Key, Variant: review.Variant, Digest: review.Digest, Status: "withdrawn"})
	}
	writeJSON(w, http.StatusCreated, RetireResponse{SchemaVersion: store.SchemaVersion, Retired: retired, Reason: req.Reason})
}

// ponytail: A loose box resolves by its center rather than overlap. Upgrade to
// overlap-weighted scoring if real annotations show misses.
func resolve(elements []store.Element, r store.Region, dpr float64) string {
	if dpr <= 0 {
		dpr = 1
	}
	cx, cy := (float64(r.X)+float64(r.W)/2)/dpr, (float64(r.Y)+float64(r.H)/2)/dpr
	var best *store.Element
	for i := range elements {
		e := &elements[i]
		if !(e.X <= cx && cx < e.X+e.W && e.Y <= cy && cy < e.Y+e.H) {
			continue
		}
		if best == nil || e.W*e.H < best.W*best.H || (e.W*e.H == best.W*best.H && e.Depth > best.Depth) {
			best = e
		}
	}
	if best == nil {
		return ""
	}
	name := []rune(best.Name)
	if len(name) > 60 {
		name = append(name[:60], '.', '.', '.')
	}
	return fmt.Sprintf("%s %q", best.Role, string(name))
}

func render(free string, regions []store.Region) string {
	var lines []string
	if free != "" {
		lines = append(lines, free)
	}
	for i, r := range regions {
		tone := r.Tone
		if r.Flow {
			tone += " (every step)"
		}
		where := fmt.Sprintf("at %d,%d", r.X, r.Y)
		if r.Element != "" && r.T == nil {
			where = "on " + r.Element
		} else if r.W != 0 || r.H != 0 {
			where = fmt.Sprintf("box %d,%d %dx%d", r.X, r.Y, r.W, r.H)
		}
		if r.T != nil {
			seconds := math.Round(math.Mod(*r.T, 60)*10) / 10
			minutes := math.Floor(*r.T/60) + math.Floor(seconds/60)
			where = fmt.Sprintf("%.0f:%04.1f %s", minutes, math.Mod(seconds, 60), where)
		}
		lines = append(lines, fmt.Sprintf("[%d] %s %s: %s", i+1, tone, where, strings.ReplaceAll(r.Text, "\n", "\n    ")))
	}
	return strings.Join(lines, "\n")
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	pending, err := s.pending.total()
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pending": pending})
}

// PendingCount is the cheap half of Queue: it counts live pending reviews without
// decoding a single PNG. Queue itself runs a full pixel diff per
// item, which is far too expensive for something a status line polls on a timer.
//
// It agrees with Queue because decisions belong to key, variant and digest together.
// Identical content under two keys is two reviews. Only a re-snap of the same key and
// variant with the same digest is already decided by an earlier verdict.
func PendingCount() (int, error) {
	ids, err := store.ProjectIDs()
	if err != nil {
		return 0, err
	}
	pending := 0
	for _, id := range ids {
		n, err := PendingCountFor(id)
		if err != nil {
			return 0, err
		}
		pending += n
	}
	return pending, nil
}

// PendingCountFor counts one project's undecided shots. A review waiting in another repo
// is not this repo's work, so anything that speaks for the current project (a status line,
// `vision status`) counts here rather than through the daemon-wide total.
func PendingCountFor(project string) (int, error) {
	return PendingCountForSession(project, "")
}

// Empty session preserves the project-wide count. Filter before deduplicating because a
// review first captured by another session can still belong to this session as well.
func PendingCountForSession(project, session string) (int, error) {
	thread, err := store.ThreadFor(project, session)
	if err != nil {
		return 0, err
	}
	snaps, err := store.Snaps(project)
	if err != nil {
		return 0, err
	}
	closed, err := store.Closed(project, snaps)
	if err != nil {
		return 0, err
	}
	pending, seen := 0, make(map[string]bool)
	for _, snap := range snaps {
		if session != "" && snap.ThreadID() != thread {
			continue
		}
		review := store.ReviewID(snap.Key, snap.Variant, snap.Digest)
		if closed[snap.Review()] || seen[review] {
			continue
		}
		seen[review] = true
		if !store.HasShot(project, snap) {
			continue
		}
		pending++
	}
	return pending, nil
}

func (s *Server) queue(w http.ResponseWriter, _ *http.Request) {
	items, err := Queue()
	if err != nil {
		problem(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func Queue() ([]Item, error) {
	ids, err := store.ProjectIDs()
	if err != nil {
		return nil, err
	}
	var items []Item
	seen := make(map[string]bool)
	for _, id := range ids {
		snaps, err := store.Snaps(id)
		if err != nil {
			return nil, err
		}
		closed, err := store.Closed(id, snaps)
		if err != nil {
			return nil, err
		}
		name := id[:min(8, len(id))]
		for _, snap := range snaps {
			review := store.ReviewID(snap.Key, snap.Variant, snap.Digest)
			if closed[snap.Review()] || seen[id+"@"+review] {
				continue
			}
			seen[id+"@"+review] = true
			// A record whose picture is gone cannot be reviewed, and one such record must
			// not take down every other project's queue with it, so it is skipped here and
			// in the pending count alike.
			if !store.HasShot(id, snap) {
				continue
			}
			if snap.Project != "" {
				name = snap.Project
			}
			item, pending, err := makeItem(id, name, snap)
			if err != nil {
				return nil, err
			}
			if pending {
				items = append(items, item)
			}
		}
	}
	newest := make(map[string]time.Time)
	for _, item := range items {
		if item.TS.After(newest[item.Group]) {
			newest[item.Group] = item.TS
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Group != items[j].Group {
			if newest[items[i].Group].Equal(newest[items[j].Group]) {
				return items[i].Group < items[j].Group
			}
			return newest[items[i].Group].After(newest[items[j].Group])
		}
		if items[i].Variant != items[j].Variant {
			return items[i].Variant < items[j].Variant
		}
		return items[i].TS.After(items[j].TS)
	})
	attachSteps(items)
	return items, nil
}

func makeItem(project, name string, snap store.Snap) (Item, bool, error) {
	// Dimensions are read back out of the variant rather than out of snap.Dims, even though
	// the two are identical by construction. The variant is what actually chose the baseline
	// this shot is measured against, so anything else on screen would let a reviewer read one
	// set of dimensions while the comparison used another.
	item := Item{Project: name, ProjectID: project, Branch: snap.Branch, Thread: snap.ThreadID(), Key: snap.Key, Variant: snap.Variant, Dims: store.DecodeVariant(snap.Variant), Meta: snap.Meta, Group: project + "/" + snap.Key, Digest: snap.Digest, Media: snap.Media, Status: "new", ShotURL: mediaURL("shot", project, snap.Digest, snap.Media), TS: snap.TS}
	baseline, err := store.BaselinePathMedia(project, snap.Key, snap.Variant, snap.Media)
	if err != nil {
		return Item{}, false, err
	}
	b, err := os.ReadFile(baseline)
	if errors.Is(err, os.ErrNotExist) {
		return item, true, nil
	}
	if err != nil {
		return Item{}, false, err
	}
	query := "?key=" + url.QueryEscape(snap.Key) + "&variant=" + url.QueryEscape(snap.Variant)
	video := snap.Media == "video/mp4" || snap.Media == "video/webm"
	if video {
		query += "&media=" + url.QueryEscape(snap.Media)
	}
	item.BaselineURL = mediaURL("baseline", project, snap.Digest, "") + query
	if diff.Digest(b) == snap.Digest {
		return item, false, nil
	}
	item.Status = "changed"
	// Videos have no capture conditions or pixel comparison, only content identity.
	if video {
		return item, true, nil
	}
	shot, err := os.ReadFile(mustShotPath(project, snap.Digest))
	if err != nil {
		return Item{}, false, err
	}
	baseSnap, ok := baselineRecord(project, snap.Key, snap.Variant, snap.Media)
	if ok {
		if err := diff.Comparable(baseSnap.Conditions, snap.Conditions); err != nil {
			item.Incomparable = err.Error()
			return item, true, nil
		}
	}
	_, fraction, err := diff.PNG(b, shot)
	if err != nil {
		item.Incomparable = err.Error()
		return item, true, nil
	}
	if ok {
		item.Changes = diff.Changes(baseSnap.Conditions, snap.Conditions, b, shot)
	} else {
		item.Changes = diff.Changes(store.Conditions{}, store.Conditions{}, b, shot)
	}
	item.ChangedFraction = fraction
	item.DiffURL = mediaURL("diff", project, snap.Digest, "") + query
	return item, true, nil
}

func baselineRecord(project, key, variant, media string) (store.Snap, bool) {
	snaps, _ := store.Snaps(project)
	notes, _ := store.Notes(project)
	want, err := store.MediaExtension(media)
	if err != nil {
		return store.Snap{}, false
	}
	approved := make(map[string]bool)
	for _, n := range notes {
		if n.Verdict == "ok" && n.Key == key && n.Variant == variant {
			approved[store.ReviewID(n.Key, n.Variant, n.Digest)] = true
		}
	}
	for i := len(snaps) - 1; i >= 0; i-- {
		ext, err := store.MediaExtension(snaps[i].Media)
		if err == nil && ext == want && approved[store.ReviewID(snaps[i].Key, snaps[i].Variant, snaps[i].Digest)] {
			return snaps[i], true
		}
	}
	return store.Snap{}, false
}

func attachSteps(items []Item) {
	for i := range items {
		base := strings.Split(items[i].Key, "#")[0]
		for _, candidate := range items {
			if strings.Split(candidate.Key, "#")[0] == base && strings.Contains(candidate.Key, "#") && candidate.Variant == items[i].Variant {
				items[i].Steps = append(items[i].Steps, Step{Key: candidate.Key, Digest: candidate.Digest, Media: candidate.Media, ThumbURL: candidate.ShotURL})
			}
		}
	}
}

func (s *Server) projectIcon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "max-age=300")
	// SVGs can also be opened as documents, so sandbox them on the gallery's origin.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	project := r.PathValue("project")
	if !projectIDPattern.MatchString(project) {
		http.NotFound(w, r)
		return
	}
	snaps, err := store.Snaps(project)
	if err != nil || len(snaps) == 0 {
		http.NotFound(w, r)
		return
	}
	sort.SliceStable(snaps, func(i, j int) bool { return snaps[i].TS.After(snaps[j].TS) })
	name := ""
	var worktrees []string
	seen := make(map[string]bool)
	for _, snap := range snaps {
		if name == "" && snap.Project != "" {
			name = snap.Project
		}
		if snap.Worktree != "" && !seen[snap.Worktree] {
			seen[snap.Worktree] = true
			worktrees = append(worktrees, snap.Worktree)
		}
	}
	if name == "" {
		http.NotFound(w, r)
		return
	}
	path, err := icon.Resolve(name, worktrees)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vision: project icon:", err)
	}
	contentType := ""
	switch strings.ToLower(filepath.Ext(path)) {
	case ".svg":
		contentType = "image/svg+xml"
	case ".ico":
		contentType = "image/x-icon"
	case ".png":
		contentType = "image/png"
	case ".jpg", ".jpeg":
		contentType = "image/jpeg"
	case ".webp":
		contentType = "image/webp"
	default:
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *Server) media(w http.ResponseWriter, r *http.Request) {
	kind, project, digest := r.PathValue("kind"), r.PathValue("project"), r.PathValue("digest")
	media := r.URL.Query().Get("media")
	if err := store.ValidateMedia(media); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	video := media == "video/mp4" || media == "video/webm"
	if kind == "diff" && video {
		http.NotFound(w, r)
		return
	}
	var path string
	var err error
	switch kind {
	case "shot":
		path, err = store.ShotPathMedia(project, digest, media)
	case "baseline", "diff":
		if store.ParseKey(r.URL.Query().Get("key")) != nil || store.ParseVariant(r.URL.Query().Get("variant")) != nil {
			http.NotFound(w, r)
			return
		}
		path, err = store.BaselinePathMedia(project, r.URL.Query().Get("key"), r.URL.Query().Get("variant"), media)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if video {
		f, err := os.Open(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", media)
		// ServeContent handles byte ranges, which Safari needs to play recorded videos.
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return
	}
	data, err := os.ReadFile(path)
	if kind == "diff" && err == nil {
		shot, e := os.ReadFile(mustShotPath(project, digest))
		if e != nil {
			err = e
		} else {
			data, _, err = diff.PNG(data, shot)
		}
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(data)
}

func mustShotPath(project, digest string) string { p, _ := store.ShotPath(project, digest); return p }
func mediaURL(kind, project, digest, media string) string {
	path := "/media/" + kind + "/" + project + "/" + strings.TrimPrefix(digest, "sha256:")
	if media != "" && media != "image/png" {
		path += "?media=" + url.QueryEscape(media)
	}
	return path
}

func variantWarning(project, key, variant string) string {
	snaps, _ := store.Snaps(project)
	for _, snap := range snaps {
		if snap.Key == key && snap.Variant != variant {
			return fmt.Sprintf("%s has existing variant %q, new variant %q", key, snap.Variant, variant)
		}
	}
	return ""
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		problem(w, http.StatusInternalServerError, errors.New("stream unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	ch := make(chan Item, 8)
	s.mux.Lock()
	s.clients[ch] = struct{}{}
	s.mux.Unlock()
	defer func() { s.mux.Lock(); delete(s.clients, ch); s.mux.Unlock() }()
	for {
		select {
		case item := <-ch:
			b, _ := json.Marshal(item)
			fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) publish(item Item) {
	s.mux.Lock()
	defer s.mux.Unlock()
	for ch := range s.clients {
		select {
		case ch <- item:
		default:
		}
	}
}

func matchesMedia(media string, data []byte) bool {
	switch media {
	case "", "image/png":
		return bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n"))
	case "video/mp4":
		return len(data) >= 8 && string(data[4:8]) == "ftyp"
	case "video/webm":
		return bytes.HasPrefix(data, []byte("\x1a\x45\xdf\xa3"))
	default:
		return false
	}
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	// ponytail: Base64 leaves about 15 MB for video; upgrade to a raw, streamed upload endpoint for longer recordings.
	const requestCap = 20 << 20
	r.Body = http.MaxBytesReader(w, r.Body, requestCap)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(dst)
	if err == nil {
		// Read through trailing whitespace so a complete JSON value cannot hide an oversized body.
		var extra any
		err = d.Decode(&extra)
		if errors.Is(err, io.EOF) {
			return true
		}
		if err == nil {
			err = errors.New("request must contain one JSON value")
		}
	}
	var over *http.MaxBytesError
	if errors.As(err, &over) || r.ContentLength > requestCap {
		problem(w, http.StatusRequestEntityTooLarge, errors.New("file over the 20 MB request cap; record shorter or with --scale 0.5"))
	} else {
		problem(w, http.StatusBadRequest, err)
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func problem(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"schemaVersion": 1, "error": err.Error()})
}

func ProjectName(id string) string {
	dir, _ := store.ProjectDir(id)
	snaps, _ := store.ReadJSONL[store.Snap](filepath.Join(dir, "index.jsonl"))
	if len(snaps) > 0 && snaps[len(snaps)-1].Worktree != "" {
		return filepath.Base(snaps[len(snaps)-1].Worktree)
	}
	return id[:min(8, len(id))]
}
