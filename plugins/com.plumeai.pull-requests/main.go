// main.go 是 com.plumeai.pull-requests 纯标准库 Go 原生市场插件入口，负责信号生命周期与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume/pkg/pluginapi"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pull-requests/internal/pullrequests"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, _ := pullrequests.NewServer(pluginapi.Identity{
		ID:      pullrequests.PluginID,
		Version: pullrequests.PluginVersion,
		API:     pullrequests.PluginAPIRange,
	})

	if err := srv.Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[%s] server exited with error: %v\n", pullrequests.PluginID, err)
		os.Exit(1)
	}
}
