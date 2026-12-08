// pr1_questions_test.go 验证 PR-1 0.174 AsyncUserInputQuestion.title 解析与重试终态正文去重。
package translator

import (
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestAgentMessageAsyncQuestionsTitleAndPhase(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
	})

	err := tr.HandleNotification("item/completed", map[string]any{
		"turnId": "t1",
		"item": map[string]any{
			"id":       "msg-1",
			"type":     "agentMessage",
			"phase":    "final_answer",
			"delivery": "async",
			"text":     "请确认部署目标：",
			"questions": []any{
				map[string]any{
					"title":   "目标环境是哪一个？",
					"options": []any{"staging", "production"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	res := tr.BuildResult("done", "")
	if !strings.Contains(res.Text, "目标环境是哪一个？") {
		t.Fatalf("expected 0.174 AsyncUserInputQuestion.title rendered in output, got %q", res.Text)
	}
	if !strings.Contains(res.Text, "- staging") || !strings.Contains(res.Text, "- production") {
		t.Fatalf("expected options rendered in output, got %q", res.Text)
	}

	// 同内容 final_answer 重复完成不应拼出双份正文。
	err = tr.HandleNotification("item/completed", map[string]any{
		"turnId": "t1",
		"item": map[string]any{
			"id":    "msg-1-retry",
			"type":  "agentMessage",
			"phase": "final_answer",
			"text":  "请确认部署目标：",
			"questions": []any{
				map[string]any{
					"title":   "目标环境是哪一个？",
					"options": []any{"staging", "production"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	res2 := tr.BuildResult("done", "")
	if strings.Count(res2.Text, "目标环境是哪一个？") != 1 {
		t.Fatalf("duplicate final_answer should not repeat question text, got %q", res2.Text)
	}
}
