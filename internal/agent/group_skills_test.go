package agent

import (
	"context"
	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/config"
	"project-yume/internal/skill"
	"strings"
	"testing"
)

func TestGroupSkillProgramLoadsOnlySelectedApprovedBody(t *testing.T) {
	for _, name := range []string{"comfort", "", "unsafe", "invented"} {
		t.Run(name, func(t *testing.T) {
			provider := &finalReplyProvider{respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
				return openai.ChatCompletionMessage{Role: "assistant", Content: `{"name":"` + name + `"}</think>`}, nil
			}}
			runtime, _ := newFinalReplyTestRuntime(t, provider, 1)
			cfg := config.GetConfig()
			cfg.EnableSkills = true
			manager := skill.GetManager()
			old := manager.List()
			t.Cleanup(func() { manager.ReplacePackages(old) })
			manager.ReplacePackages([]skill.Package{
				{Name: "comfort", Description: "轻微吐槽时简短承接", Enabled: true, Body: "APPROVED BODY", Frontmatter: map[string]any{"group_reviewed": true, "read_only": true, "chat_scope": "group"}},
				{Name: "unsafe", Description: "UNAPPROVED DESCRIPTION", Enabled: true, Body: "UNSAFE BODY"},
			})
			turn := NewTurnContext(TurnInput{GroupID: 42, SessionID: "group:42", UserID: 1, Message: "又卡了"})
			runtime.resolveSkillsForTurn(context.Background(), turn)
			contextText := buildCurrentTurnContext(turn)
			if strings.Contains(contextText, "APPROVED BODY") != (name == "comfort") {
				t.Fatal(contextText)
			}
			if strings.Contains(contextText, "UNSAFE BODY") || len(turn.ActivatedSkills()) > 1 || len(turn.SkillCandidates()) != 0 {
				t.Fatal(contextText)
			}
			if len(provider.requests) != 1 || strings.Contains(provider.requests[0].Messages[1].Content, "UNAPPROVED DESCRIPTION") {
				t.Fatal("unreviewed candidate leaked")
			}
		})
	}
}
