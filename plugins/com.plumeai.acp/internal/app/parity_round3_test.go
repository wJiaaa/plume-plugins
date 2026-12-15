package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestSystemPromptAppendRealAgyMetaPathAndGroupedConfigOptions(t *testing.T) {
	initRes := &acpkit.InitializeResult{
		Capabilities: acpkit.AgentCapabilities{
			Meta: map[string]any{
				"antigravity": map[string]any{
					"systemPrompt": map[string]any{"append": true},
				},
			},
		},
	}
	delivery := ResolveSystemPromptDelivery(antigravity.DefaultDialect, initRes, "Be concise.")
	if delivery.SessionMeta == nil || delivery.FallbackText != "" {
		t.Fatalf("expected native SessionMeta delivery for capabilities._meta.antigravity.systemPrompt.append, got %+v", delivery)
	}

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
	parsed, err := acpkit.DecodeConfigOption(rawOpt)
	if err != nil {
		t.Fatalf("DecodeConfigOption failed: %v", err)
	}
	if parsed.ConfigID != "model" || len(parsed.Options) != 3 || parsed.Options[0].Value != "gemini-2.5-pro" || parsed.Options[2].Value != "claude-sonnet" {
		t.Fatalf("expected 3 flattened options with ConfigID=model, got %+v", parsed)
	}
}

func TestPromptBlocksBMPAndAudioAndEmbeddedTextResource(t *testing.T) {
	// 验证未宣告 promptCapabilities 时默认 Image=false（移除旧默认 Image:true）。
	if defCaps := ResolvePromptCapabilities(&acpkit.InitializeResult{}); defCaps.Image {
		t.Fatalf("expected default Image=false when unadvertised, got %+v", defCaps)
	}
	initRes := &acpkit.InitializeResult{
		Capabilities: acpkit.AgentCapabilities{
			Session: acpkit.SessionCapabilities{
				Prompt: acpkit.PromptCapabilities{
					Image:           true,
					Audio:           true,
					EmbeddedContext: true,
				},
			},
		},
	}
	caps := ResolvePromptCapabilities(initRes)
	if !caps.Image || !caps.Audio || !caps.EmbeddedContext {
		t.Fatalf("expected all prompt capabilities enabled, got %+v", caps)
	}

	var gotBlocks []acpkit.ContentBlock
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
