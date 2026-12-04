package modeladapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type imageRoundTripper func(*http.Request) (*http.Response, error)

func (f imageRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMappedPublicImagesAreDownloadedByBot(t *testing.T) {
	data := testPNG(t)
	previous := localImageClient
	t.Cleanup(func() { localImageClient = previous })
	var downloads int
	localImageClient = &http.Client{Transport: imageRoundTripper(func(r *http.Request) (*http.Response, error) {
		downloads++
		if r.URL.String() != "https://images.example/proxy/file.png?key=secret" {
			t.Errorf("unexpected mapped address: %s", r.URL.Redacted())
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
	})}
	for _, source := range []string{"http://127.0.0.1:3001/file.png?key=secret", "https://images.example/proxy/file.png?key=secret"} {
		request := imageRequest("deepseek-flash")
		request.Messages[0].MultiContent[1].ImageURL.URL = source
		prepared, err := Prepare(request, Options{Images: ImageOptions{BaseURL: "https://images.example/proxy"}})
		if err != nil || len(prepared.Messages[0].MultiContent) != 2 || !strings.HasPrefix(prepared.Messages[0].MultiContent[1].ImageURL.URL, "data:image/png;base64,") {
			t.Fatal("public mapped image was passed to model instead of downloaded", err)
		}
	}
	if downloads != 2 {
		t.Fatal("expected both source formats to be downloaded")
	}
}

func TestImageMappingAppliesToHistoryAndPreservesURLParts(t *testing.T) {
	data := testPNG(t)
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		if r.URL.EscapedPath() != "/images/file/a%2Fb.png" || r.URL.RawQuery != "key=a%2Bb&x=1" {
			t.Errorf("mapping lost URL parts: %s", r.URL.RequestURI())
		}
		w.Write(data)
	}))
	defer server.Close()
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = "http://127.0.0.1:3001/file/a%2Fb.png?key=a%2Bb&x=1"
	request.Messages = append(request.Messages, request.Messages[0])
	before, _ := json.Marshal(request)
	prepared, err := Prepare(request, Options{Images: ImageOptions{BaseURL: server.URL + "/images"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range prepared.Messages {
		if !strings.HasPrefix(message.MultiContent[1].ImageURL.URL, "data:image/png;base64,") {
			t.Fatal("mapped image was not inlined")
		}
	}
	after, _ := json.Marshal(request)
	if string(before) != string(after) || downloads.Load() != 1 {
		t.Fatal("history was changed or duplicate image downloaded")
	}
	// External CDN URLs are downloaded without mapping them to the OneBot base.
	cdn := imageRequest("deepseek-flash")
	cdn.Messages[0].MultiContent[1].ImageURL.URL = "https://example.test/image.png"
	previous := localImageClient
	t.Cleanup(func() { localImageClient = previous })
	var cdnDownloads int
	localImageClient = &http.Client{Transport: imageRoundTripper(func(r *http.Request) (*http.Response, error) {
		cdnDownloads++
		if r.URL.String() != "https://example.test/image.png" {
			t.Errorf("CDN URL was rewritten: %s", r.URL.Redacted())
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
	})}
	got, err := Prepare(cdn, Options{Images: ImageOptions{BaseURL: server.URL}})
	if err != nil || !strings.HasPrefix(got.Messages[0].MultiContent[1].ImageURL.URL, "data:image/png;base64,") || downloads.Load() != 1 || cdnDownloads != 1 {
		t.Fatal("CDN image was not downloaded independently")
	}
}

func TestImageRetriesCooldownAndRecovery(t *testing.T) {
	data := testPNG(t)
	var downloads atomic.Int32
	var healthy atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		if !healthy.Load() {
			w.WriteHeader(503)
			return
		}
		w.Write(data)
	}))
	defer server.Close()
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL + "/image"
	request.Messages = append(request.Messages, request.Messages[0])
	options := Options{Images: ImageOptions{FailureCooldown: 30 * time.Millisecond}}
	for i := 0; i < 2; i++ {
		prepared, err := Prepare(request, options)
		if err != nil || !strings.Contains(prepared.Messages[0].Content, "暂时无法读取") {
			t.Fatal("failed request did not continue", err)
		}
		if downloads.Load() != 3 {
			t.Fatalf("expected three attempts and cached failure, got %d", downloads.Load())
		}
	}
	healthy.Store(true)
	time.Sleep(40 * time.Millisecond)
	prepared, err := Prepare(request, options)
	if err != nil || len(prepared.Messages[0].MultiContent) != 2 || downloads.Load() != 4 {
		t.Fatal("image did not recover after cooldown", err)
	}
}

func TestImageTransientFailureRecoversWithinThreeAttempts(t *testing.T) {
	data := testPNG(t)
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if downloads.Add(1) < 3 {
			w.WriteHeader(502)
			return
		}
		w.Write(data)
	}))
	defer server.Close()
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL
	prepared, err := Prepare(request, Options{})
	if err != nil || len(prepared.Messages[0].MultiContent) != 2 || downloads.Load() != 3 {
		t.Fatal("transient failure did not recover", err)
	}
}

func TestImageTotalBudgetAndAttemptTimeout(t *testing.T) {
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		<-r.Context().Done()
	}))
	defer server.Close()
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL + "/first"
	second := imageRequest("deepseek-flash").Messages[0]
	second.MultiContent[1].ImageURL.URL = server.URL + "/second"
	request.Messages = append(request.Messages, second)
	start := time.Now()
	prepared, err := Prepare(request, Options{Images: ImageOptions{AttemptTimeout: 20 * time.Millisecond, TotalTimeout: 80 * time.Millisecond}})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second || downloads.Load() != 1 {
		t.Fatal("request exceeded total image budget or attempt deadline")
	}
	for _, message := range prepared.Messages {
		if !strings.Contains(message.Content, "暂时无法读取") {
			t.Fatal("budget expiry did not become a placeholder")
		}
	}
	// The second image never started, so the next turn must be allowed to try it.
	request.Messages = request.Messages[1:]
	if _, err := Prepare(request, Options{Images: ImageOptions{AttemptTimeout: 20 * time.Millisecond, TotalTimeout: 80 * time.Millisecond}}); err != nil || downloads.Load() != 2 {
		t.Fatal("unattempted image was incorrectly put in cooldown", err)
	}
}

func TestCanceledImageDownloadDoesNotPoisonNextTurn(t *testing.T) {
	data := testPNG(t)
	var downloads atomic.Int32
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if downloads.Add(1) == 1 {
			close(started)
			<-r.Context().Done()
			return
		}
		w.Write(data)
	}))
	defer server.Close()
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := PrepareContext(ctx, request, Options{}); done <- err }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("download did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("turn cancellation was hidden", err)
		}
	case <-time.After(time.Second):
		t.Fatal("download did not cancel")
	}
	prepared, err := Prepare(request, Options{})
	if err != nil || len(prepared.Messages[0].MultiContent) != 2 || downloads.Load() != 2 {
		t.Fatal("canceled turn left a failure cache", err)
	}
}

func TestImagePermanentFailureKeepsOtherImagesAndText(t *testing.T) {
	data := testPNG(t)
	var missing atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			missing.Add(1)
			w.WriteHeader(404)
			return
		}
		w.Write(data)
	}))
	defer server.Close()
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL + "/missing"
	good := imageRequest("deepseek-flash").Messages[0].MultiContent[1]
	good.ImageURL.URL = server.URL + "/good"
	request.Messages[0].MultiContent = append(request.Messages[0].MultiContent, good)
	prepared, err := Prepare(request, Options{})
	if err != nil {
		t.Fatal(err)
	}
	parts := prepared.Messages[0].MultiContent
	if len(parts) != 3 || parts[0].Text != "看看图片" || !strings.Contains(parts[1].Text, "暂时无法读取") || parts[2].ImageURL == nil || missing.Load() != 1 {
		t.Fatal("permanent failure retried or lost surrounding content")
	}
}

func TestConcurrentImageFailuresShareRetryLimit(t *testing.T) {
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		w.WriteHeader(503)
	}))
	defer server.Close()
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = server.URL
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			prepared, err := PrepareContext(context.Background(), request, Options{})
			if err != nil || !strings.Contains(prepared.Messages[0].Content, "暂时无法读取") {
				t.Error("concurrent request failed", err)
			}
		}()
	}
	wg.Wait()
	if downloads.Load() != 3 {
		t.Fatalf("concurrent requests made %d attempts", downloads.Load())
	}
}

func TestImageMappingChangeBypassesFailureCache(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }))
	defer bad.Close()
	data := testPNG(t)
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(data) }))
	defer good.Close()
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = "http://localhost:3001/file.png"
	failed, _ := Prepare(request, Options{Images: ImageOptions{BaseURL: bad.URL}})
	if !strings.Contains(failed.Messages[0].Content, "暂时无法读取") {
		t.Fatal("expected failure")
	}
	recovered, err := Prepare(request, Options{Images: ImageOptions{BaseURL: good.URL}})
	if err != nil || len(recovered.Messages[0].MultiContent) != 2 {
		t.Fatal("mapping change retained old failure", err)
	}
}
