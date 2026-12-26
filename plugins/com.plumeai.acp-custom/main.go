// Command com.plumeai.acp-custom 是通用自定义 ACP CLI 外部执行引擎插件入口。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

func main() {
	if acpruntime.HasMCPStdioBridgeFlag(os.Args[1:]) {
		if err := enginekit.RunMCPStdioBridge(context.Background(), os.Stdin, os.Stdout); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "[%s] mcp stdio bridge error: %v\n", PluginID, err)
			os.Exit(1)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, plug, err := NewServer(Options{})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "[%s] init server failed: %v\n", PluginID, err)
		os.Exit(1)
	}
	defer plug.DisposeAll()

	if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "[%s] serve error: %v\n", PluginID, err)
		os.Exit(1)
	}
}
