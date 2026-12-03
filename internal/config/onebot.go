package config

import (
	"fmt"
	"net/url"
	"strings"
)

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
