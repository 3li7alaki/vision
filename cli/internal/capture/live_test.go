// The PinchTab contract, checked against a real PinchTab instead of a recorded response. Every
// capture bug so far (950dc85, be2fc87, a845c70, 01433a0) was a wrong assumption about what
// PinchTab returns that the fake on PATH could not see. Opt in, against your own instance:
//
//	eval "$(pt claim --allow-domain 127.0.0.1)" && VISION_LIVE_PINCHTAB=1 go test ./internal/capture -run Live -count=1
//
// A fresh PinchTab drops a viewport set before its first nav (pinchtab 0.15.2), so each case
// navigates, sets the viewport and scheme, then navigates again.
package capture

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const liveFixture = `<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1">
<style>html,body{margin:0;height:300vh;background:#0000ff}header{height:100px;background:#ff0000}
#edge{position:fixed;top:0;right:0;width:24px;height:100vh;background:#00ff00}</style></head>
<body><header></header><div id="edge"></div></body></html>`

type rgb struct{ r, g, b uint8 }

var (
	red   = rgb{255, 0, 0}
	green = rgb{0, 255, 0}
	blue  = rgb{0, 0, 255}
)

func runPinchtab(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "pinchtab", pinchtab(args...)...).CombinedOutput(); err != nil {
		t.Fatalf("pinchtab %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func pixelAt(img image.Image, x, y int) rgb {
	r, g, b, _ := img.At(x, y).RGBA()
	return rgb{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)}
}

func near(a, b rgb) bool {
	d := func(x, y uint8) int {
		if x > y {
			return int(x - y)
		}
		return int(y - x)
	}
	return d(a.r, b.r) <= 8 && d(a.g, b.g) <= 8 && d(a.b, b.b) <= 8
}

func TestLivePinchtabContract(t *testing.T) {
	if os.Getenv("VISION_LIVE_PINCHTAB") != "1" {
		t.Skip("set VISION_LIVE_PINCHTAB=1 with PINCHTAB_SERVER pointing at your own instance")
	}
	if os.Getenv("PINCHTAB_SERVER") == "" {
		t.Fatal("PINCHTAB_SERVER is unset, so this would drive the shared default browser; run pt claim first")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, liveFixture)
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name          string
		width, height int
		dpr           float64
		mobile        bool
		scheme        string
	}{
		{"wider than any pinchtab window", 2600, 900, 1, false, "dark"},
		{"phone at dpr 3", 390, 844, 3, true, "light"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viewport := []string{"set", "viewport", fmt.Sprint(tc.width), fmt.Sprint(tc.height), "--dpr", fmt.Sprint(tc.dpr)}
			if tc.mobile {
				viewport = append(viewport, "--mobile")
			}
			url := fmt.Sprintf("%s/?case=%dx%d", srv.URL, tc.width, tc.height)
			runPinchtab(t, "nav", url)
			runPinchtab(t, viewport...)
			runPinchtab(t, "set", "media", "prefers-color-scheme", tc.scheme)
			runPinchtab(t, "nav", url)

			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			got, err := Take(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			c := got.Conditions
			if c.URL != url || c.Width != tc.width || c.Height != tc.height || c.DPR != tc.dpr || c.Scheme != tc.scheme {
				t.Fatalf("conditions %+v, want url %s, %dx%d at dpr %g, scheme %s", c, url, tc.width, tc.height, tc.dpr, tc.scheme)
			}
			img, err := png.Decode(bytes.NewReader(got.PNG))
			if err != nil {
				t.Fatal(err)
			}
			w, h := img.Bounds().Dx(), img.Bounds().Dy()
			if w != int(float64(tc.width)*tc.dpr) || h != int(float64(tc.height)*tc.dpr) {
				t.Fatalf("image is %dx%d, want the viewport %dx%d at dpr %g", w, h, tc.width, tc.height, tc.dpr)
			}
			for _, probe := range []struct {
				where string
				x, y  int
				want  rgb
			}{
				{"header, top left", 2, 2, red},
				{"page body", w / 2, h * 3 / 4, blue},
				{"fixed right edge, middle", w - 3, h / 2, green},
				{"fixed right edge, bottom", w - 3, h - 3, green},
			} {
				if got := pixelAt(img, probe.x, probe.y); !near(got, probe.want) {
					t.Errorf("%s at (%d,%d) is %v, want %v", probe.where, probe.x, probe.y, got, probe.want)
				}
			}
		})
	}
}
