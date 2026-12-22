// main.go 是 com.plumeai.symbol-index 纯 Go 原生市场插件的薄入口，负责信号生命周期与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.symbol-index/internal/symbols"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc, err := symbols.NewService(symbols.ServiceOptions{
		DataDir: os.Getenv("PLUME_PLUGIN_DATA_DIR"),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.symbol-index] init failed: %v\n", err)
		os.Exit(1)
	}
	defer svc.Close()

	if err := svc.Server().Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.symbol-index] server exited with error: %v\n", err)
		os.Exit(1)
	}
}
