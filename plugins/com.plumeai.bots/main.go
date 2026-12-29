// main.go 是 com.plumeai.bots 纯标准库 Go 原生市场插件入口，负责信号生命周期与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume/pkg/pluginapi"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.bots/internal/bots"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, _ := bots.NewServer(pluginapi.Identity{
		ID:      bots.PluginID,
		Version: bots.DefaultVersion,
		API:     pluginapi.V2_15Range,
	}, bots.Options{})

	if err := srv.Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[%s] server exited with error: %v\n", bots.PluginID, err)
		os.Exit(1)
	}
}
