package modeladapter

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxLocalImageBytes = 10 << 20

var localImageClient = newLocalImageClient()

func newLocalImageClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// OneBot serves these images on the bot's own network. Environment proxies
	// must not route localhost or LAN requests away from that network.
	transport.Proxy = nil
	return &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many local image redirects")
			}
			if !isLocalImageURL(request.URL) {
				return errors.New("local image redirected outside the local network")
			}
			return nil
		},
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
	cache map[string]string
}

func (loader *localImageLoader) inline(ctx context.Context, source string) (string, error) {
	parsed, err := url.Parse(source)
	if err != nil || !isLocalImageURL(parsed) {
		return source, nil
	}
	if data, ok := loader.cache[source]; ok {
		return data, nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return "", errors.New("cannot construct local image request")
	}
	request.Header.Set("Accept", "image/*")
	response, err := localImageClient.Do(request)
	if err != nil {
		// url.Error includes the source URL, which may contain signed parameters.
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}
		return "", fmt.Errorf("download local image: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download local image: HTTP %d", response.StatusCode)
	}
	if response.ContentLength > maxLocalImageBytes {
		return "", errors.New("local image exceeds 10 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxLocalImageBytes+1))
	if err != nil {
		return "", fmt.Errorf("read local image: %w", err)
	}
	if len(data) > maxLocalImageBytes {
		return "", errors.New("local image exceeds 10 MiB")
	}
	// Infer the type from bytes rather than trusting a file extension or an
	// image Content-Type on an HTML error page.
	mime := http.DetectContentType(data)
	if !strings.HasPrefix(mime, "image/") {
		return "", errors.New("local image response is not an image")
	}
	encoded := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
	loader.cache[source] = encoded
	return encoded, nil
}
