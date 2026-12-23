// client_ops.go 封装 Client 的文档同步（didOpen/didChange/didSave/didClose）及全部 LSP 语义查询 RPC 方法。
package lsp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.code-index/internal/lsp/transport"
)

const defaultNotifyWriteTimeout = 5 * time.Second

func (c *Client) notifyWithTimeout(ctx context.Context, method string, params any) error {
	if ctx == nil {
		nCtx, cancel := context.WithTimeout(context.Background(), defaultNotifyWriteTimeout)
		defer cancel()
		return c.conn.NotifyContext(nCtx, method, params)
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		nCtx, cancel := context.WithTimeout(ctx, defaultNotifyWriteTimeout)
		defer cancel()
		return c.conn.NotifyContext(nCtx, method, params)
	}
	return c.conn.NotifyContext(ctx, method, params)
}

// SyncDocument 将磁盘中的最新文本同步给语言服务器（按需 didOpen / didChange / didSave，带写超时保护）。
func (c *Client) SyncDocument(ctx context.Context, absPath, content string, sendSave bool) (string, error) {
	if err := c.readyResult(); err != nil {
		return "", err
	}
	c.Touch()
	canon := canonicalPath(absPath)
	uri := FileURI(canon)
	_, langID, ok := DetectLanguage(canon)
	if !ok {
		langID = string(c.spec.Language)
	}
	sum := sha256.Sum256([]byte(content))

	c.mu.Lock()
	doc, opened := c.docs[uri]
	if !opened {
		doc = &openDoc{uri: uri, languageID: langID, version: 1, hash: sum}
		c.docs[uri] = doc
		c.mu.Unlock()
		err := c.notifyWithTimeout(ctx, "textDocument/didOpen", map[string]any{
			"textDocument": TextDocumentItem{URI: uri, LanguageID: langID, Version: 1, Text: content},
		})
		if err != nil {
			return uri, err
		}
		if sendSave {
			return uri, c.notifyDidSave(ctx, uri, content)
		}
		return uri, nil
	}
	changed := doc.hash != sum
	if changed {
		doc.version++
		doc.hash = sum
	}
	ver := doc.version
	c.mu.Unlock()

	if changed {
		err := c.notifyWithTimeout(ctx, "textDocument/didChange", map[string]any{
			"textDocument":   VersionedTextDocumentIdentifier{URI: uri, Version: ver},
			"contentChanges": []map[string]any{{"text": content}},
		})
		if err != nil {
			return uri, err
		}
	}
	if sendSave {
		return uri, c.notifyDidSave(ctx, uri, content)
	}
	return uri, nil
}

func (c *Client) notifyDidSave(ctx context.Context, uri, content string) error {
	return c.notifyWithTimeout(ctx, "textDocument/didSave", map[string]any{
		"textDocument": TextDocumentIdentifier{URI: uri},
		"text":         content,
	})
}

// Definition 查询指定位置的符号定义位置列表（兼容 Location、[]Location 与 []LocationLink）。
func (c *Client) Definition(ctx context.Context, absPath, content string, pos Position) ([]Location, error) {
	return c.locationRequest(ctx, "textDocument/definition", absPath, content, pos)
}

// Implementation 查询接口或抽象方法的具体实现位置列表。
func (c *Client) Implementation(ctx context.Context, absPath, content string, pos Position) ([]Location, error) {
	return c.locationRequest(ctx, "textDocument/implementation", absPath, content, pos)
}

func (c *Client) locationRequest(ctx context.Context, method, absPath, content string, pos Position) ([]Location, error) {
	uri, err := c.SyncDocument(ctx, absPath, content, false)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	err = c.conn.Call(ctx, method, TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     pos,
	}, &raw)
	if err != nil {
		return nil, err
	}
	return decodeLocations(raw)
}

// References 查询指定位置符号在工作区内的全部引用（含别名导入与重导出链）。
func (c *Client) References(ctx context.Context, absPath, content string, pos Position, includeDeclaration bool) ([]Location, error) {
	uri, err := c.SyncDocument(ctx, absPath, content, false)
	if err != nil {
		return nil, err
	}
	var locs []Location
	err = c.conn.Call(ctx, "textDocument/references", ReferenceParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     pos,
		Context:      ReferenceContext{IncludeDeclaration: includeDeclaration},
	}, &locs)
	return locs, err
}

// Hover 查询指定位置的悬停类型签名与文档说明。
func (c *Client) Hover(ctx context.Context, absPath, content string, pos Position) (*Hover, error) {
	uri, err := c.SyncDocument(ctx, absPath, content, false)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	err = c.conn.Call(ctx, "textDocument/hover", TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     pos,
	}, &raw)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var h Hover
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("decode hover: %w", err)
	}
	return &h, nil
}

// DocumentSymbol 查询单个文件的文档符号（自动兼容层级 DocumentSymbol 与平铺 SymbolInformation）。
func (c *Client) DocumentSymbol(ctx context.Context, absPath, content string) ([]DocumentSymbol, []SymbolInformation, error) {
	uri, err := c.SyncDocument(ctx, absPath, content, false)
	if err != nil {
		return nil, nil, err
	}
	var raw json.RawMessage
	err = c.conn.Call(ctx, "textDocument/documentSymbol", map[string]any{
		"textDocument": TextDocumentIdentifier{URI: uri},
	}, &raw)
	if err != nil {
		return nil, nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "[]" {
		return nil, nil, nil
	}
	var probe []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil || len(probe) == 0 {
		return nil, nil, err
	}
	if _, hasLocation := probe[0]["location"]; hasLocation {
		var flat []SymbolInformation
		if err := json.Unmarshal(raw, &flat); err != nil {
			return nil, nil, fmt.Errorf("decode symbolInformation: %w", err)
		}
		return nil, flat, nil
	}
	var tree []DocumentSymbol
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, nil, fmt.Errorf("decode documentSymbol: %w", err)
	}
	return tree, nil, nil
}

// WorkspaceSymbol 按关键词查询整个工作区的符号定义。
func (c *Client) WorkspaceSymbol(ctx context.Context, query string) ([]SymbolInformation, error) {
	if err := c.readyResult(); err != nil {
		return nil, err
	}
	c.Touch()
	var symbols []SymbolInformation
	err := c.conn.Call(ctx, "workspace/symbol", map[string]any{"query": query}, &symbols)
	return symbols, err
}

// CallHierarchy 查询指定位置符号的上下游调用层级（direction 可为 "incoming"、"outgoing" 或 "both"）。
func (c *Client) CallHierarchy(
	ctx context.Context,
	absPath, content string,
	pos Position,
	direction string,
) ([]CallHierarchyItem, []CallHierarchyIncomingCall, []CallHierarchyOutgoingCall, error) {
	uri, err := c.SyncDocument(ctx, absPath, content, false)
	if err != nil {
		return nil, nil, nil, err
	}
	var items []CallHierarchyItem
	err = c.conn.Call(ctx, "textDocument/prepareCallHierarchy", TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     pos,
	}, &items)
	if err != nil || len(items) == 0 {
		return items, nil, nil, err
	}
	dir := strings.ToLower(strings.TrimSpace(direction))
	if dir == "" {
		dir = "both"
	}
	var incoming []CallHierarchyIncomingCall
	var outgoing []CallHierarchyOutgoingCall
	if dir == "incoming" || dir == "both" {
		if err := c.conn.Call(ctx, "callHierarchy/incomingCalls", map[string]any{"item": items[0]}, &incoming); err != nil {
			return items, nil, nil, err
		}
	}
	if dir == "outgoing" || dir == "both" {
		if err := c.conn.Call(ctx, "callHierarchy/outgoingCalls", map[string]any{"item": items[0]}, &outgoing); err != nil {
			return items, incoming, nil, err
		}
	}
	return items, incoming, outgoing, nil
}

// Rename 请求语言服务器计算跨文件语义重命名所需的 WorkspaceEdit。
func (c *Client) Rename(ctx context.Context, absPath, content string, pos Position, newName string) (*WorkspaceEdit, error) {
	uri, err := c.SyncDocument(ctx, absPath, content, false)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	err = c.conn.Call(ctx, "textDocument/rename", RenameParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     pos,
		NewName:      newName,
	}, &raw)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return &WorkspaceEdit{}, nil
	}
	var edit WorkspaceEdit
	if err := json.Unmarshal(raw, &edit); err != nil {
		return nil, fmt.Errorf("decode rename workspaceEdit: %w", err)
	}
	return &edit, nil
}

func decodeLocations(raw json.RawMessage) ([]Location, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var single Location
		if err := json.Unmarshal(raw, &single); err != nil {
			return nil, fmt.Errorf("decode location: %w", err)
		}
		if single.URI == "" {
			return nil, nil
		}
		return []Location{single}, nil
	}
	var probe []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil || len(probe) == 0 {
		return nil, err
	}
	if _, isLink := probe[0]["targetUri"]; isLink {
		var links []LocationLink
		if err := json.Unmarshal(raw, &links); err != nil {
			return nil, fmt.Errorf("decode locationLinks: %w", err)
		}
		out := make([]Location, 0, len(links))
		for _, lk := range links {
			rng := lk.TargetSelectionRange
			if rng.Start == (Position{}) && rng.End == (Position{}) {
				rng = lk.TargetRange
			}
			out = append(out, Location{URI: lk.TargetURI, Range: rng})
		}
		return out, nil
	}
	var locs []Location
	if err := json.Unmarshal(raw, &locs); err != nil {
		return nil, fmt.Errorf("decode location slice: %w", err)
	}
	return locs, nil
}

func (c *Client) handleServerRequest(method string, params json.RawMessage) (any, *transport.RPCError) {
	switch method {
	case "workspace/configuration":
		var req struct {
			Items []json.RawMessage `json:"items"`
		}
		if json.Unmarshal(params, &req) == nil {
			res := make([]any, len(req.Items))
			for i := range res {
				res[i] = map[string]any{}
			}
			return res, nil
		}
		return []any{}, nil
	case "workspace/workspaceFolders":
		return []map[string]any{{"uri": c.rootURI, "name": filepath.Base(c.workspaceRoot)}}, nil
	case "window/workDoneProgress/create", "client/registerCapability", "client/unregisterCapability":
		return nil, nil
	default:
		return nil, nil
	}
}
