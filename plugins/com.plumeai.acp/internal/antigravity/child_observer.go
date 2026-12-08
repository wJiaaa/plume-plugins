// child_observer.go 实现 Antigravity 本地只读子代理与 Swarm 观察器：
// 定时扫描 <geminiDir>/antigravity-cli/brain/<rootSessionId>/.system_generated/{subagents,swarm}
// 与子会话 transcript.jsonl 增量日志，合成标准 antigravity/session/child_update 事件。
package antigravity

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	DefaultChildObserverInterval = 400 * time.Millisecond
	maxObservedChildren          = 16
	maxSubagentMetaBytes         = 64 * 1024
	maxSwarmMembersBytes         = 256 * 1024
	maxTranscriptReadPerTick     = 256 * 1024
)

var safeConversationIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,127}$`)

type observedChild struct {
	id             string
	label          string
	agent          string
	description    string
	prompt         string
	model          string
	state          string
	emittedLabel   string
	emittedState   string
	seededTerminal bool
	tokens         int
	metaStat       fileStatSig
	tailOffset     int64
	tailStat       fileStatSig
	tailRemainder  []byte
	stepCursor     int
}

// ChildObserver 观察本地 brain 目录下的子代理与 Swarm 成员活动，并向回调发射标准 child_update 载荷。
type ChildObserver struct {
	brainDir      string
	rootSessionID string
	interval      time.Duration
	emit          func(map[string]any)

	mu                  sync.Mutex
	children            map[string]*observedChild
	membersStat         fileStatSig
	subDirModTime       int64
	subDirValid         bool
	parentTailOffset    int64
	parentTailStat      fileStatSig
	parentTailRemainder []byte

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	doneCh    chan struct{}
	started   bool
}

// NewChildObserver 创建面向单个主会话的只读本地子会话观察器。
func NewChildObserver(geminiDir, rootSessionID string, interval time.Duration, emit func(map[string]any)) *ChildObserver {
	if interval <= 0 {
		interval = DefaultChildObserverInterval
	}
	brainDir := ""
	if trimmed := strings.TrimSpace(geminiDir); trimmed != "" {
		brainDir = filepath.Join(trimmed, "antigravity-cli", "brain")
	}
	return &ChildObserver{
		brainDir:      brainDir,
		rootSessionID: strings.TrimSpace(rootSessionID),
		interval:      interval,
		emit:          emit,
		children:      make(map[string]*observedChild),
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
}

// SeedExisting 记录回合开始前磁盘上已存在的历史子会话基线，避免恢复旧会话时重放历史已终结子代理。
func (o *ChildObserver) SeedExisting() {
	if o == nil || !o.canObserve() {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pollLocked(true)
}

// Start 启动后台定时轮询协程。
func (o *ChildObserver) Start() {
	if o == nil || !o.canObserve() || o.emit == nil {
		return
	}
	o.startOnce.Do(func() {
		o.mu.Lock()
		o.started = true
		o.mu.Unlock()
		go o.loop()
	})
}

// Stop 停止后台协程并同步执行一次末次冲刷，保证返回后不再触发 emit。
func (o *ChildObserver) Stop() {
	if o == nil {
		return
	}
	o.stopOnce.Do(func() {
		close(o.stopCh)
		o.mu.Lock()
		wasStarted := o.started
		o.mu.Unlock()
		if wasStarted {
			<-o.doneCh
		}
		if o.canObserve() && o.emit != nil {
			o.PollOnce()
		}
	})
}

// PollOnce 同步扫描一次 subagents/*.json、swarm/members.json 与各子会话 transcript.jsonl。
func (o *ChildObserver) PollOnce() {
	if o == nil || !o.canObserve() {
		return
	}
	o.mu.Lock()
	events := o.pollLocked(false)
	o.mu.Unlock()
	if o.emit == nil {
		return
	}
	for _, ev := range events {
		o.emit(ev)
	}
}

func (o *ChildObserver) canObserve() bool {
	return o.brainDir != "" && isSafeConversationID(o.rootSessionID)
}

func (o *ChildObserver) loop() {
	defer close(o.doneCh)
	ticker := time.NewTicker(o.interval)
	defer ticker.Stop()
	for {
		select {
		case <-o.stopCh:
			return
		case <-ticker.C:
			o.PollOnce()
		}
	}
}

func (o *ChildObserver) pollLocked(seedOnly bool) []map[string]any {
	sysGen := filepath.Join(o.brainDir, o.rootSessionID, ".system_generated")
	if !isSafeNonSymlinkDir(filepath.Join(o.brainDir, o.rootSessionID)) || !isSafeNonSymlinkDir(sysGen) {
		return nil
	}
	var events []map[string]any
	o.scanSubagentsDirLocked(filepath.Join(sysGen, "subagents"), seedOnly, &events)
	o.scanSwarmMembersLocked(filepath.Join(sysGen, "swarm", "members.json"), seedOnly, &events)
	o.drainParentDirectivesLocked(filepath.Join(sysGen, "logs"), seedOnly)
	for _, child := range o.children {
		if child.seededTerminal {
			continue
		}
		o.drainChildTranscriptLocked(child, seedOnly, &events)
		if !seedOnly {
			o.maybeEmitStatusLocked(child, &events)
		}
	}
	return events
}

func (o *ChildObserver) drainParentDirectivesLocked(logsDir string, seedOnly bool) {
	if !isSafeNonSymlinkDir(logsDir) {
		return
	}
	chunk, ok := readTranscriptAppend(filepath.Join(logsDir, "transcript.jsonl"), seedOnly, &o.parentTailOffset, &o.parentTailStat, &o.parentTailRemainder)
	if !ok || seedOnly || len(chunk) == 0 {
		return
	}
	applyParentTranscriptDirectives(chunk, &o.parentTailRemainder, o.children)
}

func (o *ChildObserver) scanSubagentsDirLocked(dir string, seedOnly bool, events *[]map[string]any) {
	info, ok := safeLstatDir(dir)
	if !ok {
		return
	}
	mod := info.ModTime().UnixNano()
	if !o.subDirValid || mod != o.subDirModTime {
		o.subDirValid = true
		o.subDirModTime = mod
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, ent := range entries {
				name := ent.Name()
				if !strings.HasSuffix(name, ".json") {
					continue
				}
				childID := strings.TrimSuffix(name, ".json")
				if !isSafeConversationID(childID) || childID == o.rootSessionID {
					continue
				}
				if _, exists := o.children[childID]; !exists && len(o.children) >= maxObservedChildren {
					continue
				}
				o.refreshSubagentMetaLocked(dir, childID, seedOnly)
			}
		}
		return
	}
	for id, child := range o.children {
		if child.seededTerminal {
			continue
		}
		o.refreshSubagentMetaLocked(dir, id, seedOnly)
	}
}

func (o *ChildObserver) refreshSubagentMetaLocked(dir, childID string, seedOnly bool) {
	metaPath := filepath.Join(dir, childID+".json")
	child := o.children[childID]
	var prev fileStatSig
	if child != nil {
		prev = child.metaStat
	}
	raw, sig, changed := readBoundedRegularFile(metaPath, maxSubagentMetaBytes, prev)
	if !changed {
		return
	}
	if child == nil {
		if len(o.children) >= maxObservedChildren {
			return
		}
		child = &observedChild{id: childID}
		o.children[childID] = child
	}
	child.metaStat = sig
	var doc subagentMetaDoc
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	label := strings.TrimSpace(doc.SubagentDescriptor.Role)
	if label == "" {
		label = strings.TrimSpace(doc.Label)
	}
	if label == "" {
		label = strings.TrimSpace(doc.Role)
	}
	if label == "" {
		label = strings.TrimSpace(doc.SubagentDescriptor.TypeName)
	}
	if label != "" {
		child.label = label
		if child.agent == "" {
			child.agent = label
		}
	}
	if desc := firstNonEmptyStr(doc.SubagentDescriptor.Description, doc.Description); desc != "" {
		child.description = desc
	}
	if prompt := firstNonEmptyStr(doc.SubagentDescriptor.Prompt, doc.Prompt); prompt != "" {
		child.prompt = prompt
	}
	if model := firstNonEmptyStr(doc.SubagentDescriptor.Model, doc.Model); model != "" {
		child.model = model
	}
	state := mapSubagentMetaState(doc.State)
	if state != "" {
		child.state = state
	}
	if seedOnly {
		if isTerminalChildStatus(child.state) {
			child.seededTerminal = true
		}
		child.emittedState = child.state
		child.emittedLabel = child.label
	}
}

func (o *ChildObserver) scanSwarmMembersLocked(membersPath string, seedOnly bool, _ *[]map[string]any) {
	swarmDir := filepath.Dir(membersPath)
	if !isSafeNonSymlinkDir(swarmDir) {
		return
	}
	raw, sig, changed := readBoundedRegularFile(membersPath, maxSwarmMembersBytes, o.membersStat)
	if !changed {
		return
	}
	o.membersStat = sig
	var doc swarmMembersFile
	if json.Unmarshal(raw, &doc) != nil || len(doc.Members) == 0 {
		return
	}
	for name, m := range doc.Members {
		if m.Role == "coordinator" || name == "coordinator" {
			continue
		}
		id := strings.TrimSpace(m.ConversationID)
		if !isSafeConversationID(id) || id == o.rootSessionID {
			continue
		}
		child, exists := o.children[id]
		if !exists {
			if len(o.children) >= maxObservedChildren {
				continue
			}
			child = &observedChild{id: id}
			o.children[id] = child
		}
		model := strings.TrimSpace(m.AppliedModel)
		if model == "" {
			model = strings.TrimSpace(m.Model)
		}
		if model == "" {
			model = strings.TrimSpace(m.DesiredModel)
		}
		child.agent = name
		child.model = model
		if model != "" {
			child.label = fmt.Sprintf("%s (%s)", name, model)
		} else {
			child.label = name
		}
		child.state = mapSwarmMemberState(m.Killed, m.Phase, m.DesiredState, m.WakeMode)
		if seedOnly {
			if isTerminalChildStatus(child.state) {
				child.seededTerminal = true
			}
			child.emittedState = child.state
			child.emittedLabel = child.label
		}
	}
}

func (o *ChildObserver) drainChildTranscriptLocked(child *observedChild, seedOnly bool, events *[]map[string]any) {
	childRoot := filepath.Join(o.brainDir, child.id)
	sysGen := filepath.Join(childRoot, ".system_generated")
	logsDir := filepath.Join(sysGen, "logs")
	if !isSafeNonSymlinkDir(childRoot) || !isSafeNonSymlinkDir(sysGen) || !isSafeNonSymlinkDir(logsDir) {
		return
	}
	chunk, ok := readTranscriptAppend(filepath.Join(logsDir, "transcript.jsonl"), seedOnly, &child.tailOffset, &child.tailStat, &child.tailRemainder)
	if !ok || seedOnly || len(chunk) == 0 {
		return
	}
	appendTranscriptChunkEvents(o.rootSessionID, child, chunk, events)
}

func (o *ChildObserver) maybeEmitStatusLocked(child *observedChild, events *[]map[string]any) {
	if child.state == "" && child.label == "" {
		return
	}
	if child.state == child.emittedState && child.label == child.emittedLabel {
		return
	}
	child.emittedState = child.state
	child.emittedLabel = child.label
	ev := map[string]any{
		"type":           "status",
		"rootSessionId":  o.rootSessionID,
		"childSessionId": child.id,
		"state":          child.state,
	}
	if child.label != "" {
		ev["label"] = child.label
	}
	if child.agent != "" {
		ev["agent"] = child.agent
	}
	if child.description != "" {
		ev["description"] = child.description
	}
	if child.prompt != "" {
		ev["prompt"] = child.prompt
	}
	if child.model != "" {
		ev["model"] = child.model
	}
	if child.tokens > 0 {
		ev["tokens"] = child.tokens
	}
	*events = append(*events, ev)
}
