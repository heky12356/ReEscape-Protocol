package modeladapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func encodeGIF(t *testing.T, animation *gif.GIF) []byte {
	t.Helper()
	var data bytes.Buffer
	if err := gif.EncodeAll(&data, animation); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func coloredGIF(frames int) *gif.GIF {
	palette := color.Palette{color.Transparent}
	for i := 0; i < frames; i++ {
		palette = append(palette, color.RGBA{R: uint8(20 + i*17), G: uint8(220 - i*13), B: uint8(40 + i*11), A: 255})
	}
	animation := &gif.GIF{Config: image.Config{ColorModel: palette, Width: 16, Height: 12}}
	for i := 0; i < frames; i++ {
		frame := image.NewPaletted(image.Rect(0, 0, 16, 12), palette)
		for p := range frame.Pix {
			frame.Pix[p] = uint8(i + 1)
		}
		animation.Image = append(animation.Image, frame)
		animation.Delay = append(animation.Delay, 10)
	}
	return animation
}

func decodePreparedPNG(t *testing.T, prepared preparedImage) image.Image {
	t.Helper()
	if !strings.HasPrefix(prepared.URL, "data:image/png;base64,") {
		t.Fatal("GIF was not encoded as a static PNG")
	}
	_, encoded, _ := strings.Cut(prepared.URL, ",")
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestGIFSamplesPlaybackTimeInsteadOfFrameIndex(t *testing.T) {
	for _, test := range []struct {
		delays []int
		want   []gifSample
	}{
		{[]int{10, 10, 10, 10, 10, 10, 10, 10, 10, 10}, []gifSample{{0, 0}, {2, 24}, {4, 49}, {7, 74}, {9, 99}}},
		{[]int{1, 1, 1, 1, 1, 1, 1, 1, 1, 91}, []gifSample{{0, 0}, {9, 24}}},
		{[]int{900, 1, 1}, []gifSample{{0, 0}, {1, 900}, {2, 901}}},
		{[]int{0, 0}, []gifSample{{0, 0}, {1, 10}}},
	} {
		if got := sampleGIFTimeline(test.delays); !reflect.DeepEqual(got, test.want) {
			t.Errorf("delays=%v samples=%v, want %v", test.delays, got, test.want)
		}
	}
}

func TestGIFSheetHasFiveOrderedFramesAndCaptions(t *testing.T) {
	animation := coloredGIF(10)
	prepared, err := prepareImageBytes(context.Background(), encodeGIF(t, animation))
	if err != nil {
		t.Fatal(err)
	}
	if !prepared.SampledGIF {
		t.Fatal("missing GIF sampling metadata")
	}
	sheet := decodePreparedPNG(t, prepared)
	if sheet.Bounds().Dx() > 1568 || sheet.Bounds().Dy() > 1096 {
		t.Fatal("sheet exceeded output bounds")
	}
	for slot, frame := range []int{0, 2, 4, 7, 9} {
		x := gifTileGap + (slot%3)*(192+gifTileGap) + (192-16)/2 + 8
		y := gifTileGap + (slot/3)*(12+gifCaptionHeight+gifTileGap) + 6
		if got, want := color.RGBAModel.Convert(sheet.At(x, y)), animation.Image[frame].Palette[frame+1]; got != want {
			t.Errorf("slot %d color=%v, want frame %d %v", slot, got, frame, want)
		}
		// Each caption has ink beneath its image, outside the source pixels.
		ink := false
		for cy := y - 6 + 12 + 4; cy < y-6+12+18; cy++ {
			for cx := gifTileGap + (slot%3)*(192+gifTileGap); cx < gifTileGap+(slot%3)*(192+gifTileGap)+180; cx++ {
				r, g, b, _ := sheet.At(cx, cy).RGBA()
				if r == 0 && g == 0 && b == 0 {
					ink = true
				}
			}
		}
		if !ink {
			t.Errorf("caption %d is missing", slot+1)
		}
	}
}

func TestGIFCompositesPartialFramesAndDisposal(t *testing.T) {
	palette := color.Palette{color.Transparent, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}, color.RGBA{0, 255, 0, 255}}
	for _, disposal := range []byte{gif.DisposalPrevious, gif.DisposalBackground} {
		t.Run(string(rune('0'+disposal)), func(t *testing.T) {
			animation := &gif.GIF{Config: image.Config{ColorModel: palette, Width: 4, Height: 2}, Delay: []int{10, 10, 10}, Disposal: []byte{gif.DisposalNone, disposal, gif.DisposalNone}}
			for i, rect := range []image.Rectangle{image.Rect(0, 0, 4, 2), image.Rect(0, 0, 2, 2), image.Rect(2, 0, 4, 2)} {
				frame := image.NewPaletted(rect, palette)
				for p := range frame.Pix {
					frame.Pix[p] = uint8(i + 1)
				}
				animation.Image = append(animation.Image, frame)
			}
			prepared, err := prepareImageBytes(context.Background(), encodeGIF(t, animation))
			if err != nil {
				t.Fatal(err)
			}
			sheet := decodePreparedPNG(t, prepared)
			pixel := func(slot, x int) color.Color {
				return color.RGBAModel.Convert(sheet.At(gifTileGap+slot*(192+gifTileGap)+(192-4)/2+x, gifTileGap))
			}
			if pixel(1, 0) != palette[2] || pixel(1, 3) != palette[1] {
				t.Fatal("partial frame did not retain surrounding pixels")
			}
			var left color.Color = palette[1]
			if disposal == gif.DisposalBackground {
				left = color.RGBA{255, 255, 255, 255}
			}
			if pixel(2, 0) != left || pixel(2, 3) != palette[3] {
				t.Fatalf("disposal %d rendered incorrectly: %v %v", disposal, pixel(2, 0), pixel(2, 3))
			}
		})
	}
}

func TestGIFNormalizesHistoryPublicURLsAndMislabeledBase64(t *testing.T) {
	data := encodeGIF(t, coloredGIF(6))
	previous := localImageClient
	t.Cleanup(func() { localImageClient = previous })
	var calls atomic.Int32
	localImageClient = &http.Client{Transport: imageRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.String() != "https://cdn.example/opaque?key=private" {
			t.Error("public URL was unexpectedly mapped")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"image/jpeg"}}, Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
	})}
	for _, source := range []string{"https://cdn.example/opaque?key=private", imageDataURL("image/png", data)} {
		request := imageRequest("deepseek-flash")
		request.Messages[0].MultiContent[1].ImageURL.URL = source
		request.Messages = append(request.Messages, request.Messages[0])
		before, _ := json.Marshal(request)
		prepared, err := Prepare(request, Options{Images: ImageOptions{BaseURL: "https://onebot.example"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range prepared.Messages {
			if len(message.MultiContent) != 3 || !strings.Contains(message.MultiContent[1].Text, "时间采样拼图") {
				t.Fatal("GIF note or sampled image is missing")
			}
			decodePreparedPNG(t, preparedImage{URL: message.MultiContent[2].ImageURL.URL})
		}
		after, _ := json.Marshal(request)
		if !bytes.Equal(before, after) {
			t.Fatal("preprocessing overwrote canonical history")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("duplicate history images were downloaded repeatedly")
	}
}

// A descriptor-only stream is sufficient to prove rejection happens before
// allocating/decoding frames, even when compressed frame data is invalid.
func gifDescriptorStream(w, h, fw, fh, frames int) []byte {
	data := append([]byte("GIF89a"), make([]byte, 7)...)
	binary.LittleEndian.PutUint16(data[6:], uint16(w))
	binary.LittleEndian.PutUint16(data[8:], uint16(h))
	for i := 0; i < frames; i++ {
		block := make([]byte, 12)
		block[0] = 0x2c
		binary.LittleEndian.PutUint16(block[5:], uint16(fw))
		binary.LittleEndian.PutUint16(block[7:], uint16(fh))
		block[10] = 2
		data = append(data, block...)
	}
	return append(data, 0x3b)
}

func TestGIFResourceLimitsAndFailurePlaceholder(t *testing.T) {
	for _, data := range [][]byte{
		gifDescriptorStream(4097, 1, 1, 1, 1),
		gifDescriptorStream(4096, 4096, 1, 1, 1),
		gifDescriptorStream(1, 1, 1, 1, 257),
		gifDescriptorStream(4096, 1024, 4096, 1024, 17),
		gifDescriptorStream(4096, 1024, 1, 1, 33),
		[]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00"),
	} {
		if _, err := prepareImageBytes(context.Background(), data); err == nil {
			t.Fatal("unsafe or malformed GIF accepted")
		}
		request := imageRequest("deepseek-flash")
		request.Messages[0].MultiContent[1].ImageURL.URL = imageDataURL("image/gif", data)
		prepared, err := Prepare(request, Options{})
		if err != nil || !strings.Contains(prepared.Messages[0].Content, "暂时无法读取") {
			t.Fatal("GIF failure stopped model request", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	if _, err := prepareImageBytes(ctx, encodeGIF(t, coloredGIF(2))); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("GIF ignored processing deadline", err)
	}
}

func TestGIFLargeFramesAreScaledWithAspectRatio(t *testing.T) {
	palette := color.Palette{color.Transparent, color.RGBA{255, 0, 0, 255}}
	frame := image.NewPaletted(image.Rect(0, 0, 1024, 512), palette)
	for i := range frame.Pix {
		frame.Pix[i] = 1
	}
	data := encodeGIF(t, &gif.GIF{Config: image.Config{ColorModel: palette, Width: 1024, Height: 512}, Image: []*image.Paletted{frame}, Delay: []int{10}})
	prepared, err := prepareImageBytes(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.SampledGIF {
		t.Fatal("static GIF marked as animation")
	}
	sheet := decodePreparedPNG(t, prepared)
	if sheet.Bounds().Dx() != 512+2*gifTileGap || sheet.Bounds().Dy() != 256+gifCaptionHeight+2*gifTileGap {
		t.Fatal("aspect ratio or output dimensions are wrong", sheet.Bounds())
	}
}
