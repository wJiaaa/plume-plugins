// main.go 是 com.plumeai.hooks 纯标准库 Go 原生市场插件的根目录入口，负责信号生命周期与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.hooks/internal/hooks"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc, err := hooks.NewService(hooks.ServiceOptions{
		DataDir: os.Getenv("PLUME_PLUGIN_DATA_DIR"),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.hooks] init failed: %v\n", err)
		os.Exit(1)
	}
	defer svc.Close()

	if err := svc.Server().Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.hooks] server exited with error: %v\n", err)
		os.Exit(1)
	}
}
