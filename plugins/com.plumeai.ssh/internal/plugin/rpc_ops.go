// rpc_ops.go 实现本机 ~/.ssh/config 与 Excel 导入导出、SFTP 文件管理及批量多机命令 UI RPC。
package sshplugin

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.ssh/internal/sshcore"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (s *Service) rpcImportLocalList() (pluginapi.UIRPCResponse, error) {
	items, err := sshcore.ParseLocalSSHConfig()
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	for i := range items {
		items[i].Duplicate = s.core.Store().HasDuplicateEndpoint(items[i].User, items[i].HostName, items[i].Port)
	}
	return marshalRPC(map[string]any{"hosts": items})
}

func (s *Service) rpcImportLocalCommit(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		Aliases []string `json:"aliases"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	items, err := sshcore.ParseLocalSSHConfig()
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	allow := map[string]bool{}
	for _, a := range in.Aliases {
		if t := strings.ToLower(strings.TrimSpace(a)); t != "" {
			allow[t] = true
		}
	}
	var rows []sshcore.HostInput
	for _, h := range items {
		if len(allow) > 0 && !allow[strings.ToLower(h.Alias)] {
			continue
		}
		rows = append(rows, sshcore.HostInput{
			Name:      h.Alias,
			Address:   h.HostName,
			Port:      h.Port,
			User:      h.User,
			AuthType:  sshcore.AuthTypeAuto,
			KeyPath:   h.IdentityFile,
			ProxyJump: h.ProxyJump,
			Group:     "SSH Config",
		})
	}
	res, err := sshcore.CommitStructuredImport(ctx, s.core.Store(), rows)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	if res.Imported > 0 {
		s.publishEvent(ctx, "ssh.hosts_changed", map[string]any{"imported": res.Imported})
	}
	return marshalRPC(res)
}

func (s *Service) rpcImportXLSXTemplate(raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		Dir string `json:"dir,omitempty"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	dir := strings.TrimSpace(in.Dir)
	if dir == "" {
		dir = sshcore.DefaultDownloadsDir()
	}
	target := filepath.Join(dir, "plume-ssh-hosts-template.xlsx")
	if err := sshcore.ExportTemplate(target); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return marshalRPC(map[string]any{"ok": true, "path": target})
}

func (s *Service) rpcImportXLSXPreview(raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	clean, err := sshcore.ValidateRegularFile(in.Path)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	prev, err := sshcore.ParseImportXLSX(clean, s.core.Store())
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	return marshalRPC(prev.Public())
}

func (s *Service) rpcImportXLSXCommit(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		Path            string `json:"path"`
		SelectedRowNums []int  `json:"selectedRowNums"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	clean, err := sshcore.ValidateRegularFile(in.Path)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	prev, err := sshcore.ParseImportXLSX(clean, s.core.Store())
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	var sel map[int]bool
	if len(in.SelectedRowNums) > 0 {
		sel = make(map[int]bool, len(in.SelectedRowNums))
		for _, n := range in.SelectedRowNums {
			sel[n] = true
		}
	}
	res, err := sshcore.CommitImportSelectedRows(ctx, s.core.Store(), prev, sel)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	if res.Imported > 0 {
		s.publishEvent(ctx, "ssh.hosts_changed", map[string]any{"imported": res.Imported})
	}
	return marshalRPC(res)
}

func (s *Service) rpcSFTPList(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		ConnectionID string `json:"connectionId"`
		Dir          string `json:"dir,omitempty"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	dir := strings.TrimSpace(in.Dir)
	if dir == "" {
		home, err := s.core.SFTPHomeDir(ctx, in.ConnectionID)
		if err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		dir = home
	}
	entries, err := s.core.SFTPListDir(ctx, in.ConnectionID, dir)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return marshalRPC(map[string]any{"dir": dir, "entries": entries})
}

func (s *Service) rpcSFTPUpload(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		ConnectionID string `json:"connectionId"`
		LocalPath    string `json:"localPath"`
		RemoteDir    string `json:"remoteDir"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	snap, err := s.core.StartUpload(s.lifeCtx, in.ConnectionID, in.LocalPath, in.RemoteDir, nil)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	s.publishEvent(ctx, "ssh.transfer", map[string]any{"transfer": snap})
	return marshalRPC(snap)
}

func (s *Service) rpcSFTPDownload(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		ConnectionID string `json:"connectionId"`
		RemotePath   string `json:"remotePath"`
		LocalDir     string `json:"localDir"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	snap, err := s.core.StartDownload(s.lifeCtx, in.ConnectionID, in.RemotePath, in.LocalDir, nil)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	s.publishEvent(ctx, "ssh.transfer", map[string]any{"transfer": snap})
	return marshalRPC(snap)
}

func (s *Service) rpcSFTPMkdir(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		ConnectionID string `json:"connectionId"`
		RemotePath   string `json:"remotePath"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	if err := s.core.SFTPMkdir(ctx, in.ConnectionID, in.RemotePath); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	s.publishEvent(ctx, "ssh.sftp_changed", map[string]any{"connectionId": in.ConnectionID})
	return marshalRPC(map[string]any{"ok": true})
}

func (s *Service) rpcSFTPRename(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		ConnectionID string `json:"connectionId"`
		OldPath      string `json:"oldPath"`
		NewPath      string `json:"newPath"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	if err := s.core.SFTPRename(ctx, in.ConnectionID, in.OldPath, in.NewPath); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	s.publishEvent(ctx, "ssh.sftp_changed", map[string]any{"connectionId": in.ConnectionID})
	return marshalRPC(map[string]any{"ok": true})
}

func (s *Service) rpcSFTPDelete(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		ConnectionID string `json:"connectionId"`
		RemotePath   string `json:"remotePath"`
		IsDir        bool   `json:"isDir"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	if err := s.core.SFTPDelete(ctx, in.ConnectionID, in.RemotePath, in.IsDir); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	s.publishEvent(ctx, "ssh.sftp_changed", map[string]any{"connectionId": in.ConnectionID})
	return marshalRPC(map[string]any{"ok": true})
}

func (s *Service) rpcSFTPCancel(raw json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		TransferID string `json:"transferId"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	if err := s.core.CancelTransfer(in.TransferID); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, err.Error())
	}
	return marshalRPC(map[string]any{"ok": true, "message": copyForLocale(s.currentLocale(host)).msgTransferCanceled})
}

func (s *Service) rpcBatchPrepare(raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		HostIDs []string `json:"hostIds"`
		Command string   `json:"command"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	snap, err := s.core.PrepareBatchSnapshot(in.HostIDs, in.Command)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	return marshalRPC(snap)
}

func (s *Service) rpcBatchExecute(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var snap sshcore.BatchSnapshot
	if err := decodeStrictArgs(raw, &snap); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	results, err := s.core.ExecuteBatch(runCtx, snap, 30*time.Second)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return marshalRPC(map[string]any{"results": results})
}
