// config.go 实现自定义 ACP 插件的命令/参数/环境变量安全校验、配置持久化与自定义方言封装。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	PluginID       = "com.plumeai.acp-custom"
	PluginVersion  = "0.1.0"
	EngineID       = "acp-custom"
	SettingsSlotID = "acp-custom-settings"

	SettingKeyCommand                 = "command"
	SettingKeyArgs                    = "args"
	SettingKeyEnv                     = "env"
	SettingKeyAuthMethod              = "auth_method"
	SettingKeyCompactCommand          = "compact_command"
	SettingKeyAutoCompactEnabled      = "auto_compact_enabled"
	SettingKeyAutoCompactThresholdPct = "auto_compact_threshold_pct"

	DefaultCompactCommand          = "/compact"
	DefaultAutoCompactThresholdPct = 90
	MinAutoCompactThresholdPct     = 70
	MaxAutoCompactThresholdPct     = 95
)

var validEnvKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var forbiddenEnvExact = map[string]bool{
	"NODE_OPTIONS":  true,
	"BASH_ENV":      true,
	"ENV":           true,
	"IFS":           true,
	"GCONV_PATH":    true,
	"PERL5OPT":      true,
	"PYTHONSTARTUP": true,
	"PYTHONPATH":    true,
	"RUBYOPT":       true,
}

// CustomSettings 描述校验归一化后的自定义 ACP 启动配置。
type CustomSettings struct {
	Command                 string            `json:"command"`
	ArgsRaw                 string            `json:"argsRaw"`
	Args                    []string          `json:"args"`
	EnvRaw                  string            `json:"envRaw"`
	Env                     map[string]string `json:"env"`
	AuthMethod              string            `json:"authMethod"`
	CompactCommand          string            `json:"compactCommand"`
	AutoCompactEnabled      bool              `json:"autoCompactEnabled"`
	AutoCompactThresholdPct int               `json:"autoCompactThresholdPct"`
}

func defaultCustomSettings() CustomSettings {
	return CustomSettings{
		CompactCommand:          DefaultCompactCommand,
		AutoCompactEnabled:      false,
		AutoCompactThresholdPct: DefaultAutoCompactThresholdPct,
	}
}

// CustomDialect 实现自定义 ACP 引擎方言（基于 BaseDialect + 可配置压缩斜杠命令）。
type CustomDialect struct {
	acpkit.BaseDialect
	compactCmd string
}

var (
	_ acpkit.Dialect           = CustomDialect{}
	_ acpkit.CompactionDialect = CustomDialect{}
)

// CompactMethod 返回空串（通用自定义 ACP 走可配置的斜杠命令）。
func (CustomDialect) CompactMethod() string { return "" }

// CompactSlashCommand 返回用户配置的压缩斜杠命令（默认 /compact）。
func (d CustomDialect) CompactSlashCommand() string {
	if s := strings.TrimSpace(d.compactCmd); s != "" {
		return s
	}
	return DefaultCompactCommand
}

// ValidateCommand 校验用户配置的 ACP 命令（允许为空表示尚未配置；非空禁止控制字符、空格与 .. 穿越）。
func ValidateCommand(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", errors.New(msgCommandControlChar)
	}
	if strings.ContainsAny(trimmed, " \t") && !isAbsPath(trimmed) {
		return "", errors.New(msgCommandNoSpace)
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, `\`, "/"), "/") {
		if seg == ".." {
			return "", errors.New(msgCommandDotDot)
		}
	}
	return trimmed, nil
}

// ParseCommandArgs 以无 Shell 的引号感知方式解析命令行参数，并通过 StripDangerousCLIArgs 净化。
func ParseCommandArgs(raw string) ([]string, error) {
	if strings.ContainsAny(raw, "\x00\r\n") {
		return nil, errors.New(msgArgsControlChar)
	}
	var (
		args    []string
		buf     strings.Builder
		inToken bool
		quote   byte
		escaped bool
	)
	flush := func() {
		if inToken {
			args = append(args, buf.String())
			buf.Reset()
			inToken = false
		}
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if escaped {
			buf.WriteByte(c)
			inToken = true
			escaped = false
			continue
		}
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			} else {
				buf.WriteByte(c)
				inToken = true
			}
			continue
		}
		if quote == '"' {
			switch c {
			case '\\':
				escaped = true
			case '"':
				quote = 0
			default:
				buf.WriteByte(c)
				inToken = true
			}
			continue
		}
		switch c {
		case ' ', '\t':
			flush()
		case '\\':
			escaped = true
			inToken = true
		case '\'', '"':
			quote = c
			inToken = true
		default:
			buf.WriteByte(c)
			inToken = true
		}
	}
	if escaped {
		return nil, errors.New(msgArgsTrailingEscape)
	}
	if quote != 0 {
		return nil, errors.New(msgArgsUnclosedQuote)
	}
	flush()
	if len(args) == 0 {
		return nil, nil
	}
	return enginekit.StripDangerousCLIArgs(args), nil
}

// ParseEnvSpec 解析换行或分号分隔的 KEY=VALUE 列表，并拒绝任何动态链接/解释器注入类环境变量。
func ParseEnvSpec(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return nil, errors.New(msgInvalidEnvEntry(trimmed))
	}
	entries := splitEnvEntries(trimmed)
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		item := strings.TrimSpace(entry)
		if item == "" || strings.HasPrefix(item, "#") {
			continue
		}
		eq := strings.IndexByte(item, '=')
		if eq <= 0 {
			return nil, errors.New(msgInvalidEnvEntry(item))
		}
		key := strings.TrimSpace(item[:eq])
		val := strings.TrimSpace(item[eq+1:])
		if !validEnvKeyRe.MatchString(key) {
			return nil, errors.New(msgInvalidEnvKey(key))
		}
		if isForbiddenEnvKey(key) {
			return nil, errors.New(msgForbiddenEnvKey(key))
		}
		out[key] = val
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func splitEnvEntries(raw string) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, seg := range strings.Split(line, ";") {
			out = append(out, seg)
		}
	}
	return out
}

func isForbiddenEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if strings.HasPrefix(upper, "DYLD_") || strings.HasPrefix(upper, "LD_") {
		return true
	}
	return forbiddenEnvExact[upper]
}

// ValidateAuthMethod 校验可选 ACP authMethodId。
func ValidateAuthMethod(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if len(v) > 128 || strings.ContainsAny(v, "\x00\r\n") {
		return "", errors.New(msgAuthMethodInvalid)
	}
	return v, nil
}

// ValidateCompactCommand 校验可选压缩斜杠命令（空串归一化为 /compact）。
func ValidateCompactCommand(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return DefaultCompactCommand, nil
	}
	if !strings.HasPrefix(v, "/") || len(v) < 2 || strings.ContainsAny(v, " \t\r\n\x00") {
		return "", errors.New(msgCompactCmdInvalid)
	}
	return v, nil
}

// ValidateThresholdPct 校验主动代压阈值百分比（0 归一化为 90%，允许 70–95%）。
func ValidateThresholdPct(pct int) (int, error) {
	if pct == 0 {
		return DefaultAutoCompactThresholdPct, nil
	}
	if pct < MinAutoCompactThresholdPct || pct > MaxAutoCompactThresholdPct {
		return 0, errors.New(msgInvalidThresholdPct(pct))
	}
	return pct, nil
}

func isAbsPath(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return true
	}
	return len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// ResolveBinarySpec 构造当前自定义命令的二进制解析规格。
func (s CustomSettings) ResolveBinarySpec() enginekit.ResolveBinarySpec {
	cmd := strings.TrimSpace(s.Command)
	if isAbsPath(cmd) {
		return enginekit.ResolveBinarySpec{
			Binary:       filepath.Base(cmd),
			OverridePath: cmd,
			SearchHints:  acpruntime.CommonUserCLIHints(),
		}
	}
	return enginekit.ResolveBinarySpec{
		Binary:      cmd,
		SearchHints: acpruntime.CommonUserCLIHints(),
	}
}

// ProcessSpec 构造常规对话回合的直跑进程启动规格。
func (s CustomSettings) ProcessSpec(cwd string) enginekit.ProcessSpec {
	spec := s.ResolveBinarySpec()
	env := make(map[string]string, len(s.Env))
	for k, v := range s.Env {
		env[k] = v
	}
	return enginekit.ProcessSpec{
		Binary:       spec.Binary,
		OverridePath: spec.OverridePath,
		SearchHints:  spec.SearchHints,
		Args:         append([]string(nil), s.Args...),
		CWD:          strings.TrimSpace(cwd),
		Env:          env,
	}
}

// ProbeProcessSpec 构造用于模型探测与单轮推理的隔离进程规格。
func (s CustomSettings) ProbeProcessSpec() enginekit.ProcessSpec {
	spec := s.ProcessSpec("")
	spec.IsolatedTempDir = true
	return spec
}

// LaunchFingerprint 生成零凭据的配置指纹（仅对环境变量键名排序哈希，绝不把密钥明文写入指纹）。
func (s CustomSettings) LaunchFingerprint(binaryFP string) string {
	h := sha256.New()
	h.Write([]byte(EngineID))
	h.Write([]byte{0})
	h.Write([]byte(s.Command))
	h.Write([]byte{0})
	h.Write([]byte(strings.Join(s.Args, "\x1f")))
	h.Write([]byte{0})
	h.Write([]byte(s.AuthMethod))
	h.Write([]byte{0})
	h.Write([]byte(binaryFP))
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		h.Write([]byte{0})
		h.Write([]byte(k))
		h.Write([]byte{'='})
		vsum := sha256.Sum256([]byte(s.Env[k]))
		h.Write(vsum[:8])
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

func readStringSetting(ctx context.Context, host *pluginsdk.Host, key string) string {
	if host == nil {
		return ""
	}
	raw, ok, err := host.Settings().Get(ctx, key)
	if err != nil || !ok || len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

func readBoolSetting(ctx context.Context, host *pluginsdk.Host, key string) (bool, bool) {
	if host == nil {
		return false, false
	}
	raw, ok, err := host.Settings().Get(ctx, key)
	if err != nil || !ok || len(raw) == 0 {
		return false, false
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, true
	}
	return false, false
}

func readIntSetting(ctx context.Context, host *pluginsdk.Host, key string) (int, bool) {
	if host == nil {
		return 0, false
	}
	raw, ok, err := host.Settings().Get(ctx, key)
	if err != nil || !ok || len(raw) == 0 {
		return 0, false
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n, true
	}
	return 0, false
}

func (p *Plugin) getSettings(ctx context.Context, host *pluginsdk.Host) CustomSettings {
	p.mu.Lock()
	if p.cachedSettings != nil {
		cp := cloneCustomSettings(*p.cachedSettings)
		p.mu.Unlock()
		return cp
	}
	p.mu.Unlock()

	s := defaultCustomSettings()
	if host != nil {
		if raw := readStringSetting(ctx, host, SettingKeyCommand); raw != "" {
			if v, err := ValidateCommand(raw); err == nil {
				s.Command = v
			}
		}
		if raw := readStringSetting(ctx, host, SettingKeyArgs); raw != "" {
			if parsed, err := ParseCommandArgs(raw); err == nil {
				s.ArgsRaw = raw
				s.Args = parsed
			}
		}
		if raw := readStringSetting(ctx, host, SettingKeyEnv); raw != "" {
			if parsed, err := ParseEnvSpec(raw); err == nil {
				s.EnvRaw = raw
				s.Env = parsed
			}
		}
		if raw := readStringSetting(ctx, host, SettingKeyAuthMethod); raw != "" {
			if v, err := ValidateAuthMethod(raw); err == nil {
				s.AuthMethod = v
			}
		}
		if raw := readStringSetting(ctx, host, SettingKeyCompactCommand); raw != "" {
			if v, err := ValidateCompactCommand(raw); err == nil {
				s.CompactCommand = v
			}
		}
		if enabled, ok := readBoolSetting(ctx, host, SettingKeyAutoCompactEnabled); ok {
			s.AutoCompactEnabled = enabled
		}
		if pct, ok := readIntSetting(ctx, host, SettingKeyAutoCompactThresholdPct); ok {
			if v, err := ValidateThresholdPct(pct); err == nil {
				s.AutoCompactThresholdPct = v
			}
		}
	}

	p.mu.Lock()
	cp := cloneCustomSettings(s)
	p.cachedSettings = &cp
	p.mu.Unlock()
	return s
}

func cloneCustomSettings(s CustomSettings) CustomSettings {
	cp := s
	if len(s.Args) > 0 {
		cp.Args = append([]string(nil), s.Args...)
	}
	if len(s.Env) > 0 {
		cp.Env = make(map[string]string, len(s.Env))
		for k, v := range s.Env {
			cp.Env[k] = v
		}
	}
	return cp
}
