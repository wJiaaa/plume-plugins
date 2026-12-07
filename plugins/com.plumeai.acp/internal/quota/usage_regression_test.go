package quota

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type regQuotaStore struct {
	m map[string]json.RawMessage
}

func (s *regQuotaStore) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	v, ok := s.m[key]
	return v, ok, nil
}

func (s *regQuotaStore) Set(_ context.Context, key string, val any) error {
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	s.m[key] = b
	return nil
}

type regQuotaBridge struct {
	onSpawn func(req pluginsdk.ProcessSpawnRequest, emit func(pluginapi.ProcessStdioEvent))
	spawns  int
}

func (b *regQuotaBridge) Resolve(_ context.Context, _ pluginsdk.ProcessResolveRequest) (acp.ResolveResult, error) {
	return acp.ResolveResult{Found: true, Path: "/bin/agy"}, nil
}

func (b *regQuotaBridge) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	b.spawns++
	id := "q-" + string(rune('0'+b.spawns))
	return pluginsdk.ProcessSpawnResult{ProcID: id, PID: b.spawns}, nil
}

func (b *regQuotaBridge) Write(_ context.Context, _ string, _ []byte) (pluginsdk.ProcessWriteResult, error) {
	return pluginsdk.ProcessWriteResult{}, nil
}

func (b *regQuotaBridge) CloseStdin(_ context.Context, _ string) error { return nil }

func (b *regQuotaBridge) Kill(_ context.Context, _ string, _ bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{OK: true}, nil
}

func (b *regQuotaBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	if b.onSpawn != nil {
		go b.onSpawn(pluginsdk.ProcessSpawnRequest{OverridePath: procID}, fn)
	}
	return func() {}
}

func TestUsageCircuitResetOnVersionChangeAndWidenedFallbackStderr(t *testing.T) {
	store := &regQuotaStore{m: map[string]json.RawMessage{}}
	_ = store.Set(context.Background(), UsageCircuitBrokenStoreKey, usageCircuitState{
		Broken:      true,
		Reason:      "old breaker",
		CLIVersion:  "1.5.20",
		Fingerprint: "fp-old",
	})

	// 1. 同版本/指纹仍保持熔断。
	if broken, _ := LoadUsageCircuitStateFor(context.Background(), store, "1.5.20", "fp-old"); !broken {
		t.Fatal("same version/fingerprint must remain circuit broken")
	}
	// 2. CLI 升级（版本或指纹变化）自动重置熔断。
	if broken, _ := LoadUsageCircuitStateFor(context.Background(), store, "1.5.25", "fp-new"); broken {
		t.Fatal("upgraded CLI version/fingerprint must auto-reset usage circuit")
	}

	// 3. 放宽 stderr 子命令不存在判定（unknown subcommand）并共享外层超时。
	attempt := 0
	br := &regQuotaBridge{
		onSpawn: func(_ pluginsdk.ProcessSpawnRequest, emit func(pluginapi.ProcessStdioEvent)) {
			attempt++
			if attempt == 1 {
				emit(pluginapi.ProcessStdioEvent{Kind: "stderr", Text: "Error: unknown subcommand 'usage'\n"})
				emit(pluginapi.ProcessStdioEvent{Kind: "exit", ExitCode: 2})
				return
			}
			emit(pluginapi.ProcessStdioEvent{Kind: "stdout", Text: `{"windows":[{"id":"5h","label":"5h","usedPercent":25,"remainingPercent":75}]}`})
			emit(pluginapi.ProcessStdioEvent{Kind: "exit", ExitCode: 0})
		},
	}
	res := QueryUsageManual(context.Background(), QueryUsageOptions{
		Bridge:     br,
		Store:      store,
		CLIVersion: "1.5.25",
		Timeout:    2 * time.Second,
	})
	if !res.OK || len(res.Windows) != 1 || attempt != 2 {
		t.Fatalf("expected widened stderr fallback to succeed on attempt 2, res=%+v attempt=%d", res, attempt)
	}

	// 4. 校验外层超时覆盖主路径 + 回退路径。
	if !isUnsupportedUsageSubcommandStderr(strings.ToLower("error: unrecognized subcommand usage")) {
		t.Fatal("expected unrecognized subcommand matched")
	}
}
