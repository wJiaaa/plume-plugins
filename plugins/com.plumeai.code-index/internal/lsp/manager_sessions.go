// manager_sessions.go 管理工作区会话引用计数、会话切换/结束即停服以及活跃服务器快照查询。
package lsp

import (
	"context"
	"sort"
	"strings"
)

func (m *Manager) detachSessionLocked(sid string) []*Client {
	root, ok := m.sessionWorkspace[sid]
	if !ok {
		return nil
	}
	delete(m.sessionWorkspace, sid)
	set := m.workspaceSessions[root]
	if set == nil {
		return nil
	}
	delete(set, sid)
	if len(set) > 0 {
		return nil
	}
	delete(m.workspaceSessions, root)
	return m.detachWorkspaceClientsLocked(root)
}

// AttachSession 将会话绑定到指定工作区；若会话先前绑定了其他工作区，自动解绑并在旧工作区会话归零时立即停服。
func (m *Manager) AttachSession(sessionID, workspaceRoot string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || strings.TrimSpace(workspaceRoot) == "" {
		return
	}
	canon := canonicalPath(workspaceRoot)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if prev, ok := m.sessionWorkspace[sid]; ok && sameFilePath(prev, canon) {
		m.mu.Unlock()
		return
	}
	toStop := m.detachSessionLocked(sid)
	m.sessionWorkspace[sid] = canon
	if m.workspaceSessions[canon] == nil {
		m.workspaceSessions[canon] = make(map[string]struct{})
	}
	m.workspaceSessions[canon][sid] = struct{}{}
	m.mu.Unlock()
	m.reportErr(m.shutdownClients(context.Background(), toStop, "last_session_detached"))
}

// DetachSession 解除会话绑定；当对应工作区最后一个绑定会话结束时立即关闭并释放该工作区的全部 LSP 进程。
func (m *Manager) DetachSession(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	m.mu.Lock()
	toStop := m.detachSessionLocked(sid)
	m.mu.Unlock()
	m.reportErr(m.shutdownClients(context.Background(), toStop, "last_session_detached"))
}

// ActiveServers 返回当前池中所有存活或初始化中的语言服务器只读快照。
func (m *Manager) ActiveServers() []ServerStatus {
	m.mu.Lock()
	out := make([]ServerStatus, 0, len(m.clients))
	for k, cli := range m.clients {
		out = append(out, ServerStatus{
			WorkspaceRoot: k.workspaceRoot, Language: k.language,
			ServerName: cli.Spec().Name, PID: cli.PID(), Ready: cli.IsReady(), LastUsed: cli.LastUsed(),
		})
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].WorkspaceRoot != out[j].WorkspaceRoot {
			return out[i].WorkspaceRoot < out[j].WorkspaceRoot
		}
		return out[i].Language < out[j].Language
	})
	return out
}

func (m *Manager) detachWorkspaceClientsLocked(canonRoot string) []*Client {
	var out []*Client
	for k, cli := range m.clients {
		if sameFilePath(k.workspaceRoot, canonRoot) {
			delete(m.clients, k)
			out = append(out, cli)
		}
	}
	return out
}
