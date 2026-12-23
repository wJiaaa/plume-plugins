// main.go 是 com.plumeai.review 纯标准库 Go 原生市场插件的根目录入口，负责信号生命周期与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume/pkg/pluginapi"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.review/internal/review"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, _ := review.NewServer(pluginapi.Identity{
		ID:      review.PluginID,
		Version: review.PluginVersion,
		API:     review.PluginAPIRange,
	}, nil)

	if err := srv.Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[%s] server exited with error: %v\n", review.PluginID, err)
		os.Exit(1)
	}
}
