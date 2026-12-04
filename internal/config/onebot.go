package config

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// OneBotImageEndpoint uses the explicit HTTP base, or the WS origin without its
// WebSocket path. Legacy HOSTADD/WsPort connections use plain HTTP.
func (cfg *Config) OneBotImageEndpoint() string {
	if base := strings.TrimSpace(cfg.OneBotImageBaseURL); base != "" {
		return base
	}
	if cfg.OneBotWSURL != "" {
		endpoint, err := ParseOneBotWSURL(cfg.OneBotWSURL)
		if err != nil {
			return ""
		}
		endpoint.Scheme = map[string]string{"ws": "http", "wss": "https"}[endpoint.Scheme]
		endpoint.Path, endpoint.RawPath = "", ""
		return endpoint.String()
	}
	host := strings.Trim(strings.TrimSpace(cfg.Hostadd), "[]")
	if host == "" || cfg.WsPort == "" {
		return ""
	}
	return (&url.URL{Scheme: "http", Host: net.JoinHostPort(host, cfg.WsPort)}).String()
}

func validateOneBotImages(cfg *Config) error {
	if cfg.OneBotImageBaseURL != "" {
		base, err := url.Parse(cfg.OneBotImageBaseURL)
		if err != nil || base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
			return fmt.Errorf("ONEBOT_IMAGE_BASE_URL must be an absolute HTTP(S) URL without user info, query parameters or a fragment")
		}
	}
	if cfg.OneBotImageAttemptTimeoutMs <= 0 || cfg.OneBotImageTotalTimeoutMs <= 0 || cfg.OneBotImageFailureCooldownMs <= 0 {
		return fmt.Errorf("OneBot image timeout and cooldown settings must be > 0")
	}
	return nil
}

// ParseOneBotWSURL validates explicit endpoints without including credentials
// or the original URL in errors. Authentication uses the separate Token field.
func ParseOneBotWSURL(value string) (*url.URL, error) {
	endpoint, err := url.Parse(strings.TrimSpace(value))
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "ws" && endpoint.Scheme != "wss") {
		return nil, fmt.Errorf("ONEBOT_WS_URL must be an absolute ws:// or wss:// URL")
	}
	if endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return nil, fmt.Errorf("ONEBOT_WS_URL must not contain user info, query parameters or a fragment; configure authentication with Token")
	}
	return endpoint, nil
}
