// live.go 消费宿主推送的归属会话实时运行态帧（session.live），维护每会话的实时流式正文与侧栏摘要缓存，
// 向前端推送 bots.session.live 事件，并在 bots.list / bots.group.state 中提供 metas 与 lives 快照。
package bots

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const maxLiveStreamingBytes = 128 * 1024

// SessionMeta 是拍档私聊会话给左栏展示的轻量摘要，字段与前端 ui/types.ts SessionMeta 对齐。
type SessionMeta struct {
	Preview          string `json:"preview,omitempty"`
	UpdatedAt        int64  `json:"updatedAt"`
	Running          bool   `json:"running,omitempty"`
	AwaitingApproval bool   `json:"awaitingApproval,omitempty"`
	Failed           bool   `json:"failed,omitempty"`
	ModelID          string `json:"modelId,omitempty"`
}

// SessionLive 是群成员回复进行中的实时运行态快照，字段与前端 ui/types.ts SessionLive 对齐。
type SessionLive struct {
	Activity         string `json:"activity,omitempty"`
	StreamingText    string `json:"streamingText,omitempty"`
	AwaitingApproval bool   `json:"awaitingApproval,omitempty"`
}

type sessionLiveTrack struct {
	seq       uint64
	turnID    string
	streamGen uint64
	hydrated  bool
	meta      SessionMeta
	live      SessionLive
}

type sessionLivePayload struct {
	SessionID string       `json:"sessionId"`
	Meta      *SessionMeta `json:"meta,omitempty"`
	Live      *SessionLive `json:"live,omitempty"`
}

func (p *botsPlugin) handleSessionLive(ctx context.Context, frame pluginapi.SessionLiveFrame) error {
	sid := strings.TrimSpace(frame.SessionID)
	if sid == "" {
		return nil
	}
	host := p.bindHost(nil)
	locale := pluginapi.LocaleZhHans
	if host != nil {
		locale = host.Locale()
	}

	p.mu.Lock()
	if p.liveState == nil {
		p.liveState = map[string]*sessionLiveTrack{}
	}
	tr := p.liveState[sid]
	if tr == nil {
		tr = &sessionLiveTrack{}
		p.liveState[sid] = tr
	}
	if frame.Seq > 0 && frame.Seq < tr.seq {
		p.mu.Unlock()
		return nil
	}
	if frame.Seq > 0 {
		tr.seq = frame.Seq
	}

	newTurn := frame.TurnID != "" && tr.turnID != "" && frame.TurnID != tr.turnID
	newStream := frame.StreamGen > 0 && tr.streamGen > 0 && frame.StreamGen != tr.streamGen
	if frame.Reset || frame.Gap || newTurn || newStream {
		tr.live.StreamingText = ""
	}
	if frame.TurnID != "" {
		tr.turnID = frame.TurnID
	}
	if frame.StreamGen > 0 {
		tr.streamGen = frame.StreamGen
	}

	running := frame.Running && !frame.Done
	awaiting := frame.Phase == pluginapi.LivePhaseWaitingApproval || frame.WaitingCount > 0
	if frame.TextDelta != "" {
		tr.live.StreamingText = appendBoundedUTF8(tr.live.StreamingText, frame.TextDelta, maxLiveStreamingBytes)
	}

	at := max(frame.FinishedAtMs, max(frame.ObservedAtMs, frame.StartedAtMs))
	if at <= 0 {
		at = time.Now().UnixMilli()
	}
	tr.meta.UpdatedAt = max(tr.meta.UpdatedAt, at)
	tr.meta.Running = running
	tr.meta.AwaitingApproval = awaiting
	if running {
		tr.meta.Failed = false
		tr.live.AwaitingApproval = awaiting
		tr.live.Activity = liveActivityLabel(frame, locale)
		if tr.live.StreamingText != "" {
			tr.meta.Preview = previewOf(tr.live.StreamingText)
		}
	} else {
		if tr.live.StreamingText != "" {
			tr.meta.Preview = previewOf(tr.live.StreamingText)
		}
		tr.live = SessionLive{}
	}

	metaCopy := tr.meta
	liveCopy := tr.live
	p.mu.Unlock()

	if host != nil {
		if raw, err := json.Marshal(sessionLivePayload{
			SessionID: sid,
			Meta:      &metaCopy,
			Live:      &liveCopy,
		}); err == nil {
			p.notifyPayload(ctx, host, "", EventSessionLive, raw)
		}
	}
	return nil
}

func liveActivityLabel(frame pluginapi.SessionLiveFrame, locale string) string {
	for i := len(frame.ActiveTools) - 1; i >= 0; i-- {
		tool := frame.ActiveTools[i]
		if tool.Status == "running" || tool.Status == "pending" {
			if summary := strings.TrimSpace(tool.Summary); summary != "" {
				return summary
			}
			if name := strings.TrimSpace(tool.Name); name != "" {
				return name
			}
		}
	}
	en := pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn
	switch frame.Phase {
	case pluginapi.LivePhaseThinking:
		return pick(en, liveThinkingEN, liveThinkingZH)
	case pluginapi.LivePhaseCompacting:
		return pick(en, liveCompactingEN, liveCompactingZH)
	case pluginapi.LivePhaseStreaming:
		return pick(en, liveStreamingEN, liveStreamingZH)
	default:
		return ""
	}
}

func appendBoundedUTF8(base, delta string, limit int) string {
	if limit <= 0 {
		return ""
	}
	combined := base + delta
	if len(combined) <= limit {
		return combined
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(combined[cut]) {
		cut--
	}
	return combined[:cut]
}

// collectBotMetas 汇总拍档私聊会话的左栏摘要：优先读取内存实时缓存，未水合会话按需经 sessions.read/get 补齐。
func (p *botsPlugin) collectBotMetas(ctx context.Context, host *pluginsdk.Host, bots []Bot) map[string]SessionMeta {
	if len(bots) == 0 {
		return nil
	}
	out := make(map[string]SessionMeta, len(bots))
	var needHydrate []string
	p.mu.Lock()
	for _, b := range bots {
		sid := strings.TrimSpace(b.SessionID)
		if sid == "" {
			continue
		}
		if tr := p.liveState[sid]; tr != nil {
			if tr.meta.UpdatedAt > 0 || tr.meta.Running || tr.meta.AwaitingApproval || tr.meta.Failed || tr.meta.Preview != "" || tr.meta.ModelID != "" {
				out[sid] = tr.meta
			}
			if !tr.hydrated {
				needHydrate = append(needHydrate, sid)
			}
		} else {
			needHydrate = append(needHydrate, sid)
		}
	}
	p.mu.Unlock()

	if host != nil {
		for _, sid := range needHydrate {
			meta, ok := p.hydrateSessionMeta(ctx, host, sid)
			if !ok {
				continue
			}
			p.mu.Lock()
			if p.liveState == nil {
				p.liveState = map[string]*sessionLiveTrack{}
			}
			tr := p.liveState[sid]
			if tr == nil {
				tr = &sessionLiveTrack{}
				p.liveState[sid] = tr
			}
			tr.hydrated = true
			if tr.meta.UpdatedAt == 0 && !tr.meta.Running {
				tr.meta = meta
			} else {
				tr.meta.UpdatedAt = max(tr.meta.UpdatedAt, meta.UpdatedAt)
				if tr.meta.ModelID == "" {
					tr.meta.ModelID = meta.ModelID
				}
				if tr.meta.Preview == "" {
					tr.meta.Preview = meta.Preview
				}
			}
			out[sid] = tr.meta
			p.mu.Unlock()
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (p *botsPlugin) hydrateSessionMeta(ctx context.Context, host *pluginsdk.Host, sid string) (SessionMeta, bool) {
	payload, err := json.Marshal(map[string]string{"sessionId": sid})
	if err != nil {
		return SessionMeta{}, false
	}
	res, err := host.Capability(ctx, pluginapi.CapSessionsRead, "get", "", sid, payload)
	if err != nil || len(res.Data) == 0 {
		return SessionMeta{}, false
	}
	var env struct {
		Session struct {
			Model           string   `json:"model"`
			UpdatedAt       int64    `json:"updatedAt"`
			UpdatedAtUnix   int64    `json:"updatedAtUnix"`
			Running         bool     `json:"running"`
			WaitingApproval bool     `json:"waitingApproval"`
			Status          string   `json:"status"`
			StopReason      string   `json:"stopReason"`
			UserUtterances  []string `json:"userUtterances"`
		} `json:"session"`
	}
	if json.Unmarshal(res.Data, &env) != nil {
		return SessionMeta{}, false
	}
	s := env.Session
	updated := s.UpdatedAt
	if updated == 0 && s.UpdatedAtUnix > 0 {
		updated = s.UpdatedAtUnix * 1000
	}
	preview := ""
	if n := len(s.UserUtterances); n > 0 {
		preview = previewOf(s.UserUtterances[n-1])
	}
	failed := s.Status == "failed" ||
		s.StopReason == stopError ||
		s.StopReason == stopMaxTurns ||
		s.StopReason == stopStalled ||
		s.StopReason == stopInterrupted
	return SessionMeta{
		Preview:          preview,
		UpdatedAt:        updated,
		Running:          s.Running,
		AwaitingApproval: s.WaitingApproval,
		Failed:           failed,
		ModelID:          strings.TrimSpace(s.Model),
	}, true
}

// snapshotGroupLives 返回群组内所有成员会话当前活跃的实时运行态副本，供 bots.group.state 初始水合。
func (p *botsPlugin) snapshotGroupLives(g Group) map[string]SessionLive {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.liveState) == 0 {
		return nil
	}
	var out map[string]SessionLive
	add := func(sid string) {
		sid = strings.TrimSpace(sid)
		if sid == "" {
			return
		}
		tr := p.liveState[sid]
		if tr == nil || (tr.live.Activity == "" && tr.live.StreamingText == "" && !tr.live.AwaitingApproval) {
			return
		}
		if out == nil {
			out = map[string]SessionLive{}
		}
		out[sid] = tr.live
	}
	for _, m := range g.Members {
		for _, sid := range m.sessionIDs() {
			add(sid)
		}
	}
	if rt := p.runtimes[g.ID]; rt != nil {
		for _, r := range rt.rounds {
			for _, j := range r.jobs {
				add(j.SessionID)
			}
		}
	}
	return out
}
