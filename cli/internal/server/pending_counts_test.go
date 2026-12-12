package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vision/internal/diff"
	"vision/internal/store"
)

func TestPendingCountsFollowWritesWithoutRescanning(t *testing.T) {
	t.Setenv("VISION_STATE_HOME", t.TempDir())
	var shot bytes.Buffer
	if err := png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	snap := store.Snap{SchemaVersion: 1, TS: time.Now().UTC(), Key: "cart/list", Variant: "default", Digest: diff.Digest(shot.Bytes())}
	for _, id := range []string{a, b} {
		if err := store.AppendSnap(id, snap, shot.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	s := New()
	h := s.Handler()
	health := func() int {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		var out struct{ Pending int }
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("health: %d %s", rec.Code, rec.Body.String())
		}
		return out.Pending
	}
	if n := health(); n != 2 {
		t.Fatalf("first poll: pending=%d, want 2", n)
	}
	body, _ := json.Marshal(VerdictRequest{Project: a, Key: snap.Key, Variant: snap.Variant, Digest: snap.Digest, Verdict: "ok"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/verdict", bytes.NewReader(body)))
	if rec.Code >= 300 {
		t.Fatalf("verdict: %d %s", rec.Code, rec.Body.String())
	}
	if n := health(); n != 1 {
		t.Fatalf("after a verdict: pending=%d, want 1", n)
	}
	if n, ok := store.ReadPending(); !ok || n != 1 {
		t.Fatalf("pending.json: %d %v, want 1", n, ok)
	}
	other := snap
	other.Key = "cart/empty"
	if err := store.AppendSnap(b, other, shot.Bytes()); err != nil {
		t.Fatal(err)
	}
	if n := health(); n != 1 {
		t.Fatalf("a poll rescanned the ledgers: pending=%d, want the in-memory 1", n)
	}
	s.pending.reload()
	if n := health(); n != 2 {
		t.Fatalf("after the hourly reload: pending=%d, want 2", n)
	}
}
