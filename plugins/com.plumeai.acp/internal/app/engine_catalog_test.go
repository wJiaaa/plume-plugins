package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestToEngineSlashCommandsSanitizesForV21Schema(t *testing.T) {
	longDesc := strings.Repeat("超长技能描述说明", 40) + "\n\t含控制字符\x00和换行"
	longHint := strings.Repeat("arg-hint-", 20) + "\r\nsecond-line"
	cmds := make([]acpkit.SlashCommand, 0, pluginapi.MaxEngineSlashCommands+10)
	cmds = append(cmds,
		acpkit.SlashCommand{
			Name:        "/flows-task-implement",
			Description: longDesc,
			Input:       &acpkit.SlashCommandInput{Hint: longHint},
		},
		acpkit.SlashCommand{
			Name:        "FLOWS-TASK-IMPLEMENT",
			Description: "duplicate should be dropped",
		},
		acpkit.SlashCommand{
			Name:        "bad name with space",
			Description: "invalid command name",
		},
	)
	for i := 0; i < pluginapi.MaxEngineSlashCommands+5; i++ {
		cmds = append(cmds, acpkit.SlashCommand{
			Name:        fmt.Sprintf("skill-%03d", i),
			Description: "normal description",
		})
	}

	got := toEngineSlashCommands(antigravity.EngineID, antigravity.DefaultDialect, cmds)
	if len(got) != pluginapi.MaxEngineSlashCommands {
		t.Fatalf("expected capped %d commands, got %d", pluginapi.MaxEngineSlashCommands, len(got))
	}
	if got[0].Name != "flows-task-implement" {
		t.Fatalf("unexpected first command name: %q", got[0].Name)
	}

	raw, err := json.Marshal(pluginapi.EngineModelsResponse{
		Models:   []pluginapi.EngineModel{{EngineID: antigravity.EngineID, ModelID: "m1", Name: "Model 1"}},
		Commands: got,
	})
	if err != nil {
		t.Fatalf("marshal EngineModelsResponse: %v", err)
	}
	if _, err := pluginapi.DecodeEngineModelsResponse(raw); err != nil {
		t.Fatalf("sanitized commands must pass v2.1 schema validation: %v", err)
	}
}
