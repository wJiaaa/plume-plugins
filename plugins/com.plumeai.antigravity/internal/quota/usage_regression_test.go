package quota

import (
	"context"
	"encoding/json"
	"testing"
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

func TestUsageCircuitResetOnVersionChange(t *testing.T) {
	store := &regQuotaStore{m: map[string]json.RawMessage{}}
	_ = store.Set(context.Background(), UsageCircuitBrokenStoreKey, usageCircuitState{
		Broken:      true,
		Reason:      "old breaker",
		CLIVersion:  "1.5.22",
		Fingerprint: "fp-old",
	})

	// 1. 同版本/指纹仍保持熔断。
	if broken, _ := LoadUsageCircuitStateFor(context.Background(), store, "1.5.22", "fp-old"); !broken {
		t.Fatal("same version/fingerprint must remain circuit broken")
	}
	// 2. CLI 升级（版本或指纹变化）自动重置熔断。
	if broken, _ := LoadUsageCircuitStateFor(context.Background(), store, "1.5.25", "fp-new"); broken {
		t.Fatal("upgraded CLI version/fingerprint must auto-reset usage circuit")
	}
	// 3. 零旧版兼容：不再解析旧版裸布尔值 usage_circuit_broken=true。
	_ = store.Set(context.Background(), UsageCircuitBrokenStoreKey, true)
	if broken, _ := LoadUsageCircuitStateFor(context.Background(), store, "1.5.25", "fp-new"); broken {
		t.Fatal("legacy boolean usage_circuit_broken must not be treated as active circuit breaker")
	}
}
