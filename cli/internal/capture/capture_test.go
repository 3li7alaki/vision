package capture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"vision/internal/store"
)

// The --server flag has to come before the subcommand, because it is a global flag: put it
// after and pinchtab rejects it, so a scoped snap fails instead of quietly capturing the
// wrong instance. Unset must add nothing at all, or a box with one agent breaks.
func TestPinchtabScopesToServer(t *testing.T) {
	t.Setenv("PINCHTAB_SERVER", "")
	if got := pinchtab("capture", "--json"); len(got) != 2 || got[0] != "capture" {
		t.Fatalf("unset server changed the args: %v", got)
	}
	t.Setenv("PINCHTAB_SERVER", "http://127.0.0.1:9999")
	got := pinchtab("capture", "--json")
	want := []string{"--server", "http://127.0.0.1:9999", "capture", "--json"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// Capture must pair the image with its complete snapshot without losing server or selector scoping.
func TestCaptureArgs(t *testing.T) {
	for _, server := range []string{"", "http://127.0.0.1:9999"} {
		t.Setenv("PINCHTAB_SERVER", server)
		for _, selector := range []string{"", `footer [data-role="card"]`} {
			for _, whole := range []bool{false, true} {
				want := []string{"capture", "--json"}
				if whole {
					want = append(want, "--beyond-viewport")
				}
				want = append(want, "-o", "shot.png", "--format", "png", "--filter", "all")
				if selector != "" {
					want = append(want, "-s", selector)
				}
				if server != "" {
					want = append([]string{"--server", server}, want...)
				}
				if got := captureArgs("shot.png", selector, whole); !slices.Equal(got, want) {
					t.Errorf("server=%q selector=%q whole=%v: got %v, want %v", server, selector, whole, got, want)
				}
			}
		}
	}
}

// A mark must resolve against the stored crop, so document offsets and clip-relative boxes differ.
func TestElementsCoordinates(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want store.Element
	}{
		{
			name: "document",
			body: `{"image":{"coordinateSpace":"document","clip":null,"viewport":{"h":700,"scrollX":0,"scrollY":300,"w":1000}},"snapshot":{"nodes":[{"role":"button","name":"Withdraw","depth":3,"visible":true,"boundingBox":{"h":40,"w":120,"x":150,"y":560}},{"role":"StaticText","name":"Withdraw","depth":4,"visible":true,"boundingBox":{"h":15,"w":55.5625,"x":182.21875,"y":572.5}}]}}`,
			want: store.Element{Role: "button", Name: "Withdraw", Depth: 3, X: 150, Y: 260, W: 120, H: 40},
		},
		{
			name: "clip",
			body: `{"image":{"coordinateSpace":"clip","clip":{"h":200,"w":400,"x":100,"y":500},"viewport":{"h":700,"scrollX":0,"scrollY":300,"w":1000}},"snapshot":{"nodes":[{"role":"button","name":"Withdraw","depth":3,"visible":true,"boundingBox":{"h":40,"w":120,"x":50,"y":60}}]}}`,
			want: store.Element{Role: "button", Name: "Withdraw", Depth: 3, X: 50, Y: 60, W: 120, H: 40},
		},
		{
			name: "horizontal scroll and fractional boxes",
			body: `{"image":{"coordinateSpace":"document","viewport":{"h":700,"scrollX":100,"scrollY":300,"w":1000}},"snapshot":{"nodes":[{"role":"button","name":" Withdraw ","depth":3,"boundingBox":{"h":40.5,"w":120.25,"x":150.75,"y":560.5}}]}}`,
			want: store.Element{Role: "button", Name: "Withdraw", Depth: 3, X: 50.75, Y: 260.5, W: 120.25, H: 40.5},
		},
		{
			name: "viewport",
			body: `{"image":{"coordinateSpace":"viewport","viewport":{"h":700,"scrollX":100,"scrollY":300,"w":1000}},"snapshot":{"nodes":[{"role":"button","name":"Withdraw","depth":3,"boundingBox":{"h":40,"w":120,"x":50,"y":60}}]}}`,
			want: store.Element{Role: "button", Name: "Withdraw", Depth: 3, X: 50, Y: 60, W: 120, H: 40},
		},
		{
			name: "unknown space",
			body: `{"image":{"coordinateSpace":"other","viewport":{"h":700,"scrollX":100,"scrollY":300,"w":1000}},"snapshot":{"nodes":[{"role":"button","name":"Withdraw","depth":3,"boundingBox":{"h":40,"w":120,"x":50,"y":60}}]}}`,
			want: store.Element{Role: "button", Name: "Withdraw", Depth: 3, X: 50, Y: 60, W: 120, H: 40},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw map[string]any
			if err := json.Unmarshal([]byte(tc.body), &raw); err != nil {
				t.Fatal(err)
			}
			if got := elements(raw); !slices.Equal(got, []store.Element{tc.want}) {
				t.Fatalf("elements = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// Invisible, unnamed, off-image and text-run nodes cannot identify the control under a mark.
func TestElementsFiltersNodes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		space string
		node  string
		keep  bool
	}{
		{"scrolled out", "document", `{"role":"button","name":"Withdraw","boundingBox":{"x":150,"y":200,"w":120,"h":40}}`, false},
		{"right edge", "viewport", `{"name":"Outside","boundingBox":{"x":1000,"y":0,"w":10,"h":10}}`, false},
		{"bottom edge", "viewport", `{"name":"Outside","boundingBox":{"x":0,"y":700,"w":10,"h":10}}`, false},
		{"left edge", "viewport", `{"name":"Outside","boundingBox":{"x":-10,"y":0,"w":10,"h":10}}`, false},
		{"top edge", "viewport", `{"name":"Outside","boundingBox":{"x":0,"y":-10,"w":10,"h":10}}`, false},
		{"partly visible", "viewport", `{"name":"Partly visible","boundingBox":{"x":-5,"y":-5,"w":10,"h":10}}`, true},
		{"outside clip", "clip", `{"name":"Outside","boundingBox":{"x":400,"y":0,"w":10,"h":10}}`, false},
		{"hidden", "viewport", `{"name":"Hidden","visible":false,"boundingBox":{"x":0,"y":0,"w":10,"h":10}}`, false},
		{"missing box", "viewport", `{"name":"Missing"}`, false},
		{"zero width", "viewport", `{"name":"Empty","boundingBox":{"x":0,"y":0,"w":0,"h":10}}`, false},
		{"negative height", "viewport", `{"name":"Empty","boundingBox":{"x":0,"y":0,"w":10,"h":-10}}`, false},
		{"blank name", "viewport", `{"name":" \t ","boundingBox":{"x":0,"y":0,"w":10,"h":10}}`, false},
		{"static text", "viewport", `{"role":"StaticText","name":"Withdraw","boundingBox":{"x":0,"y":0,"w":10,"h":10}}`, false},
		{"inline text", "viewport", `{"role":"InlineTextBox","name":"Withdraw","boundingBox":{"x":0,"y":0,"w":10,"h":10}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw map[string]any
			body := `{"image":{"coordinateSpace":"` + tc.space + `","viewport":{"w":1000,"h":700,"scrollY":300},"clip":{"x":100,"y":500,"w":400,"h":200}},"snapshot":{"nodes":[` + tc.node + `]}}`
			if err := json.Unmarshal([]byte(body), &raw); err != nil {
				t.Fatal(err)
			}
			got := elements(raw)
			if tc.keep {
				if len(got) != 1 || got[0].X != -5 || got[0].Y != -5 || got[0].W != 10 || got[0].H != 10 {
					t.Fatalf("partly visible box was lost or clipped: %#v", got)
				}
			} else if got != nil {
				t.Fatalf("kept an unusable node: %#v", got)
			}
		})
	}
}

// Older captures without accessibility data must still return their picture successfully.
func TestElementsMissingSnapshot(t *testing.T) {
	for _, body := range []string{
		`{"image":{"viewport":{"w":1000,"h":700}}}`,
		`{"image":{"viewport":{"w":1000,"h":700}},"snapshot":{}}`,
		`{"image":{"viewport":{"w":1000,"h":700}},"snapshot":{"nodes":null}}`,
		`{"image":{"viewport":{"w":1000,"h":700}},"snapshot":{"nodes":[]}}`,
	} {
		var raw map[string]any
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			t.Fatal(err)
		}
		if got := elements(raw); got != nil {
			t.Fatalf("elements(%s) = %#v, want nil", body, got)
		}
	}
}

// The shape here is a verbatim trim of a real pinchtab capture response, so this test
// fails if pinchtab moves the fields or if someone reintroduces a guessed field name.
// A conditions block that silently parses to zeroes turns the conditions guard into a
// no-op that compares 0 against 0 and approves every mismatched diff.
func TestConditionsFromRealPinchtabResponse(t *testing.T) {
	var raw map[string]any
	body := `{"capturedAt":"2026-08-10T21:30:26.923059Z","status":"ok","title":"vision",
	  "url":"http://127.0.0.1:4747/","tabId":"77F6347DCF04763782F11997C3E80F4A",
	  "image":{"coordinateSpace":"viewport","devicePixelRatio":1,"format":"png",
	  "viewport":{"h":721,"scrollX":0,"scrollY":0,"w":1536}}}`
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	got := conditions(raw)
	if got.Width != 1536 || got.Height != 721 || got.DPR != 1 || got.URL != "http://127.0.0.1:4747/" {
		t.Fatalf("unexpected conditions: %#v", got)
	}
}

// Shape verified live: `pinchtab eval <expr> --json` answers {"result": true}. An
// unparseable answer must yield "" so the guard refuses the diff, never "light" by default,
// which would silently call a dark page light and let a scheme flip through.
func TestSchemeFrom(t *testing.T) {
	cases := map[string]string{
		`{"result": true}`:    "dark",
		`{"result": false}`:   "light",
		`{"result": null}`:    "",
		`{"error": "no tab"}`: "",
		`not json`:            "",
	}
	for body, want := range cases {
		if got := schemeFrom([]byte(body)); got != want {
			t.Errorf("schemeFrom(%s) = %q, want %q", body, got, want)
		}
	}
}

// The scheme eval must name the tab the capture came from. Riding pinchtab's current-tab
// pointer has been seen answering "tab <id> not found" for a tab that was already gone,
// which records scheme="" and forks the variant instead of diffing it. No tabId in the
// response means no --tab, because an empty one would be rejected outright.
func TestSchemeArgsAimAtTheCapturedTab(t *testing.T) {
	t.Setenv("PINCHTAB_SERVER", "")
	got := schemeArgs("77F6347DCF04763782F11997C3E80F4A")
	if len(got) < 2 || got[len(got)-2] != "--tab" || got[len(got)-1] != "77F6347DCF04763782F11997C3E80F4A" {
		t.Fatalf("scheme eval did not name the tab: %v", got)
	}
	for _, arg := range schemeArgs("") {
		if arg == "--tab" {
			t.Fatal("empty tab id still passed --tab")
		}
	}
}

func TestConditionsReadPinchtabsShape(t *testing.T) {
	var raw map[string]any
	body := `{"url":"http://localhost:3000/checkout","tabId":"T1","image":{"coordinateSpace":"viewport",
	  "devicePixelRatio":2,"viewport":{"w":375,"h":812,"scrollX":0,"scrollY":0}}}`
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	got := conditions(raw)
	want := store.Conditions{Width: 375, Height: 812, DPR: 2, URL: "http://localhost:3000/checkout"}
	if got != want {
		t.Fatalf("conditions = %#v, want %#v", got, want)
	}
}

// fakePinchtab stands in for the CLI: it prints $VISION_TEST_CAPTURE, copies doc to the -o
// path the way pinchtab writes its image, and records its arguments in the returned file.
func fakePinchtab(t *testing.T, doc image.Image) string {
	t.Helper()
	dir := t.TempDir()
	docPath, argsPath := filepath.Join(dir, "doc.png"), filepath.Join(dir, "args")
	f, err := os.Create(docPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, doc); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// A plain capture answers with $VISION_TEST_PLAIN when a test sets it, so a test can make
	// the plain and whole-document responses differ the way pinchtab's do.
	script := "#!/bin/sh\necho \"$@\" >> " + argsPath + "\ncase \"$*\" in *eval*) echo '{\"result\":false}'; exit 0;; esac\ncase \"$*\" in *--beyond-viewport*) body=$VISION_TEST_CAPTURE;; *) body=${VISION_TEST_PLAIN:-$VISION_TEST_CAPTURE};; esac\n" +
		"while [ $# -gt 0 ]; do [ \"$1\" = -o ] && cp " + docPath + " \"$2\"; shift; done\nprintf '%s\\n' \"$body\"\n"
	if err := os.WriteFile(filepath.Join(dir, "pinchtab"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsPath
}

func captureCalls(args []byte) []string {
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(args)), "\n") {
		if strings.HasPrefix(line, "capture ") {
			calls = append(calls, line)
		}
	}
	return calls
}

// A document image whose every pixel encodes its own position, so a crop that lands on the
// wrong rows or columns cannot pass by accident.
func positional(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 7, A: 255})
		}
	}
	return img
}

func TestTakeRefusesBlankTab(t *testing.T) {
	fakePinchtab(t, positional(4, 3))
	for _, body := range []string{
		`{"url":""}`,
		`{"url":"about:blank"}`,
		`{"page":{"url":"about:blank"}}`,
		`{}`,
		`{"url":"http://localhost:3000/cart","image":{"viewport":{"w":4,"h":3}}}`,
	} {
		t.Setenv("VISION_TEST_CAPTURE", body)
		shot, err := Take(context.Background(), "")
		if strings.Contains(body, "localhost") {
			if err != nil || shot.Conditions.URL != "http://localhost:3000/cart" {
				t.Fatalf("valid page rejected: %#v %v", shot, err)
			}
			continue
		}
		for _, want := range []string{"current tab is blank", "capture nothing", "PINCHTAB_SERVER", "navigate first"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Take(%s) = %v, want %q", body, err, want)
			}
		}
	}
}

func TestCaptureErrorWedgeGuidance(t *testing.T) {
	for _, tc := range []struct {
		err    error
		output string
		wedged bool
	}{
		{errors.New("signal: killed"), "", true},
		{context.DeadlineExceeded, "", true},
		{errors.New("exit status 1"), "capture: context deadline exceeded", true},
		{errors.New("exit status 1"), "signal: killed", true},
		{errors.New("executable not found"), "", false},
	} {
		err := captureError(tc.err, []byte(tc.output))
		if !errors.Is(err, tc.err) || !strings.Contains(err.Error(), tc.output) {
			t.Errorf("lost capture cause: %v", err)
		}
		for _, hint := range []string{"browser instance looks wedged, not the page", `pt release && eval "$(pt claim)"`, "navigate again"} {
			if strings.Contains(err.Error(), hint) != tc.wedged {
				t.Errorf("wedged=%v: unexpected hint %q in %v", tc.wedged, hint, err)
			}
		}
	}
	// Exercise the real shell-out error path too, without touching a browser instance.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pinchtab"), []byte("#!/bin/sh\necho 'context deadline exceeded' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := Take(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "browser instance looks wedged") {
		t.Fatalf("Take lost wedge guidance: %v", err)
	}
}

// A plain capture that is exactly the viewport it reports is the shot, taken once and never
// cut: pinchtab main composites the viewport, and its scroll offsets describe the page, not
// rows of this image (cropping at scrollY 50 would refuse a 30x20 image).
func TestTakeKeepsAnExactPlainCapture(t *testing.T) {
	argsPath := fakePinchtab(t, positional(60, 40))
	t.Setenv("VISION_TEST_CAPTURE", `{"url":"http://localhost:3000/cart",
	  "image":{"coordinateSpace":"viewport","devicePixelRatio":2,"viewport":{"w":30,"h":20,"scrollX":5,"scrollY":50}},
	  "snapshot":{"nodes":[{"role":"button","name":"Withdraw","depth":3,"visible":true,"boundingBox":{"x":8,"y":5,"w":12,"h":4}}]}}`)
	shot, err := Take(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(argsPath)
	if lines := captureCalls(args); len(lines) != 1 || strings.Contains(lines[0], "--beyond-viewport") {
		t.Fatalf("want one plain capture, got: %s", args)
	}
	img, err := png.Decode(bytes.NewReader(shot.PNG))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 60 || b.Dy() != 40 {
		t.Fatalf("shot is %v, want the 60x40 device-pixel viewport untouched", b)
	}
	if want := []store.Element{{Role: "button", Name: "Withdraw", Depth: 3, X: 8, Y: 5, W: 12, H: 4}}; !slices.Equal(shot.Elements, want) {
		t.Fatalf("viewport-space boxes were shifted: %#v", shot.Elements)
	}
}

// When the plain capture is the window surface instead (pinchtab 0.15.2: screen scale, any
// window size), Take falls back to a whole-document render and cuts the scrolled viewport
// out of it. A plain capture in a window smaller than the emulated viewport came back with
// the overhang unpainted white, and those shots were approved as baselines before anyone
// noticed.
func TestTakeCutsTheViewportOutOfTheDocument(t *testing.T) {
	argsPath := fakePinchtab(t, positional(40, 100))
	t.Setenv("VISION_TEST_PLAIN", `{"url":"http://localhost:3000/cart",
	  "image":{"coordinateSpace":"viewport","devicePixelRatio":1,"viewport":{"w":30,"h":20,"scrollX":5,"scrollY":50}}}`)
	t.Setenv("VISION_TEST_CAPTURE", `{"url":"http://localhost:3000/cart",
	  "image":{"coordinateSpace":"document","devicePixelRatio":1,"viewport":{"w":30,"h":20,"scrollX":5,"scrollY":50}},
	  "snapshot":{"nodes":[{"role":"button","name":"Withdraw","depth":3,"visible":true,"boundingBox":{"x":8,"y":55,"w":12,"h":4}}]}}`)
	shot, err := Take(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(argsPath)
	lines := captureCalls(args)
	if len(lines) != 2 || strings.Contains(lines[0], "--beyond-viewport") || !strings.Contains(lines[1], "capture --json --beyond-viewport") {
		t.Fatalf("want a plain capture, then a whole-document render: %s", args)
	}
	if !strings.Contains(string(args), "--filter all") {
		t.Fatalf("capture did not ask for the paired snapshot: %s", args)
	}
	if want := []store.Element{{Role: "button", Name: "Withdraw", Depth: 3, X: 3, Y: 5, W: 12, H: 4}}; !slices.Equal(shot.Elements, want) {
		t.Fatalf("Take lost the crop-relative snapshot: %#v", shot.Elements)
	}
	img, err := png.Decode(bytes.NewReader(shot.PNG))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 30 || b.Dy() != 20 {
		t.Fatalf("shot is %v, want the 30x20 viewport", b)
	}
	if r, g, _, _ := img.At(img.Bounds().Min.X, img.Bounds().Min.Y).RGBA(); r>>8 != 5 || g>>8 != 50 {
		t.Fatalf("shot starts at document (%d,%d), want the scroll offset (5,50)", r>>8, g>>8)
	}
}

func TestTakeElementKeepsViewportConditions(t *testing.T) {
	fakePinchtab(t, positional(8, 4))
	t.Setenv("VISION_TEST_CAPTURE", `{"url":"http://localhost:3000/cart",
	  "image":{"coordinateSpace":"clip","devicePixelRatio":1,"clip":{"w":8,"h":4,"x":0,"y":900},
	  "viewport":{"w":390,"h":844,"scrollX":0,"scrollY":0}}}`)
	shot, err := Take(context.Background(), "footer")
	if err != nil {
		t.Fatal(err)
	}
	if c := shot.Conditions; c.Width != 390 || c.Height != 844 || c.Selector != "footer" {
		t.Fatalf("element changed the viewport conditions or lost its selector: %#v", c)
	}
	img, err := png.Decode(bytes.NewReader(shot.PNG))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 8, 4) {
		t.Fatalf("element was cropped to %v", img.Bounds())
	}
}

func TestCropCapture(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, positional(40, 100)); err != nil {
		t.Fatal(err)
	}
	for _, space := range []string{"clip", "viewport", "document", ""} {
		t.Run(space, func(t *testing.T) {
			captureImage := map[string]any{
				"coordinateSpace": space,
				"viewport": map[string]any{
					"w": float64(30), "h": float64(20), "scrollX": float64(5), "scrollY": float64(50),
				},
			}
			out, err := cropCapture(data.Bytes(), captureImage, 1)
			if err != nil {
				t.Fatal(err)
			}
			if space == "clip" {
				if !bytes.Equal(out, data.Bytes()) {
					t.Fatal("already clipped element was cropped or re-encoded")
				}
				return
			}
			img, err := png.Decode(bytes.NewReader(out))
			if err != nil {
				t.Fatal(err)
			}
			if img.Bounds() != image.Rect(0, 0, 30, 20) {
				t.Fatalf("shot is %v, want the viewport", img.Bounds())
			}
			if r, g, _, _ := img.At(0, 0).RGBA(); r>>8 != 5 || g>>8 != 50 {
				t.Fatalf("viewport starts at (%d,%d), want (5,50)", r>>8, g>>8)
			}
		})
	}
}

func TestCropToViewport(t *testing.T) {
	encode := func(img image.Image) []byte {
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	vp := func(w, h, x, y float64) map[string]any {
		return map[string]any{"w": w, "h": h, "scrollX": x, "scrollY": y}
	}

	// Device pixels: a 2x capture of a 10x8 viewport scrolled to (3,4) is the 20x16 block at (6,8).
	out, err := cropToViewport(encode(positional(40, 40)), vp(10, 8, 3, 4), 2)
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(out))
	if b := img.Bounds(); b.Dx() != 20 || b.Dy() != 16 {
		t.Fatalf("2x crop is %v, want 20x16", b)
	}
	if r, g, _, _ := img.At(img.Bounds().Min.X, img.Bounds().Min.Y).RGBA(); r>>8 != 6 || g>>8 != 8 {
		t.Fatalf("2x crop starts at (%d,%d), want (6,8)", r>>8, g>>8)
	}

	// An image that already is the viewport passes through byte for byte.
	exact := encode(positional(10, 8))
	if out, err := cropToViewport(exact, vp(10, 8, 0, 0), 1); err != nil || !bytes.Equal(out, exact) {
		t.Fatalf("exact viewport was re-encoded or refused: %v", err)
	}

	// A capture smaller than the viewport it claims is the half-painted shot: refuse it.
	if _, err := cropToViewport(encode(positional(1280, 576)), vp(1440, 700, 0, 0), 1); err == nil || !strings.Contains(err.Error(), "does not show the whole viewport") {
		t.Fatalf("short capture was not refused: %v", err)
	}
	// No viewport in the response means nothing to cut to.
	if _, err := cropToViewport(exact, map[string]any{}, 1); err == nil || !strings.Contains(err.Error(), "no viewport size") {
		t.Fatalf("missing viewport was not refused: %v", err)
	}
}
