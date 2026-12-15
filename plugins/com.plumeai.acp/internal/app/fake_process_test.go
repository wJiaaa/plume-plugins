package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// fakeACPProcess 是基于原生 io.Pipe 的 enginekit.Process 离线假进程，供全部 app 单测复用。
type fakeACPProcess struct {
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter
	cwd     string
	pid     int
	writeMu sync.Mutex
	waitCh  chan error
	once    sync.Once
	killed  atomic.Bool
}

var fakePIDSeq atomic.Int32

func newFakeACPProcess(cwd string, onRequest func(req map[string]any, emit func(any))) *fakeACPProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	if cwd == "" {
		cwd = "/tmp/iso"
	}
	p := &fakeACPProcess{
		stdinR:  inR,
		stdinW:  inW,
		stdoutR: outR,
		stdoutW: outW,
		stderrR: errR,
		stderrW: errW,
		cwd:     cwd,
		pid:     int(fakePIDSeq.Add(1)),
		waitCh:  make(chan error, 1),
	}
	emit := func(v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			return
		}
		raw = append(raw, '\n')
		p.writeMu.Lock()
		_, _ = p.stdoutW.Write(raw)
		p.writeMu.Unlock()
	}
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 4096), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var msg map[string]any
			if json.Unmarshal([]byte(line), &msg) != nil {
				continue
			}
			if onRequest != nil {
				onRequest(msg, emit)
			}
		}
		p.finish(nil)
	}()
	return p
}

func newFakeOutputProcess(stdout, stderr string, waitErr error) *fakeACPProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakeACPProcess{
		stdinR:  inR,
		stdinW:  inW,
		stdoutR: outR,
		stdoutW: outW,
		stderrR: errR,
		stderrW: errW,
		cwd:     "/tmp/iso",
		pid:     int(fakePIDSeq.Add(1)),
		waitCh:  make(chan error, 1),
	}
	go func() {
		if stdout != "" {
			_, _ = outW.Write([]byte(stdout))
		}
		_ = outW.Close()
		if stderr != "" {
			_, _ = errW.Write([]byte(stderr))
		}
		_ = errW.Close()
		p.finish(waitErr)
	}()
	return p
}

func (p *fakeACPProcess) finish(err error) {
	p.once.Do(func() {
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		p.waitCh <- err
		close(p.waitCh)
	})
}

func (p *fakeACPProcess) Stdin() io.WriteCloser         { return p.stdinW }
func (p *fakeACPProcess) Stdout() io.ReadCloser         { return p.stdoutR }
func (p *fakeACPProcess) Stderr() io.ReadCloser         { return p.stderrR }
func (p *fakeACPProcess) PID() int                      { return p.pid }
func (p *fakeACPProcess) ResolvedCWD() string           { return p.cwd }
func (p *fakeACPProcess) TempDir() string               { return p.cwd }
func (p *fakeACPProcess) Wait() error                   { return <-p.waitCh }
func (p *fakeACPProcess) CloseStdin() error             { return p.stdinW.Close() }
func (p *fakeACPProcess) Terminate(time.Duration) error { return p.Kill() }
func (p *fakeACPProcess) Kill() error {
	p.killed.Store(true)
	_ = p.stdinR.Close()
	p.finish(errors.New("killed"))
	return nil
}

func resolveOnlyAntigravity(fp string) func(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
	return func(_ context.Context, spec enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
		if spec.Binary == "agy" {
			return enginekit.ResolveResult{Found: true, Path: "/bin/agy", Fingerprint: fp, Platform: "darwin"}, nil
		}
		return enginekit.ResolveResult{Found: false, Platform: "darwin"}, nil
	}
}

func newParityTestServer(t *testing.T, fn func(context.Context, pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error)) *pluginsdk.Server {
	t.Helper()
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 3, MaxMinor: 3},
	})
	if err := srv.Engine(presets.EngineAntigravity, pluginsdk.EngineHandler{
		ListModels: func(context.Context, pluginapi.EngineModelsRequest, *pluginsdk.Host) (pluginapi.EngineModelsResponse, error) {
			return pluginapi.EngineModelsResponse{}, nil
		},
		RunTurn: fn,
	}); err != nil {
		t.Fatalf("register test engine: %v", err)
	}
	return srv
}

func waitCondition(t *testing.T, timeout time.Duration, pred func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", desc)
}
