// main.go 是 com.plumeai.chatgpt 纯 Go 原生插件的薄入口，负责信号生命周期与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.chatgpt/internal/chatgpt"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	p, err := chatgpt.New(chatgpt.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.chatgpt] init failed: %v\n", err)
		os.Exit(1)
	}
	if err := p.Server().Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.chatgpt] server exited with error: %v\n", err)
		os.Exit(1)
	}
}
