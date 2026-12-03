package tools

import (
	"fmt"
	"strings"
)

type Policy struct {
	AllowWriteTools bool
	SessionID       string
}

func (p Policy) IsAvailable(tool Tool) bool {
	if tool == nil {
		return false
	}
	if strings.HasPrefix(p.SessionID, "group:") && !GroupToolAllowed(tool.Name()) {
		return false
	}
	if !tool.ReadOnly() && !p.AllowWriteTools {
		return false
	}
	return true
}

// Personal schedules, profiles and affection cannot be read from a public scene.
func GroupToolAllowed(name string) bool {
	switch name {
	case "get_memory_context", "get_current_time_context", "list_image_assets", "save_image_asset", "search_web", "fetch_web_page", "web_search", "web_fetch", "remember_fact":
		return true
	}
	return false
}

func (p Policy) Check(tool Tool) error {
	if tool == nil {
		return fmt.Errorf("tool is nil")
	}
	if !p.IsAvailable(tool) {
		return fmt.Errorf("write tool disabled by policy: %s", tool.Name())
	}
	return nil
}
