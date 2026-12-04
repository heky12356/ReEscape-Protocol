package modeladapter

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const maxLocalImageBytes = 10 << 20

var localImageClient = newLocalImageClient()

// ImageOptions controls downloading and normalizing local, public and data images.
type ImageOptions struct {
	BaseURL         string
	AccessToken     string
	AttemptTimeout  time.Duration
	TotalTimeout    time.Duration
	FailureCooldown time.Duration
}

func (o ImageOptions) defaults() ImageOptions {
	if o.AttemptTimeout <= 0 {
		o.AttemptTimeout = 3 * time.Second
	}
	if o.TotalTimeout <= 0 {
		o.TotalTimeout = 10 * time.Second
	}
	if o.FailureCooldown <= 0 {
		o.FailureCooldown = 5 * time.Minute
	}
	return o
}

var errImageCooldown = errors.New("image download is cooling down")
var errImageRedirect = errors.New("image redirect outside the allowed service or too many redirects")

type imageFailure struct {
	done  chan struct{}
	until time.Time
	data  preparedImage
	err   error
}

// Only failures remain globally; successful bytes live in the request or in
// waiters for an in-flight download. Hashes avoid retaining signed source URLs.
var imageFailures = struct {
	sync.Mutex
	entries map[[32]byte]*imageFailure
}{entries: make(map[[32]byte]*imageFailure)}

const maxImageFailureEntries = 2048

func newLocalImageClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// OneBot serves these images on the bot's own network. Environment proxies
	// must not route localhost or LAN requests away from that network.
	transport.Proxy = nil
	return &http.Client{
		Transport: transport,
	}
}

func isLocalImageURL(source *url.URL) bool {
	if source.Scheme != "http" && source.Scheme != "https" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(source.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	// IPv6 link-local URLs may include a zone such as %Ethernet.
	host, _, _ = strings.Cut(host, "%")
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// The cache lives for one prepared request, deduplicating image references in
// history and the current turn without retaining private image bytes globally.
type localImageLoader struct {
	cache    map[string]preparedImage
	failures map[string]error
	options  ImageOptions
	parent   context.Context
}

func (loader *localImageLoader) inline(ctx context.Context, source string) (preparedImage, error) {
	if strings.HasPrefix(source, "data:image/") {
		// Bound the encoded input before parsing or allocating decoded bytes.
		if len(source) > base64.StdEncoding.EncodedLen(maxLocalImageBytes)+256 {
			return preparedImage{}, errors.New("image exceeds 10 MiB")
		}
		return loader.load(ctx, source, nil, "")
	}
	parsed, err := url.Parse(source)
	if err != nil {
		return preparedImage{}, errors.New("invalid image source")
	}
	base, _ := url.Parse(loader.options.BaseURL)
	local := isLocalImageURL(parsed)
	sameService := base != nil && base.Host != "" && parsed.Scheme == base.Scheme && strings.EqualFold(parsed.Host, base.Host)
	if local && base != nil && base.Host != "" {
		mapped := *base
		mapped.RawPath = strings.TrimRight(base.EscapedPath(), "/") + parsed.EscapedPath()
		mapped.Path, err = url.PathUnescape(mapped.RawPath)
		if err != nil {
			return preparedImage{}, errors.New("invalid image path")
		}
		mapped.RawQuery, mapped.ForceQuery = parsed.RawQuery, parsed.ForceQuery
		mapped.Fragment = ""
		// Do not add a configured prefix twice to already mapped history.
		prefix := strings.TrimRight(base.EscapedPath(), "/")
		alreadyPrefixed := prefix == "" || parsed.EscapedPath() == prefix || strings.HasPrefix(parsed.EscapedPath(), prefix+"/")
		if !sameService || !alreadyPrefixed {
			parsed = &mapped
		}
	}
	source = parsed.String()
	bearerToken := ""
	if base != nil && base.Host != "" && parsed.Scheme == base.Scheme && strings.EqualFold(parsed.Host, base.Host) {
		bearerToken = strings.TrimSpace(loader.options.AccessToken)
	}
	return loader.load(ctx, source, parsed, bearerToken)
}

func (loader *localImageLoader) load(ctx context.Context, source string, parsed *url.URL, bearerToken string) (preparedImage, error) {
	if data, ok := loader.cache[source]; ok {
		return data, nil
	}
	if err, ok := loader.failures[source]; ok {
		return preparedImage{}, err
	}
	if err := ctx.Err(); err != nil {
		return preparedImage{}, err
	}
	hasher := sha256.New()
	io.WriteString(hasher, source)
	fmt.Fprintf(hasher, "\x00gif-sampling-v1\x00%s\x00%d/%d/%d", loader.options.BaseURL, loader.options.AttemptTimeout, loader.options.TotalTimeout, loader.options.FailureCooldown)
	if bearerToken != "" {
		fmt.Fprintf(hasher, "\x00token=%x", sha256.Sum256([]byte(bearerToken)))
	}
	var key [32]byte
	copy(key[:], hasher.Sum(nil))
	data, err := loader.sharedDownload(ctx, key, source, parsed, bearerToken)
	if err != nil {
		loader.failures[source] = err
	} else {
		loader.cache[source] = data
	}
	return data, err
}

func (loader *localImageLoader) sharedDownload(ctx context.Context, key [32]byte, rawSource string, source *url.URL, bearerToken string) (preparedImage, error) {
	for {
		imageFailures.Lock()
		now := time.Now()
		for k, entry := range imageFailures.entries {
			if !entry.until.IsZero() && !now.Before(entry.until) {
				delete(imageFailures.entries, k)
			}
		}
		if entry := imageFailures.entries[key]; entry != nil {
			cooling := !entry.until.IsZero()
			imageFailures.Unlock()
			if cooling {
				return preparedImage{}, errImageCooldown
			}
			select {
			case <-ctx.Done():
				return preparedImage{}, ctx.Err()
			case <-entry.done:
				// A different turn's cancellation must not cancel this turn.
				if errors.Is(entry.err, context.Canceled) {
					continue
				}
				return entry.data, entry.err
			}
		}
		if len(imageFailures.entries) >= maxImageFailureEntries {
			var oldestKey [32]byte
			var oldest time.Time
			for k, entry := range imageFailures.entries {
				if !entry.until.IsZero() && (oldest.IsZero() || entry.until.Before(oldest)) {
					oldestKey, oldest = k, entry.until
				}
			}
			if oldest.IsZero() {
				imageFailures.Unlock()
				return preparedImage{}, errors.New("image downloader is busy")
			}
			delete(imageFailures.entries, oldestKey)
		}
		entry := &imageFailure{done: make(chan struct{})}
		imageFailures.entries[key] = entry
		imageFailures.Unlock()
		var data preparedImage
		var err error
		if source == nil {
			_, encoded, found := strings.Cut(rawSource, ",")
			if !found {
				err = errors.New("invalid image data URL")
			} else {
				var bytes []byte
				bytes, err = base64.StdEncoding.DecodeString(encoded)
				if err == nil {
					data, err = prepareImageBytes(ctx, bytes)
				}
			}
		} else {
			data, err = loader.downloadWithRetry(ctx, source, bearerToken)
		}
		imageFailures.Lock()
		entry.data, entry.err = data, err
		if err != nil && loader.parent.Err() == nil {
			entry.until = time.Now().Add(loader.options.FailureCooldown)
		} else {
			delete(imageFailures.entries, key)
			if loader.parent.Err() != nil {
				entry.err = context.Canceled
			}
		}
		close(entry.done)
		imageFailures.Unlock()
		return data, err
	}
}

func (loader *localImageLoader) downloadWithRetry(ctx context.Context, source *url.URL, bearerToken string) (preparedImage, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return preparedImage{}, err
		}
		attemptCtx, cancel := context.WithTimeout(ctx, loader.options.AttemptTimeout)
		data, retry, err := downloadLocalImage(attemptCtx, source, bearerToken)
		cancel()
		if err == nil {
			return data, nil
		}
		lastErr = err
		if !retry || attempt == 2 {
			break
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return preparedImage{}, ctx.Err()
		case <-timer.C:
		}
	}
	return preparedImage{}, lastErr
}

func downloadLocalImage(ctx context.Context, source *url.URL, bearerToken string) (preparedImage, bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.String(), nil)
	if err != nil {
		return preparedImage{}, false, errors.New("cannot construct image request")
	}
	request.Header.Set("Accept", "image/*")
	if bearerToken != "" {
		request.Header.Set("Authorization", "Bearer "+bearerToken)
	}
	client := *localImageClient
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		sameOrigin := request.URL.Scheme == source.Scheme && strings.EqualFold(request.URL.Host, source.Host)
		localRedirect := isLocalImageURL(source) && isLocalImageURL(request.URL)
		publicRedirect := !isLocalImageURL(source) && !isLocalImageURL(request.URL) && (request.URL.Scheme == "http" || request.URL.Scheme == "https")
		if len(via) >= 3 || (!sameOrigin && !localRedirect && !publicRedirect) {
			return errImageRedirect
		}
		if !strings.EqualFold(request.URL.Host, source.Host) {
			request.Header.Del("Authorization")
		}
		return nil
	}
	response, err := client.Do(request)
	if err != nil {
		// url.Error includes the source URL, which may contain signed parameters.
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}
		return preparedImage{}, !errors.Is(err, errImageRedirect), fmt.Errorf("download image: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		retry := response.StatusCode == 408 || response.StatusCode == 429 || response.StatusCode >= 500
		return preparedImage{}, retry, fmt.Errorf("download image: HTTP %d", response.StatusCode)
	}
	if response.ContentLength > maxLocalImageBytes {
		return preparedImage{}, false, errors.New("image exceeds 10 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxLocalImageBytes+1))
	if err != nil {
		return preparedImage{}, true, fmt.Errorf("read image: %w", err)
	}
	if len(data) > maxLocalImageBytes {
		return preparedImage{}, false, errors.New("image exceeds 10 MiB")
	}
	prepared, err := prepareImageBytes(ctx, data)
	return prepared, false, err
}
