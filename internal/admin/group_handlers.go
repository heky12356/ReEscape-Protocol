package admin

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"project-yume/internal/config"
	"project-yume/internal/memory"

	"github.com/gin-gonic/gin"
)

func (s *server) handleGroupConfig(c *gin.Context) {
	cfg := config.GetConfig()
	c.JSON(200, struct {
		config.GroupChatConfig
		StyleLearningEnabled bool `json:"styleLearningEnabled"`
	}{cfg.GroupChat, cfg.EnableStyleLearning})
}
func (s *server) handlePutGroupConfig(c *gin.Context) {
	var request struct {
		config.GroupChatConfig
		StyleLearningEnabled *bool `json:"styleLearningEnabled"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	settings := request.GroupChatConfig
	if err := config.ValidateGroupChatConfig(settings); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	data, _ := json.Marshal(settings)
	value := string(data)
	envPath := resolveEnvFilePath(config.GetConfig().EnvFile)
	original, readErr := os.ReadFile(envPath)
	if readErr != nil && !os.IsNotExist(readErr) {
		c.JSON(500, gin.H{"error": readErr.Error()})
		return
	}
	updates := map[string]string{"GROUP_CHAT_CONFIG": value}
	if request.StyleLearningEnabled != nil {
		updates["ENABLE_STYLE_LEARNING"] = strconv.FormatBool(*request.StyleLearningEnabled)
	}
	if err := upsertEnvFile(envPath, updates); err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	previous := map[string]string{}
	existed := map[string]bool{}
	for key, value := range updates {
		previous[key], existed[key] = os.LookupEnv(key)
		_ = os.Setenv(key, value)
	}
	if err := s.reloadConfig(); err != nil {
		for key, value := range previous {
			if existed[key] {
				_ = os.Setenv(key, value)
			} else {
				_ = os.Unsetenv(key)
			}
		}
		var rollbackErr error
		if os.IsNotExist(readErr) {
			rollbackErr = os.Remove(envPath)
		} else {
			rollbackErr = os.WriteFile(envPath, original, 0600)
		}
		if rollbackErr != nil {
			c.JSON(500, gin.H{"error": fmt.Sprintf("reload failed: %v; restoring configuration failed: %v", err, rollbackErr)})
			return
		}
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	s.handleGroupConfig(c)
}

func (s *server) handleSessionRequests(c *gin.Context) {
	if s.stateQueryStore(c) == nil {
		return
	}
	before := int64(0)
	limit := 25
	for key, values := range c.Request.URL.Query() {
		if (key != "before" && key != "limit") || len(values) != 1 {
			c.JSON(400, gin.H{"error": "invalid query parameter"})
			return
		}
	}
	if raw := c.Query("before"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			c.JSON(400, gin.H{"error": "invalid before cursor"})
			return
		}
		before = v
	}
	if raw := c.Query("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 100 {
			c.JSON(400, gin.H{"error": "limit must be 1-100"})
			return
		}
		limit = v
	}
	records, err := s.persistence.Requests(c.Request.Context(), c.Param("id"), before, limit)
	if err != nil {
		stateQueryError(c, err)
		return
	}
	next := int64(0)
	if len(records) == limit {
		next = records[len(records)-1].Sequence
	}
	c.JSON(200, gin.H{"requests": records, "nextBefore": next})
}
func (s *server) handleSessionRequest(c *gin.Context) {
	if s.stateQueryStore(c) == nil {
		return
	}
	record, err := s.persistence.Request(c.Request.Context(), c.Param("id"), c.Param("request"))
	if err != nil {
		stateQueryError(c, err)
		return
	}
	c.JSON(200, record)
}
func (s *server) handleStyles(c *gin.Context) {
	c.JSON(200, gin.H{"styles": memory.GetStyleManager().AllStyles(config.GetConfig().Character)})
}
func (s *server) handlePersonality(c *gin.Context) {
	c.JSON(200, gin.H{"changes": memory.GetPersonalityManager().List(config.GetConfig().Character)})
}
func (s *server) handlePersonalityStatus(c *gin.Context) {
	var req struct {
		Status string `json:"status"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if err := memory.GetPersonalityManager().SetStatus(c.Param("id"), req.Status); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if err := memory.GetPersonalityManager().Flush(); err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, gin.H{"status": req.Status})
}

func (s *server) sqliteLogContent(c *gin.Context, stream bool) {
	setNoCacheHeaders(c)
	kind := strings.TrimSpace(c.Query("file"))
	if kind == "" {
		kind = "application"
	}
	if kind != "application" && kind != "ai_raw" {
		c.JSON(400, gin.H{"error": "unknown database log"})
		return
	}
	limit := defaultLogLines
	if raw := c.Query("lines"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > maxLogLines {
			c.JSON(400, gin.H{"error": "invalid lines"})
			return
		}
		limit = v
	}
	load := func(after int64, tail bool) (string, int64, error) {
		query := "SELECT sequence,payload FROM runtime_logs WHERE kind=? AND sequence>? ORDER BY sequence"
		if tail {
			query += " DESC"
		}
		query += " LIMIT ?"
		rows, err := s.persistence.Database().QueryContext(c.Request.Context(), query, kind, after, limit)
		if err != nil {
			return "", after, err
		}
		defer rows.Close()
		texts := []string{}
		last := after
		for rows.Next() {
			var seq int64
			var text string
			if err = rows.Scan(&seq, &text); err != nil {
				return "", after, err
			}
			if seq > last {
				last = seq
			}
			texts = append(texts, text)
		}
		content := ""
		if tail {
			for i := len(texts) - 1; i >= 0; i-- {
				content += texts[i] + "\n"
			}
		} else {
			for _, text := range texts {
				content += text + "\n"
			}
		}
		return content, last, rows.Err()
	}
	content, cursor, err := load(0, true)
	if err != nil {
		c.JSON(500, gin.H{"error": "read database logs failed"})
		return
	}
	if !stream {
		c.JSON(200, logContentResponse{File: kind, Lines: limit, Content: content})
		return
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Accel-Buffering", "no")
	send := func(event string, value any) bool {
		data, _ := json.Marshal(value)
		if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		c.Writer.Flush()
		return true
	}
	if !send("init", gin.H{"file": kind, "content": content}) {
		return
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-ticker.C:
			content, next, err := load(cursor, false)
			if err != nil {
				return
			}
			cursor = next
			if content != "" {
				if !send("append", gin.H{"file": kind, "content": content}) {
					return
				}
			} else if !send("ping", gin.H{"ts": time.Now().Unix()}) {
				return
			}
		}
	}
}

func (s *server) handleGroupObservations(c *gin.Context) {
	if s.stateQueryStore(c) == nil {
		return
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(c.Param("id"), "group:"), 10, 64)
	if err != nil || id <= 0 || fmt.Sprintf("group:%d", id) != c.Param("id") {
		c.JSON(400, gin.H{"error": "a group session is required"})
		return
	}
	after := int64(0)
	if raw := c.Query("after"); raw != "" {
		after, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || after < 0 {
			c.JSON(400, gin.H{"error": "invalid observation cursor"})
			return
		}
	}
	events, err := s.persistence.GroupEvents(c.Request.Context(), id, after, 50)
	if err != nil {
		stateQueryError(c, err)
		return
	}
	next := int64(0)
	if len(events) == 50 {
		next = events[len(events)-1].Sequence
	}
	c.JSON(200, gin.H{"events": events, "nextAfter": next})
}
