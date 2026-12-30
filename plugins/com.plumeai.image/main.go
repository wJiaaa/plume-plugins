// main.go 是 com.plumeai.image 纯标准库 Go 原生市场插件入口，负责信号生命周期与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume/pkg/pluginapi"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.image/internal/image"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, _ := image.NewServer(pluginapi.Identity{
		ID:      image.PluginID,
		Version: image.PluginVersion,
		API:     image.PluginAPIRange,
	})

	if err := srv.Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[%s] server exited with error: %v\n", image.PluginID, err)
		os.Exit(1)
	}
}
