// ask_human_test.go 验证单轨 AskHuman 请求构造的选项数裁剪/去重/校验合规性及各类终态答复解析。
package enginekit

import (
	"reflect"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestBuildAndParseSingleAskHumanChoiceAndText(t *testing.T) {
	// 1. choice（2..8 项去重）：选项下标按原始顺序还原为 Label。
	req := BuildSingleAskHumanRequest(SingleAskHumanSpec{
		Question:         "Select targets",
		Header:           "Targets",
		Options:          []string{"api", "ui", "api", "cli"},
		MultiSelect:      true,
		AllowCustomInput: true,
	})
	if err := pluginapi.ValidateAskHumanRequest(req); err != nil {
		t.Fatalf("choice request failed validation: %v", err)
	}
	if len(req.Questions) != 1 || req.Questions[0].Kind != pluginsdk.AskHumanKindChoice || len(req.Questions[0].Options) != 3 {
		t.Fatalf("unexpected choice question: %+v", req.Questions)
	}
	parsed := ParseSingleAskHumanResult(req, pluginsdk.AskHumanResult{
		Outcome: pluginsdk.AskHumanOutcomeAnswered,
		Answers: []pluginsdk.AskHumanAnswer{{QuestionID: DefaultAskHumanQuestionID, Selected: []int{0, 2}, CustomText: "docs"}},
	})
	if !parsed.Answered || parsed.First != "api" || !reflect.DeepEqual(parsed.Values, []string{"api", "cli", "docs"}) {
		t.Fatalf("unexpected parsed choice result: %+v", parsed)
	}

	// 2. 超过 8 项自动截断为 8 项并开放自定义输入，仍通过宿主严格校验。
	many := BuildSingleAskHumanRequest(SingleAskHumanSpec{
		Question: "Pick one",
		Options:  []string{"o1", "o2", "o3", "o4", "o5", "o6", "o7", "o8", "o9", "o10"},
	})
	if err := pluginapi.ValidateAskHumanRequest(many); err != nil {
		t.Fatalf("overflow choice request failed validation: %v", err)
	}
	if len(many.Questions[0].Options) != 8 || !many.Questions[0].AllowCustomInput {
		t.Fatalf("overflow choice must cap at 8 and enable custom input: %+v", many.Questions[0])
	}

	// 3. 0 或 1 项回退为 text 题型（无 options/selectionMode）。
	singleOpt := BuildSingleAskHumanRequest(SingleAskHumanSpec{
		Question: "Enter tag",
		Options:  []string{"v1.0.0"},
	})
	if err := pluginapi.ValidateAskHumanRequest(singleOpt); err != nil {
		t.Fatalf("single-option text request failed validation: %v", err)
	}
	if singleOpt.Questions[0].Kind != pluginsdk.AskHumanKindText || len(singleOpt.Questions[0].Options) != 0 || singleOpt.Questions[0].Placeholder != "v1.0.0" {
		t.Fatalf("unexpected text fallback question: %+v", singleOpt.Questions[0])
	}
	textParsed := ParseSingleAskHumanResult(singleOpt, pluginsdk.AskHumanResult{
		Outcome: pluginsdk.AskHumanOutcomeAnswered,
		Answers: []pluginsdk.AskHumanAnswer{{QuestionID: DefaultAskHumanQuestionID, CustomText: "v2.0.0"}},
	})
	if !textParsed.Answered || textParsed.First != "v2.0.0" {
		t.Fatalf("unexpected text parsed result: %+v", textParsed)
	}

	// 4. 跳过、取消、超时与聊天框回复终态区分。
	if got := ParseSingleAskHumanResult(req, pluginsdk.AskHumanResult{Outcome: pluginsdk.AskHumanOutcomeExpired}); !got.Expired || got.Answered {
		t.Fatalf("expected expired: %+v", got)
	}
	if got := ParseSingleAskHumanResult(req, pluginsdk.AskHumanResult{Outcome: pluginsdk.AskHumanOutcomeDismissed}); !got.Dismissed || got.Answered {
		t.Fatalf("expected dismissed: %+v", got)
	}
	if got := ParseSingleAskHumanResult(req, pluginsdk.AskHumanResult{Outcome: pluginsdk.AskHumanOutcomeRepliedInChat, ChatMessage: "later"}); !got.RepliedInChat || !got.Dismissed || got.ChatMessage != "later" {
		t.Fatalf("expected replied_in_chat: %+v", got)
	}
	if got := ParseSingleAskHumanResult(req, pluginsdk.AskHumanResult{
		Outcome: pluginsdk.AskHumanOutcomeAnswered,
		Answers: []pluginsdk.AskHumanAnswer{{QuestionID: DefaultAskHumanQuestionID, Skipped: true}},
	}); !got.Answered || !got.Skipped {
		t.Fatalf("expected skipped: %+v", got)
	}
}
