package fn

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testPNG returns a w×h PNG, red on the left half and blue on the right.
func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if x >= w/2 {
				c = color.RGBA{0, 0, 255, 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func runResize(t *testing.T, params map[string]any) (imageResult, error) {
	t.Helper()
	b, _ := json.Marshal(params)
	raw, err := (&fnImage{}).resize(context.Background(), b)
	if err != nil {
		return imageResult{}, err
	}
	var res imageResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	return res, nil
}

func decodeResultImage(t *testing.T, res imageResult) (image.Image, string) {
	t.Helper()
	var data []byte
	if res.Path != "" {
		b, err := os.ReadFile(res.Path)
		if err != nil {
			t.Fatal(err)
		}
		data = b
	} else {
		b, err := decodeImageString(res.Data)
		if err != nil {
			t.Fatal(err)
		}
		data = b
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return img, format
}

func TestResizeFromFileToFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "in.png")
	if err := os.WriteFile(src, testPNG(t, 200, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "out.jpg")

	res, err := runResize(t, map[string]any{"source": src, "destination": dst, "width": 50})
	if err != nil {
		t.Fatal(err)
	}
	if res.Width != 50 || res.Height != 25 || res.Format != "jpeg" || res.Data != "" {
		t.Errorf("unexpected result %+v", res)
	}
	img, format := decodeResultImage(t, res)
	if format != "jpeg" || img.Bounds().Dx() != 50 || img.Bounds().Dy() != 25 {
		t.Errorf("written %s image is %v", format, img.Bounds())
	}
}

func TestResizeFromDataURLToDataURL(t *testing.T) {
	src := testPNG(t, 100, 200)
	for name, value := range map[string]string{
		"data URL":     "data:image/png;base64," + base64.StdEncoding.EncodeToString(src),
		"plain base64": base64.StdEncoding.EncodeToString(src),
		"unpadded":     base64.RawStdEncoding.EncodeToString(src),
	} {
		t.Run(name, func(t *testing.T) {
			res, err := runResize(t, map[string]any{"value": value, "height": 50})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(res.Data, "data:image/png;base64,") || res.Path != "" {
				t.Fatalf("expected a PNG data URL, got %+v", res)
			}
			img, _ := decodeResultImage(t, res)
			if img.Bounds().Dx() != 25 || img.Bounds().Dy() != 50 {
				t.Errorf("size = %v, want 25x50", img.Bounds())
			}
		})
	}
}

func TestResizeModes(t *testing.T) {
	value := base64.StdEncoding.EncodeToString(testPNG(t, 200, 100))
	cases := map[string][2]int{
		"":        {100, 50}, // fit is the default
		"fit":     {100, 50},
		"fill":    {100, 100},
		"stretch": {100, 100},
	}
	for mode, want := range cases {
		res, err := runResize(t, map[string]any{"value": value, "width": 100, "height": 100, "mode": mode, "format": "png"})
		if err != nil {
			t.Fatalf("%q: %v", mode, err)
		}
		if res.Width != want[0] || res.Height != want[1] {
			t.Errorf("%q: got %dx%d, want %dx%d", mode, res.Width, res.Height, want[0], want[1])
		}
	}

	// fill crops from the center: both halves stay visible
	res, _ := runResize(t, map[string]any{"value": value, "width": 100, "height": 100, "mode": "fill"})
	img, _ := decodeResultImage(t, res)
	if r, _, b, _ := img.At(10, 50).RGBA(); r>>8 < 200 || b>>8 > 50 {
		t.Errorf("left side should be red")
	}
	if r, _, b, _ := img.At(90, 50).RGBA(); b>>8 < 200 || r>>8 > 50 {
		t.Errorf("right side should be blue")
	}
}

func TestResizeFitUpscales(t *testing.T) {
	value := base64.StdEncoding.EncodeToString(testPNG(t, 10, 20))
	res, err := runResize(t, map[string]any{"value": value, "width": 100, "height": 100})
	if err != nil {
		t.Fatal(err)
	}
	if res.Width != 50 || res.Height != 100 {
		t.Errorf("got %dx%d, want 50x100", res.Width, res.Height)
	}
}

func TestResizeErrors(t *testing.T) {
	value := base64.StdEncoding.EncodeToString(testPNG(t, 10, 10))
	cases := map[string]map[string]any{
		"no input":        {"width": 5},
		"both inputs":     {"source": "a.png", "value": value, "width": 5},
		"no size":         {"value": value},
		"negative size":   {"value": value, "width": -1},
		"bad mode":        {"value": value, "width": 5, "height": 5, "mode": "zoom"},
		"bad filter":      {"value": value, "width": 5, "filter": "magic"},
		"bad format":      {"value": value, "width": 5, "format": "webp"},
		"bad extension":   {"value": value, "width": 5, "destination": filepath.Join(t.TempDir(), "x.webp")},
		"bad quality":     {"value": value, "width": 5, "quality": 101},
		"not an image":    {"value": base64.StdEncoding.EncodeToString([]byte("hello")), "width": 5},
		"not base64":      {"value": "data:image/png;base64,***", "width": 5},
		"too large":       {"value": value, "width": 100000, "height": 100000, "mode": "stretch"},
		"missing file":    {"source": filepath.Join(t.TempDir(), "nope.png"), "width": 5},
		"non-base64 data": {"value": "data:image/png,abc", "width": 5},
	}
	for name, params := range cases {
		if _, err := runResize(t, params); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestResizeRegistered(t *testing.T) {
	entry, ok := New("test").Get("image.resize")
	if !ok || entry.Category != FnCategoryImage {
		t.Fatalf("image.resize not registered in the Image category")
	}
}
