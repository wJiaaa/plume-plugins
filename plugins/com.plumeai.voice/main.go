// main.go 是 com.plumeai.voice 纯 Go 外置语音插件的薄入口，负责系统信号处理与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.voice/internal/voice"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	p, err := voice.New(voice.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.voice] init failed: %v\n", err)
		os.Exit(1)
	}
	defer p.Close()

	if err := p.Server().Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.voice] server exited with error: %v\n", err)
		os.Exit(1)
	}
}
