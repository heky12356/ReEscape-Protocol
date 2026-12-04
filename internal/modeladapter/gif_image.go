package modeladapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/png"
	"io"
	"net/http"
	"time"
)

const (
	maxGIFSamples         = 5
	maxGIFDimension       = 4096
	maxGIFCanvasPixels    = 8 << 20
	maxGIFDecodedPixels   = 64 << 20
	maxGIFCompositePixels = 128 << 20
	maxGIFFrames          = 256
	gifProcessingTimeout  = 2 * time.Second
	gifTileSize           = 512
	gifCaptionHeight      = 24
	gifTileGap            = 8
)

type preparedImage struct {
	URL        string
	SampledGIF bool
}

func imageDataURL(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// Sniff bytes rather than trusting a URL suffix, data URL MIME, or HTTP header.
func prepareImageBytes(ctx context.Context, data []byte) (preparedImage, error) {
	if err := ctx.Err(); err != nil {
		return preparedImage{}, err
	}
	if len(data) > maxLocalImageBytes {
		return preparedImage{}, errors.New("image exceeds 10 MiB")
	}
	mime := http.DetectContentType(data)
	if mime != "image/gif" {
		if len(mime) < 6 || mime[:6] != "image/" {
			return preparedImage{}, errors.New("image response is not an image")
		}
		return preparedImage{URL: imageDataURL(mime, data)}, nil
	}
	processingCtx, cancel := context.WithTimeout(ctx, gifProcessingTimeout)
	defer cancel()
	if err := checkGIFLimits(processingCtx, data); err != nil {
		return preparedImage{}, err
	}
	animation, err := gif.DecodeAll(&imageContextReader{ctx: processingCtx, reader: bytes.NewReader(data)})
	if err != nil {
		return preparedImage{}, fmt.Errorf("decode GIF: %w", err)
	}
	sheet, err := renderGIFSheet(processingCtx, animation)
	if err != nil {
		return preparedImage{}, err
	}
	var output bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&imageContextWriter{ctx: processingCtx, writer: &output}, sheet); err != nil {
		return preparedImage{}, err
	}
	if err := processingCtx.Err(); err != nil {
		return preparedImage{}, err
	}
	if output.Len() > maxLocalImageBytes {
		return preparedImage{}, errors.New("sampled PNG exceeds 10 MiB")
	}
	return preparedImage{URL: imageDataURL("image/png", output.Bytes()), SampledGIF: len(animation.Image) > 1}, nil
}

// DecodeAll retains every frame. Inspect the GIF block stream first so a tiny
// compressed input cannot allocate unbounded frame buffers during decoding.
func checkGIFLimits(ctx context.Context, data []byte) error {
	invalid := errors.New("invalid GIF block stream")
	if len(data) < 13 || (string(data[:6]) != "GIF87a" && string(data[:6]) != "GIF89a") {
		return invalid
	}
	width, height := int(binary.LittleEndian.Uint16(data[6:8])), int(binary.LittleEndian.Uint16(data[8:10]))
	canvasPixels := int64(width) * int64(height)
	if width == 0 || height == 0 || width > maxGIFDimension || height > maxGIFDimension || canvasPixels > maxGIFCanvasPixels {
		return errors.New("GIF canvas exceeds size limit")
	}
	offset := 13
	if data[10]&0x80 != 0 {
		offset += 3 * (1 << ((data[10] & 7) + 1))
	}
	frames, decodedPixels := 0, int64(0)
	skipBlocks := func() error {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if offset >= len(data) {
				return invalid
			}
			size := int(data[offset])
			offset++
			if size == 0 {
				return nil
			}
			if size > len(data)-offset {
				return invalid
			}
			offset += size
		}
	}
	for offset < len(data) {
		if err := ctx.Err(); err != nil {
			return err
		}
		block := data[offset]
		offset++
		switch block {
		case 0x3b:
			if frames == 0 {
				return invalid
			}
			return nil
		case 0x21:
			if offset >= len(data) {
				return invalid
			}
			offset++ // Extension label; all extension payloads use sub-blocks.
			if err := skipBlocks(); err != nil {
				return err
			}
		case 0x2c:
			if len(data)-offset < 9 {
				return invalid
			}
			left, top := int(binary.LittleEndian.Uint16(data[offset:])), int(binary.LittleEndian.Uint16(data[offset+2:]))
			w, h := int(binary.LittleEndian.Uint16(data[offset+4:])), int(binary.LittleEndian.Uint16(data[offset+6:]))
			packed := data[offset+8]
			offset += 9
			if w == 0 || h == 0 || left+w > width || top+h > height {
				return invalid
			}
			frames++
			decodedPixels += int64(w) * int64(h)
			if frames > maxGIFFrames || decodedPixels > maxGIFDecodedPixels || int64(frames)*canvasPixels > maxGIFCompositePixels {
				return errors.New("GIF frame work exceeds limit")
			}
			if packed&0x80 != 0 {
				offset += 3 * (1 << ((packed & 7) + 1))
			}
			if offset >= len(data) {
				return invalid
			}
			offset++ // LZW minimum code size.
			if err := skipBlocks(); err != nil {
				return err
			}
		default:
			return invalid
		}
	}
	return invalid
}

type gifSample struct {
	frame        int
	centiseconds int64
}

func sampleGIFTimeline(delays []int) []gifSample {
	starts := make([]int64, len(delays)+1)
	for i, delay := range delays {
		if delay <= 0 {
			delay = 10
		} // Treat unspecified delays as 100 ms.
		starts[i+1] = starts[i] + int64(delay)
	}
	if len(delays) <= maxGIFSamples {
		samples := make([]gifSample, len(delays))
		for i := range samples {
			samples[i] = gifSample{i, starts[i]}
		}
		return samples
	}
	samples := make([]gifSample, 0, maxGIFSamples)
	frame := 0
	for i := 0; i < maxGIFSamples; i++ {
		target := int64(i) * (starts[len(delays)] - 1) / int64(maxGIFSamples-1)
		for frame+1 < len(delays) && starts[frame+1] <= target {
			frame++
		}
		if len(samples) == 0 || samples[len(samples)-1].frame != frame {
			samples = append(samples, gifSample{frame, target})
		}
	}
	return samples
}

func renderGIFSheet(ctx context.Context, animation *gif.GIF) (*image.RGBA, error) {
	samples := sampleGIFTimeline(animation.Delay)
	if len(samples) == 0 {
		return nil, errors.New("GIF has no frames")
	}
	w, h := animation.Config.Width, animation.Config.Height
	tileW, tileH := w, h
	if tileW > gifTileSize || tileH > gifTileSize {
		if w >= h {
			tileW, tileH = gifTileSize, max(1, h*gifTileSize/w)
		} else {
			tileH, tileW = gifTileSize, max(1, w*gifTileSize/h)
		}
	}
	// Keep captions readable even for very small GIFs, without enlarging pixels.
	cellW, cellH := max(tileW, 192), tileH+gifCaptionHeight
	columns := min(3, len(samples))
	rows := (len(samples) + columns - 1) / columns
	sheet := image.NewRGBA(image.Rect(0, 0, columns*(cellW+gifTileGap)+gifTileGap, rows*(cellH+gifTileGap)+gifTileGap))
	draw.Draw(sheet, sheet.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	canvas := image.NewRGBA(image.Rect(0, 0, w, h))
	background := gifBackground(animation)
	if err := drawGIFRows(ctx, canvas, canvas.Bounds(), image.NewUniform(background), image.Point{}, draw.Src); err != nil {
		return nil, err
	}
	var previous *image.RGBA
	nextSample := 0
	for i, frame := range animation.Image {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		disposal := byte(0)
		if i < len(animation.Disposal) {
			disposal = animation.Disposal[i]
		}
		if disposal == gif.DisposalPrevious {
			if previous == nil {
				previous = image.NewRGBA(canvas.Bounds())
			}
			if err := drawGIFRows(ctx, previous, canvas.Bounds(), canvas, image.Point{}, draw.Src); err != nil {
				return nil, err
			}
		}
		if err := drawGIFRows(ctx, canvas, frame.Bounds(), frame, frame.Bounds().Min, draw.Over); err != nil {
			return nil, err
		}
		if nextSample < len(samples) && samples[nextSample].frame == i {
			x := gifTileGap + (nextSample%columns)*(cellW+gifTileGap) + (cellW-tileW)/2
			y := gifTileGap + (nextSample/columns)*(cellH+gifTileGap)
			if err := scaleGIFTile(ctx, sheet, canvas, image.Rect(x, y, x+tileW, y+tileH)); err != nil {
				return nil, err
			}
			label := fmt.Sprintf("%d @ %.2fs", nextSample+1, float64(samples[nextSample].centiseconds)/100)
			drawGIFCaption(sheet, image.Pt(gifTileGap+(nextSample%columns)*(cellW+gifTileGap)+4, y+tileH+4), label)
			nextSample++
			if nextSample == len(samples) {
				break
			}
		}
		switch disposal {
		case gif.DisposalBackground:
			if err := drawGIFRows(ctx, canvas, frame.Bounds(), image.NewUniform(background), image.Point{}, draw.Src); err != nil {
				return nil, err
			}
		case gif.DisposalPrevious:
			if err := drawGIFRows(ctx, canvas, canvas.Bounds(), previous, image.Point{}, draw.Src); err != nil {
				return nil, err
			}
		}
	}
	return sheet, ctx.Err()
}

func gifBackground(animation *gif.GIF) color.Color {
	index := int(animation.BackgroundIndex)
	if len(animation.Image) > 0 && index < len(animation.Image[0].Palette) {
		_, _, _, alpha := animation.Image[0].Palette[index].RGBA()
		if alpha == 0 {
			return color.Transparent
		}
	}
	if palette, ok := animation.Config.ColorModel.(color.Palette); ok && index < len(palette) {
		return palette[index]
	}
	return color.Transparent
}

func drawGIFRows(ctx context.Context, dst draw.Image, rect image.Rectangle, src image.Image, origin image.Point, op draw.Op) error {
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		draw.Draw(dst, image.Rect(rect.Min.X, y, rect.Max.X, y+1), src, origin.Add(image.Pt(0, y-rect.Min.Y)), op)
	}
	return nil
}

func scaleGIFTile(ctx context.Context, dst *image.RGBA, src *image.RGBA, rect image.Rectangle) error {
	for y := 0; y < rect.Dy(); y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for x := 0; x < rect.Dx(); x++ {
			c := src.RGBAAt(x*src.Bounds().Dx()/rect.Dx(), y*src.Bounds().Dy()/rect.Dy())
			// Flatten transparency against the sheet's white background.
			opaque := color.RGBA{R: c.R + (255 - c.A), G: c.G + (255 - c.A), B: c.B + (255 - c.A), A: 255}
			dst.SetRGBA(rect.Min.X+x, rect.Min.Y+y, opaque)
		}
	}
	return nil
}

// A small bitmap alphabet keeps timestamp labels self-contained, with no font
// files, network dependencies, or system-font differences across deployments.
var gifCaptionGlyphs = map[rune][7]byte{
	'0': {14, 17, 19, 21, 25, 17, 14}, '1': {4, 12, 4, 4, 4, 4, 14},
	'2': {14, 17, 1, 2, 4, 8, 31}, '3': {30, 1, 1, 14, 1, 1, 30},
	'4': {2, 6, 10, 18, 31, 2, 2}, '5': {31, 16, 16, 30, 1, 1, 30},
	'6': {14, 16, 16, 30, 17, 17, 14}, '7': {31, 1, 2, 4, 8, 8, 8},
	'8': {14, 17, 17, 14, 17, 17, 14}, '9': {14, 17, 17, 15, 1, 1, 14},
	'.': {0, 0, 0, 0, 0, 6, 6}, 's': {0, 0, 15, 16, 14, 1, 30},
	'@': {14, 17, 23, 21, 23, 16, 14},
}

func drawGIFCaption(dst *image.RGBA, origin image.Point, text string) {
	for _, char := range text {
		glyph := gifCaptionGlyphs[char]
		for y, row := range glyph {
			for x := 0; x < 5; x++ {
				if row&(1<<uint(4-x)) != 0 {
					rect := image.Rect(origin.X+x*2, origin.Y+y*2, origin.X+x*2+2, origin.Y+y*2+2)
					draw.Draw(dst, rect, image.NewUniform(color.Black), image.Point{}, draw.Src)
				}
			}
		}
		origin.X += 12
	}
}

type imageContextReader struct {
	ctx    context.Context
	reader *bytes.Reader
}

func (r *imageContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
func (r *imageContextReader) ReadByte() (byte, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.ReadByte()
}

type imageContextWriter struct {
	ctx    context.Context
	writer io.Writer
}

func (w *imageContextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.writer.Write(p)
}
