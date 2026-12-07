// main.go 是 com.plumeai.acp 原生二进制插件的极薄入口，仅负责装配 Server、监听退出信号并回收子进程池。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/app"
)

func main() {
	srv, plugin, err := app.NewServer(app.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "com.plumeai.acp init failed: %v\n", err)
		os.Exit(1)
	}
	defer plugin.DisposeAll()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := srv.Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "com.plumeai.acp exited with error: %v\n", err)
		os.Exit(1)
	}
}
