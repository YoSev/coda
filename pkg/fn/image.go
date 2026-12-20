package fn

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/disintegration/imaging"
	"github.com/yosev/coda/internal/utils"
	_ "golang.org/x/image/webp" // registers the WebP decoder with image.Decode
)

// maxImagePixels bounds the size of decoded and produced images, so a small
// but huge-dimensioned file (a "decompression bomb") cannot exhaust memory.
const maxImagePixels = 100_000_000

// defaultJPEGQuality is used when an operation writes a JPEG without a quality.
const defaultJPEGQuality = 90

type fnImage struct {
	category FnCategory
}

// imageInputParameters are the parameters every image function accepts to
// read its input image.
var imageInputParameters = []FnParameter{
	{Name: "source", Description: "The path of the image to read; either source or value is required"},
	{Name: "value", Description: "The image as a data URL (data:image/png;base64,…) or plain base64; either source or value is required"},
}

// imageOutputParameters are the parameters every image function accepts to
// write its resulting image.
var imageOutputParameters = []FnParameter{
	{Name: "destination", Description: "The path to write the image to; without it the image is returned as a data URL"},
	{Name: "format", Description: "The output format; defaults to the destination's extension, else the input's format", Enum: []string{"jpeg", "png", "gif", "tiff", "bmp"}},
	{Name: "quality", Description: "JPEG quality from 1 to 100, default 90", Type: "integer"},
}

func (f *fnImage) init(fn *Fn) {
	fn.register("image.resize", &FnEntry{
		Handler:     f.resize,
		Name:        "Resize image",
		Description: "Resize an image read from a file or a data URL; returns width, height, format and either the written path or a data URL",
		Category:    f.category,
		Parameters: append(append(append([]FnParameter{}, imageInputParameters...),
			FnParameter{Name: "width", Description: "The target width in pixels; omit or 0 to derive it from height, keeping the aspect ratio", Type: "integer"},
			FnParameter{Name: "height", Description: "The target height in pixels; omit or 0 to derive it from width, keeping the aspect ratio", Type: "integer"},
			FnParameter{Name: "mode", Description: "How to treat width and height when both are given: fit inside them keeping the aspect ratio (default), fill them and crop the overflow from the center, or stretch to exactly them", Enum: []string{"fit", "fill", "stretch"}},
			FnParameter{Name: "filter", Description: "The resampling filter, default lanczos", Enum: []string{"lanczos", "catmullrom", "linear", "box", "nearest"}},
		), imageOutputParameters...),
	})
}

// imageInput selects the input image of an image function.
type imageInput struct {
	Source string `json:"source" yaml:"source"`
	Value  string `json:"value" yaml:"value"`
}

// imageOutput says where and how an image function writes its result.
type imageOutput struct {
	Destination string `json:"destination" yaml:"destination"`
	Format      string `json:"format" yaml:"format"`
	Quality     int    `json:"quality" yaml:"quality"`
}

// imageResult is what image functions return.
type imageResult struct {
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Format string `json:"format"`
	// Path is the absolute path of the written file, set with a destination.
	Path string `json:"path,omitempty"`
	// Data is the image as a data URL, set without a destination.
	Data string `json:"data,omitempty"`
}

// loadImage reads and decodes the input image. It returns the decoded image,
// already rotated according to its EXIF orientation, and the name of its
// format as image.Decode reports it ("jpeg", "png", "webp", …).
func loadImage(in imageInput) (image.Image, string, error) {
	var data []byte
	switch {
	case in.Source != "" && in.Value != "":
		return nil, "", errors.New("give either source or value, not both")
	case in.Source != "":
		b, err := os.ReadFile(in.Source)
		if err != nil {
			return nil, "", err
		}
		data = b
	case in.Value != "":
		b, err := decodeImageString(in.Value)
		if err != nil {
			return nil, "", err
		}
		data = b
	default:
		return nil, "", errors.New("missing source or value")
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		if errors.Is(err, image.ErrFormat) {
			return nil, "", unknownImageFormatError(data)
		}
		return nil, "", fmt.Errorf("failed to read image: %w", err)
	}
	if err := checkImageSize(cfg.Width, cfg.Height); err != nil {
		return nil, "", err
	}
	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, "", fmt.Errorf("failed to decode %s image: %w", format, err)
	}
	return img, format, nil
}

// unknownImageFormatError explains why data is not a readable image, with
// its first bytes and a hint for the usual ways the data gets mangled.
func unknownImageFormatError(data []byte) error {
	head := data[:min(len(data), 8)]
	msg := fmt.Sprintf("failed to read image: unknown format (%d bytes, starting with % x)", len(data), head)
	switch {
	case len(data) == 0:
		return errors.New("failed to read image: the image is empty")
	case isBase64Image(data):
		return errors.New(msg + "; the value is base64-encoded twice, e.g. the output of file.read or http.request passed through hash.base64.encode; pass it without encoding it again")
	case bytes.Contains(data[:min(len(data), 16)], []byte{0xEF, 0xBF, 0xBD}):
		return errors.New(msg + "; the binary data was corrupted by being handled as text (e.g. an HTTP response body), which replaces invalid UTF-8 bytes; read the image from a file with source instead")
	default:
		return errors.New(msg + "; supported formats are JPEG, PNG, GIF, TIFF, BMP and WebP")
	}
}

// decodeImageString decodes a data URL (data:…;base64,…) or base64, standard
// or URL-safe, with or without padding. Whitespace, e.g. line breaks in
// wrapped base64, is ignored.
func decodeImageString(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, `"`) {
		return nil, errors.New("value is a JSON string, e.g. the output of json.encode; pass the base64 or data URL itself, without json.encode")
	}
	if strings.HasPrefix(s, "data:") {
		header, payload, ok := strings.Cut(s, ",")
		if !ok || !strings.HasSuffix(header, ";base64") {
			return nil, errors.New("value must be a base64 data URL (data:…;base64,…)")
		}
		s = payload
	}
	s = strings.Join(strings.Fields(s), "")
	if strings.ContainsAny(s, "-_") {
		s = strings.NewReplacer("-", "+", "_", "/").Replace(s)
	}
	b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return nil, fmt.Errorf("failed to decode base64 image: %w", err)
	}
	return b, nil
}

// isBase64Image reports whether data is the base64 text of a readable image.
func isBase64Image(data []byte) bool {
	inner, err := decodeImageString(string(data))
	if err != nil {
		return false
	}
	_, _, err = image.DecodeConfig(bytes.NewReader(inner))
	return err == nil
}

func checkImageSize(width, height int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("invalid image size %dx%d", width, height)
	}
	if int64(width)*int64(height) > maxImagePixels {
		return fmt.Errorf("image size %dx%d exceeds the limit of %d pixels", width, height, maxImagePixels)
	}
	return nil
}

// imageFormats maps format names and file extensions to imaging formats.
var imageFormats = map[string]imaging.Format{
	"jpeg": imaging.JPEG,
	"jpg":  imaging.JPEG,
	"png":  imaging.PNG,
	"gif":  imaging.GIF,
	"tiff": imaging.TIFF,
	"tif":  imaging.TIFF,
	"bmp":  imaging.BMP,
}

var imageMimeTypes = map[imaging.Format]string{
	imaging.JPEG: "image/jpeg",
	imaging.PNG:  "image/png",
	imaging.GIF:  "image/gif",
	imaging.TIFF: "image/tiff",
	imaging.BMP:  "image/bmp",
}

// outputFormat picks the output format: the explicit format, else the
// destination's extension, else the input's format.
func outputFormat(out imageOutput, inputFormat string) (imaging.Format, error) {
	if out.Format != "" {
		format, ok := imageFormats[strings.ToLower(out.Format)]
		if !ok {
			return 0, fmt.Errorf("unsupported output format %q", out.Format)
		}
		return format, nil
	}
	if out.Destination != "" {
		if ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(out.Destination), ".")); ext != "" {
			format, ok := imageFormats[ext]
			if !ok {
				return 0, fmt.Errorf("unsupported output format %q, set format", ext)
			}
			return format, nil
		}
	}
	if format, ok := imageFormats[inputFormat]; ok {
		return format, nil
	}
	return 0, fmt.Errorf("cannot write %s images, set format", inputFormat)
}

// saveImage encodes img and writes it to the destination, or returns it as a
// data URL without one.
func saveImage(img image.Image, out imageOutput, inputFormat string) (json.RawMessage, error) {
	format, err := outputFormat(out, inputFormat)
	if err != nil {
		return nil, err
	}
	quality := out.Quality
	if quality == 0 {
		quality = defaultJPEGQuality
	}
	if quality < 1 || quality > 100 {
		return nil, fmt.Errorf("quality must be between 1 and 100, got %d", quality)
	}

	var buf bytes.Buffer
	if err := imaging.Encode(&buf, img, format, imaging.JPEGQuality(quality)); err != nil {
		return nil, fmt.Errorf("failed to encode image: %w", err)
	}

	bounds := img.Bounds()
	res := imageResult{
		Width:  bounds.Dx(),
		Height: bounds.Dy(),
		Format: strings.ToLower(format.String()),
	}
	if out.Destination != "" {
		path, err := filepath.Abs(out.Destination)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			return nil, err
		}
		res.Path = path
	} else {
		res.Data = "data:" + imageMimeTypes[format] + ";base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	}
	return utils.ReturnRaw(res), nil
}

var resampleFilters = map[string]imaging.ResampleFilter{
	"lanczos":    imaging.Lanczos,
	"catmullrom": imaging.CatmullRom,
	"linear":     imaging.Linear,
	"box":        imaging.Box,
	"nearest":    imaging.NearestNeighbor,
}

type imageResizeParams struct {
	imageInput
	imageOutput
	Width  int    `json:"width" yaml:"width"`
	Height int    `json:"height" yaml:"height"`
	Mode   string `json:"mode" yaml:"mode"`
	Filter string `json:"filter" yaml:"filter"`
}

func (f *fnImage) resize(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	return utils.HandleJSON(j, func(params *imageResizeParams) (json.RawMessage, error) {
		if params.Width < 0 || params.Height < 0 {
			return nil, errors.New("width and height must not be negative")
		}
		if params.Width == 0 && params.Height == 0 {
			return nil, errors.New("missing width or height")
		}
		filterName := params.Filter
		if filterName == "" {
			filterName = "lanczos"
		}
		filter, ok := resampleFilters[strings.ToLower(filterName)]
		if !ok {
			return nil, fmt.Errorf("unknown filter %q", params.Filter)
		}

		img, format, err := loadImage(params.imageInput)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		bounds := img.Bounds()
		width, height, crop, err := resizeDimensions(bounds.Dx(), bounds.Dy(), params.Width, params.Height, params.Mode)
		if err != nil {
			return nil, err
		}
		if err := checkImageSize(width, height); err != nil {
			return nil, err
		}

		var resized image.Image
		if crop {
			resized = imaging.Fill(img, width, height, imaging.Center, filter)
		} else {
			resized = imaging.Resize(img, width, height, filter)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return saveImage(resized, params.imageOutput, format)
	})
}

// resizeDimensions computes the output size of a resize of a srcW×srcH image
// to the requested width and height (0 meaning "derive from the other"), and
// whether the result must be cropped from the center to fill the box.
func resizeDimensions(srcW, srcH, width, height int, mode string) (int, int, bool, error) {
	scaled := func(v int, ratio float64) int {
		return max(1, int(math.Round(float64(v)*ratio)))
	}
	if width == 0 {
		return scaled(srcW, float64(height)/float64(srcH)), height, false, nil
	}
	if height == 0 {
		return width, scaled(srcH, float64(width)/float64(srcW)), false, nil
	}
	switch strings.ToLower(mode) {
	case "", "fit":
		ratio := math.Min(float64(width)/float64(srcW), float64(height)/float64(srcH))
		return scaled(srcW, ratio), scaled(srcH, ratio), false, nil
	case "fill":
		return width, height, true, nil
	case "stretch":
		return width, height, false, nil
	default:
		return 0, 0, false, fmt.Errorf("unknown mode %q", mode)
	}
}
