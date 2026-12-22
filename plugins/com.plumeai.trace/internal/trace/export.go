// export.go 负责生成二次脱敏的 JSON 与 Markdown 调用轨迹导出内容，并通过插件临时区与 files.export/save_as 落盘。
package trace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const envPlumeTempDir = "PLUME_TEMP_DIR"

// ExportSaveOptions 配置单次调用轨迹导出的格式、会话标题、条目集合与手势令牌。
type ExportSaveOptions struct {
	Format       string // "json" | "md"
	SessionTitle string
	Locale       string
	GestureToken string
	TempDir      string
	Entries      []TraceEntry
}

// ExportSaveOutcome 描述导出落盘后的摘要反馈。
type ExportSaveOutcome struct {
	Format    string `json:"format"`
	Count     int    `json:"count"`
	Bytes     int    `json:"bytes"`
	Path      string `json:"path,omitempty"`
	Cancelled bool   `json:"cancelled,omitempty"`
}

// ExportJSON 将轨迹条目序列化为二次脱敏后的格式化 JSON。
func ExportJSON(entries []TraceEntry) ([]byte, error) {
	if entries == nil {
		entries = []TraceEntry{}
	}
	raw, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return nil, err
	}
	return []byte(RedactText(string(raw))), nil
}

// ExportMarkdown 将轨迹条目格式化为二次脱敏后的 Markdown 文档。
func ExportMarkdown(title, locale string, entries []TraceEntry) string {
	var b strings.Builder
	heading := strings.TrimSpace(title)
	if heading == "" {
		heading = DefaultExportHeading(locale)
	}
	fmt.Fprintf(&b, "# %s\n\n", RedactText(heading))
	for _, e := range entries {
		fmt.Fprintf(&b, "## #%d %s · %s\n\n", e.Seq, string(e.Source), RedactText(e.Summary))
		if e.TS > 0 {
			b.WriteString(time.UnixMilli(e.TS).UTC().Format(time.RFC3339))
			b.WriteString("\n\n")
		}
		if e.Request != nil {
			var metaParts []string
			if e.Request.MessageCount > 0 {
				metaParts = append(metaParts, fmt.Sprintf("messages=%d", e.Request.MessageCount))
			}
			if e.Request.ToolCount > 0 {
				metaParts = append(metaParts, fmt.Sprintf("tools=%d", e.Request.ToolCount))
			}
			if strings.TrimSpace(e.Request.StopReason) != "" {
				metaParts = append(metaParts, "stop="+e.Request.StopReason)
			}
			if len(metaParts) > 0 {
				b.WriteString(strings.Join(metaParts, " · "))
				b.WriteString("\n\n")
			}
		}
		var blocks []string
		if d := strings.TrimSpace(e.Detail); d != "" {
			blocks = append(blocks, RedactText(d))
		}
		if in := strings.TrimSpace(e.Input); in != "" {
			blocks = append(blocks, RedactText(in))
		}
		if out := strings.TrimSpace(e.Output); out != "" {
			blocks = append(blocks, RedactText(out))
		}
		if len(blocks) > 0 {
			b.WriteString(strings.Join(blocks, "\n\n"))
			b.WriteString("\n\n")
		}
	}
	return b.String()
}

// PreparedExport 描述已写入插件受控临时区的待另存为导出文件，调用方须确保最终调用 Cleanup 删除临时文件。
type PreparedExport struct {
	Format   string
	Filename string
	Title    string
	TempPath string
	Count    int
	Bytes    int
}

// Cleanup 删除已生成的导出临时文件（幂等安全）。
func (p *PreparedExport) Cleanup() {
	if p == nil || p.TempPath == "" {
		return
	}
	_ = os.Remove(p.TempPath)
}

// PrepareExport 生成二次脱敏的导出内容并落盘至插件受控临时区，等待后续调用 files.export/save_as。
func PrepareExport(opts ExportSaveOptions) (*PreparedExport, error) {
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	var (
		data     []byte
		filename string
		ext      string
		err      error
	)
	if format == "md" || format == "markdown" {
		format = "md"
		ext = "md"
		filename = "trajectory.md"
		data = []byte(ExportMarkdown(opts.SessionTitle, opts.Locale, opts.Entries))
	} else {
		format = "json"
		ext = "json"
		filename = "trajectory.json"
		data, err = ExportJSON(opts.Entries)
		if err != nil {
			return nil, fmt.Errorf("encode json export: %w", err)
		}
	}

	tmpDir := resolveTempDir(opts.TempDir)
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("create export temp dir: %w", err)
	}
	tmpFile, err := os.CreateTemp(tmpDir, "plume-trace-export-*."+ext)
	if err != nil {
		return nil, fmt.Errorf("create export temp file: %w", err)
	}
	tmpPath := tmpFile.Name()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("write export temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("close export temp file: %w", err)
	}
	_ = os.Chmod(tmpPath, 0o600)

	return &PreparedExport{
		Format:   format,
		Filename: filename,
		Title:    ExportDialogTitle(opts.Locale),
		TempPath: tmpPath,
		Count:    len(opts.Entries),
		Bytes:    len(data),
	}, nil
}

// SavePreparedExport 调用宿主 files.export/save_as 弹出系统另存为对话框，并在对话框结束后清理临时文件。
func SavePreparedExport(ctx context.Context, host *pluginsdk.Host, prep *PreparedExport, gestureToken string) (ExportSaveOutcome, error) {
	defer prep.Cleanup()
	if prep == nil {
		return ExportSaveOutcome{}, fmt.Errorf("nil prepared export")
	}
	res, err := host.FilesExport().SaveAs(ctx, pluginsdk.FileSaveAsRequest{
		Title:        prep.Title,
		Filename:     prep.Filename,
		GestureToken: gestureToken,
		SourcePath:   prep.TempPath,
	})
	if err != nil {
		return ExportSaveOutcome{}, err
	}
	return ExportSaveOutcome{
		Format:    prep.Format,
		Count:     prep.Count,
		Bytes:     prep.Bytes,
		Path:      res.Path,
		Cancelled: res.Cancelled,
	}, nil
}

// SaveExport 生成脱敏导出文件写入受控临时区，并调用宿主 files.export/save_as 弹出系统另存为对话框。
func SaveExport(ctx context.Context, host *pluginsdk.Host, opts ExportSaveOptions) (ExportSaveOutcome, error) {
	prep, err := PrepareExport(opts)
	if err != nil {
		return ExportSaveOutcome{}, err
	}
	return SavePreparedExport(ctx, host, prep, opts.GestureToken)
}

func resolveTempDir(override string) string {
	if d := strings.TrimSpace(override); d != "" {
		return d
	}
	if d := strings.TrimSpace(os.Getenv(envPlumeTempDir)); d != "" {
		return d
	}
	return os.TempDir()
}
