package modeladapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestPrepareInlinesLocalImagesWithoutChangingHistory(t *testing.T) {
	data := testPNG(t)
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		if r.Header.Get("Accept") != "image/*" {
			t.Error("missing image accept header")
		}
		if got := r.Header.Get("Authorization"); got != "Bearer image-token" {
			t.Errorf("missing image authorization: %q", got)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(data)
	}))
	defer server.Close()
	request := imageRequest("deepseek-ai/DeepSeek-V4.1-Flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL + "/file/image.png"
	request.Messages = append(request.Messages, request.Messages[0])
	before, _ := json.Marshal(request)
	prepared, err := PrepareContext(context.Background(), request, Options{
		ImageDetail: "low",
		Images: ImageOptions{
			BaseURL:     server.URL,
			AccessToken: "image-token",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range prepared.Messages {
		got := message.MultiContent[1].ImageURL
		if got.URL != want || got.Detail != "low" {
			t.Fatal("local image bytes, MIME type or detail were lost")
		}
	}
	if downloads.Load() != 1 {
		t.Fatalf("duplicate image downloaded %d times", downloads.Load())
	}
	after, _ := json.Marshal(request)
	if !bytes.Equal(before, after) {
		t.Fatal("Base64 conversion modified canonical history")
	}
}

func TestLocalImageAddresses(t *testing.T) {
	for _, test := range []struct {
		url   string
		local bool
	}{
		{"http://127.0.0.1:3001/image", true},
		{"http://127.0.0.2/image", true},
		{"http://localhost:3001/image", true},
		{"https://files.localhost./image", true},
		{"http://192.168.1.2/image", true},
		{"http://10.2.3.4/image", true},
		{"http://172.16.0.2/image", true},
		{"http://[::1]:3001/image", true},
		{"http://[::ffff:127.0.0.1]/image", true},
		{"http://[fd00::1]/image", true},
		{"http://[fe80::1%25Ethernet]/image", true},
		{"https://example.test/image", false},
		{"http://localhost.example.test/image", false},
		{"http://172.32.0.1/image", false},
		{"http://8.8.8.8/image", false},
		{"file:///image.png", false},
		{"data:image/png;base64,abc", false},
	} {
		parsed, err := url.Parse(test.url)
		if err != nil {
			t.Fatal(err)
		}
		if got := isLocalImageURL(parsed); got != test.local {
			t.Errorf("%s: local=%t, want %t", test.url, got, test.local)
		}
	}
}

func TestPrepareDoesNotDownloadImagesForTextModels(t *testing.T) {
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	request := imageRequest("deepseek-v4-pro")
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL + "/missing.png"
	prepared, err := PrepareContext(context.Background(), request, Options{})
	if err != nil || downloads.Load() != 0 || !strings.Contains(prepared.Messages[0].Content, "未启用图像输入") {
		t.Fatalf("text model tried to fetch an image: downloads=%d err=%v", downloads.Load(), err)
	}
}

func TestPrepareRejectsFailedOrInvalidLocalImages(t *testing.T) {
	for _, test := range []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"missing", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }, "HTTP 404"},
		{"html", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("<html>not an image</html>"))
		}, "not an image"},
		{"empty", func(w http.ResponseWriter, _ *http.Request) {}, "not an image"},
		{"large-header", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Length", "10485761") }, "exceeds 10 MiB"},
		{"large-stream", func(w http.ResponseWriter, _ *http.Request) {
			w.(http.Flusher).Flush()
			w.Write(make([]byte, maxLocalImageBytes+1))
		}, "exceeds 10 MiB"},
		{"external-redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.test/private.png", http.StatusFound)
		}, "outside the allowed service"},
		{"redirect-loop", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/again", http.StatusFound)
		}, "too many redirects"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(test.handler)
			defer server.Close()
			request := imageRequest("deepseek-flash")
			request.Messages[0].MultiContent[1].ImageURL.URL = server.URL + "/file.png?token=private-secret"
			parsed, _ := url.Parse(request.Messages[0].MultiContent[1].ImageURL.URL)
			_, _, err := downloadLocalImage(context.Background(), parsed, "")
			if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "private-secret") {
				t.Fatalf("unexpected local image error: %v", err)
			}
			prepared, err := PrepareContext(context.Background(), request, Options{})
			if err != nil || !strings.Contains(prepared.Messages[0].Content, "暂时无法读取") {
				t.Fatalf("failed image stopped the request: %v", err)
			}
		})
	}
}

func TestPrepareFollowsLocalRedirectAndHonorsCancellation(t *testing.T) {
	data := testPNG(t)
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/image", http.StatusFound)
		case "/image":
			w.Write(data)
		case "/slow":
			close(started)
			<-r.Context().Done()
		}
	}))
	defer server.Close()
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL + "/redirect"
	if _, err := PrepareContext(context.Background(), request, Options{}); err != nil {
		t.Fatal("local redirect failed", err)
	}
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL + "/slow"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := PrepareContext(ctx, request, Options{})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("download did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("local image ignored turn cancellation: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not stop the download")
	}
}
