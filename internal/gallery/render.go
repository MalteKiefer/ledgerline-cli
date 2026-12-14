package gallery

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/MalteKiefer/ledgerline-cli/internal/api"
)

// Bound concurrent full-resolution decodes independently of upload concurrency.
var renderSlots = make(chan struct{}, 2)

func renderLocal(ctx context.Context, data []byte) api.ProcessResult {
	var d api.ProcessResult
	select {
	case renderSlots <- struct{}{}:
		defer func() { <-renderSlots }()
	case <-ctx.Done():
		return d
	}
	// Constrain the external decoder to an explicit image format. Never pass
	// a path, URL, pseudo-image, filename or shell input from an imported asset.
	format := ""
	switch {
	case bytes.HasPrefix(data, []byte{0xff, 0xd8}) && bytes.Contains(data[:min(len(data), 1<<20)], []byte("Exif\x00\x00")):
		format = "jpeg"
	case len(data) >= 12 && string(data[4:8]) == "ftyp":
		switch string(data[8:12]) {
		case "heic", "heix", "hevc", "hevx", "mif1", "avif", "avis", "msf1":
			format = "heic"
		}
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		format = "webp"
	}
	if format != "" {
		var ok bool
		data, d, ok = renderMagick(ctx, data, format)
		// Do not silently drop GPS, rotation and date if the optional codec is missing.
		if !ok {
			return api.ProcessResult{}
		}
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 64_000_000 {
		return api.ProcessResult{}
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || ctx.Err() != nil {
		return api.ProcessResult{}
	}
	if d.Width == 0 {
		d.Width, d.Height = cfg.Width, cfg.Height
	}
	d.Thumb = jpegPreview(img, 400, 75)
	d.Medium = jpegPreview(img, 1600, 82)
	if d.Medium == "" || d.Thumb == "" {
		return api.ProcessResult{}
	}
	grid := resize(img, 9, 8)
	var hash uint64
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			if color.GrayModel.Convert(grid.At(x, y)).(color.Gray).Y > color.GrayModel.Convert(grid.At(x+1, y)).(color.Gray).Y {
				hash |= 1 << uint(8*y+x)
			}
		}
	}
	d.Phash, _ = json.Marshal(strconv.FormatUint(hash, 10))
	return d
}

func jpegPreview(src image.Image, width, quality int) string {
	b := src.Bounds()
	if b.Dx() > width || b.Dy() > 3200 {
		scale := math.Min(float64(width)/float64(b.Dx()), 3200/float64(b.Dy()))
		src = resize(src, max(1, int(math.Round(float64(b.Dx())*scale))), max(1, int(math.Round(float64(b.Dy())*scale))))
	}
	var out bytes.Buffer
	if jpeg.Encode(&out, src, &jpeg.Options{Quality: quality}) != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(out.Bytes())
}

// Area averaging suppresses aliasing on large reductions and the 9x8 dHash grid.
func resize(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	b := src.Bounds()
	for y := 0; y < h; y++ {
		y0 := b.Min.Y + y*b.Dy()/h
		y1 := max(y0+1, b.Min.Y+(y+1)*b.Dy()/h)
		for x := 0; x < w; x++ {
			x0 := b.Min.X + x*b.Dx()/w
			x1 := max(x0+1, b.Min.X+(x+1)*b.Dx()/w)
			var r, g, bl, count uint64
			for j := y0; j < y1; j++ {
				for i := x0; i < x1; i++ {
					red, green, blue, _ := src.At(i, j).RGBA()
					r += uint64(red)
					g += uint64(green)
					bl += uint64(blue)
					count += 257 // Scale 16 bit color channels back to 8 bits.
				}
			}

			dst.SetRGBA(x, y, color.RGBA{R: uint8((r / count) & 255), G: uint8((g / count) & 255), B: uint8((bl / count) & 255), A: 255})
		}
	}
	return dst
}

func renderMagick(ctx context.Context, data []byte, format string) ([]byte, api.ProcessResult, bool) {
	var d api.ProcessResult
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	const fields = "%w|%h|%[EXIF:DateTimeOriginal]|%[EXIF:OffsetTimeOriginal]|%[EXIF:Make]|%[EXIF:Model]|%[EXIF:GPSLatitude]|%[EXIF:GPSLatitudeRef]|%[EXIF:GPSLongitude]|%[EXIF:GPSLongitudeRef]\n"
	cmd := exec.CommandContext(ctx, "magick", "-limit", "disk", "0", "-limit", "map", "0", "-limit", "memory", "512MiB", "-limit", "thread", "1")
	switch format {
	case "heic":
		cmd.Args = append(cmd.Args, "heic:-[0]")
	case "jpeg":
		cmd.Args = append(cmd.Args, "jpeg:-[0]")
	case "webp":
		cmd.Args = append(cmd.Args, "webp:-[0]")
	default:
		return nil, d, false
	}
	cmd.Args = append(cmd.Args, "-auto-orient", "-format", fields, "-write", "info:-", "-strip", "-resize", "1600x3200>", "-quality", "95", "jpeg:-")
	cmd.Stdin = bytes.NewReader(data)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	if err := cmd.Run(); err != nil {
		return nil, d, false
	}
	header, jpg, ok := bytes.Cut(buf.Bytes(), []byte{'\n'})
	f := strings.Split(string(header), "|")
	if !ok || len(header) > 4096 || len(f) != 10 || !bytes.HasPrefix(jpg, []byte{0xff, 0xd8}) {
		return nil, d, false
	}
	d.Width, _ = strconv.Atoi(f[0])
	d.Height, _ = strconv.Atoi(f[1])
	if d.Width <= 0 || d.Height <= 0 || d.Width > 64_000_000/d.Height {
		return nil, d, false
	}
	d.Exif = readFields(f)
	return jpg, d, true
}

func readFields(f []string) api.ProcessExif {
	var exif api.ProcessExif
	camera := strings.TrimSpace(f[4] + " " + f[5])
	if camera != "" && len(camera) <= 256 {
		exif.Camera = &camera
	}
	layout := "2006:01:02 15:04:05"
	if f[3] != "" {
		layout += "-07:00"
	}
	if stamp, err := time.ParseInLocation(layout, f[2]+f[3], time.Local); err == nil {
		exif.TakenAt = stamp.UTC().Format(time.RFC3339)
	}
	lat := coordinate(f[6], f[7], "NS", 90)
	lon := coordinate(f[8], f[9], "EW", 180)
	if lat != nil && lon != nil {
		exif.Lat, exif.Lon = lat, lon
	}
	return exif
}

func coordinate(value, ref, directions string, limit float64) *float64 {
	parts := strings.Split(value, ",")
	if len(parts) != 3 || len(ref) != 1 || !strings.Contains(directions, ref) {
		return nil
	}
	total := 0.0
	for i, p := range parts {
		n, s, frac := strings.Cut(strings.TrimSpace(p), "/")
		x, err := strconv.ParseFloat(n, 64)
		if err != nil {
			return nil
		}
		if frac {
			den, err := strconv.ParseFloat(s, 64)
			if err != nil || den <= 0 || math.IsInf(den, 0) {
				return nil
			}
			x /= den
		}
		if math.IsNaN(x) || math.IsInf(x, 0) || x < 0 || (i > 0 && x >= 60) {
			return nil
		}
		total += x / []float64{1, 60, 3600}[i]
	}
	if total > limit {
		return nil
	}
	if ref[0] == directions[1] {
		total = -total
	}
	return &total
}
