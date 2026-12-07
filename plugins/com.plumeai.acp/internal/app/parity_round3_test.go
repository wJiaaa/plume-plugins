package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestSystemPromptAppendRealAgyMetaPathAndGroupedConfigOptions(t *testing.T) {
	// 1. 真实 agy 路径：agentCapabilities._meta.antigravity.systemPrompt.append == true（中间不含 capabilities）。
	initRes := &acp.InitializeResult{
		AgentCapabilities: map[string]any{
			"_meta": map[string]any{
				"antigravity": map[string]any{
					"systemPrompt": map[string]any{"append": true},
				},
			},
		},
	}
	delivery := ResolveSystemPromptDelivery(initRes, 2, "Be concise.")
	if delivery.SessionMeta == nil || delivery.FallbackText != "" {
		t.Fatalf("expected native SessionMeta delivery for agentCapabilities._meta.antigravity.systemPrompt.append, got %+v", delivery)
	}

	// 2. ACP v2 分组 ConfigOption 反序列化拍平。
	rawOpt := []byte(`{
		"id": "model",
		"category": "model",
		"currentValue": "gemini-2.5-pro",
		"options": [
			{"group": "google", "name": "Google", "options": [
				{"value": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"},
				{"value": "MODEL_PLACEHOLDER_M18", "name": "Internal Placeholder"}
			]},
			{"value": "claude-sonnet", "name": "Claude Sonnet"}
		]
	}`)
	var parsed acp.ConfigOption
	if err := json.Unmarshal(rawOpt, &parsed); err != nil {
		t.Fatalf("unmarshal grouped ConfigOption failed: %v", err)
	}
	if len(parsed.Options) != 3 || parsed.Options[0].Value != "gemini-2.5-pro" || parsed.Options[2].Value != "claude-sonnet" {
		t.Fatalf("expected 3 flattened options, got %+v", parsed.Options)
	}
}

func TestPromptBlocksBMPAndAudioAndEmbeddedTextResource(t *testing.T) {
	initRes := &acp.InitializeResult{
		AgentCapabilities: map[string]any{
			"promptCapabilities": map[string]any{
				"image":           true,
				"audio":           true,
				"embeddedContext": true,
			},
		},
	}
	caps := ResolvePromptCapabilities(initRes)
	if !caps.Image || !caps.Audio || !caps.EmbeddedContext {
		t.Fatalf("expected all prompt capabilities enabled, got %+v", caps)
	}

	var gotBlocks []acp.ContentBlock
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		var err error
		gotBlocks, err = BuildPromptBlocksWithCaps(ctx, run.Host, "inspect all", "", []pluginapi.MediaRef{
			{MediaURI: "media://s/img.bmp", MimeType: "image/bmp"},
			{MediaURI: "media://s/voice.mp3", MimeType: "audio/mpeg"},
			{MediaURI: "media://s/notes.md", MimeType: "text/markdown"},
		}, caps, true)
		if err != nil {
			t.Errorf("BuildPromptBlocksWithCaps failed: %v", err)
		}
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapMediaRW, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var body map[string]any
			_ = json.Unmarshal(req.Payload, &body)
			uri, _ := body["uri"].(string)
			var mime, content string
			switch {
			case strings.HasSuffix(uri, ".bmp"):
				mime, content = "image/bmp", "BMfake"
			case strings.HasSuffix(uri, ".mp3"):
				mime, content = "audio/mpeg", "ID3fake"
			default:
				mime, content = "text/markdown", "# Notes\nhello"
			}
			raw, _ := json.Marshal(map[string]any{
				"mimeType":   mime,
				"dataBase64": base64.StdEncoding.EncodeToString([]byte(content)),
				"size":       len(content),
				"eof":        true,
			})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
	)

	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}
	var sawBMP, sawAudio, sawRes bool
	for _, b := range gotBlocks {
		if b.Type == "image" && b.MimeType == "image/bmp" {
			sawBMP = true
		}
		if b.Type == "audio" && b.MimeType == "audio/mpeg" {
			sawAudio = true
		}
		if b.Type == "resource" && b.Resource != nil && b.Resource.Text == "# Notes\nhello" {
			sawRes = true
		}
	}
	if !sawBMP || !sawAudio || !sawRes {
		t.Fatalf("expected bmp+audio+resource blocks, got bmp=%v audio=%v res=%v blocks=%+v", sawBMP, sawAudio, sawRes, gotBlocks)
	}
}
