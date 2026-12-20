// default_model.go 负责在 Magpie 选定或清空默认模型时安全接管并恢复 Plume 全局默认模型。
package magpie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
)

// DefaultModelHost 抽象宿主全局默认模型读写能力，便于单测隔离（生产环境直接由 *pluginsdk.Host 满足）。
type DefaultModelHost interface {
	DefaultModel(ctx context.Context) (string, error)
	SetDefaultModel(ctx context.Context, modelID string) error
}

type defaultModelState struct {
	// Applied 是最近一次按 Magpie 设定为 Plume 默认模型的引用。
	Applied string `json:"applied,omitempty"`
	// Previous 是被 Magpie 接管前 Plume 原有的默认模型引用。
	Previous string `json:"previous,omitempty"`
}

// SyncDefaultModel 按 credentials.json 中的 defaultModel 同步 Plume 全局默认模型：
// - Magpie 选中新模型时记录原默认模型并切换，只有切成功才持久化状态；
// - Magpie 清空或断开时，仅当 Plume 当前默认模型仍等于上次 Magpie 设定的模型才换回原默认模型；
// - 重启或未变更时不覆盖用户在 Plume 中手动切换的模型。
func SyncDefaultModel(ctx context.Context, dataDir string, host DefaultModelHost, wanted string, logf func(string, ...any)) error {
	if host == nil || strings.TrimSpace(dataDir) == "" {
		return nil
	}
	wanted = strings.TrimSpace(wanted)
	state := readDefaultModelState(dataDir)
	if wanted == state.Applied {
		return nil
	}

	if wanted != "" {
		prev := state.Previous
		if state.Applied == "" {
			if cur, err := host.DefaultModel(ctx); err == nil {
				prev = strings.TrimSpace(cur)
			} else if logf != nil {
				logf("read current default model failed: %v", err)
			}
		}
		if err := host.SetDefaultModel(ctx, wanted); err != nil {
			return err
		}
		return writeDefaultModelState(dataDir, defaultModelState{
			Applied:  wanted,
			Previous: prev,
		})
	}

	if state.Previous != "" && state.Applied != "" {
		cur, err := host.DefaultModel(ctx)
		if err == nil && strings.TrimSpace(cur) == state.Applied {
			if serr := host.SetDefaultModel(ctx, state.Previous); serr != nil && logf != nil {
				logf("restore previous default model %q failed: %v", state.Previous, serr)
			}
		}
	}
	return writeDefaultModelState(dataDir, defaultModelState{})
}

func readDefaultModelState(dataDir string) defaultModelState {
	raw, err := os.ReadFile(DefaultModelStatePath(dataDir))
	if err != nil {
		return defaultModelState{}
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 {
		return defaultModelState{}
	}
	var st defaultModelState
	if err := json.Unmarshal(trimmed, &st); err != nil {
		return defaultModelState{}
	}
	st.Applied = strings.TrimSpace(st.Applied)
	st.Previous = strings.TrimSpace(st.Previous)
	return st
}

func writeDefaultModelState(dataDir string, st defaultModelState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := atomicWriteFile(DefaultModelStatePath(dataDir), raw, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
