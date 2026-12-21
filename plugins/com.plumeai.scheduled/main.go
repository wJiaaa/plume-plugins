// main.go 是 com.plumeai.scheduled 纯 Go 原生市场插件的薄入口，负责信号生命周期与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.scheduled/internal/scheduled"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc, err := scheduled.New(scheduled.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.scheduled] init failed: %v\n", err)
		os.Exit(1)
	}
	if err := svc.Server().Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.scheduled] server exited with error: %v\n", err)
		os.Exit(1)
	}
}
