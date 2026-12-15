// Package main 是 com.plumeai.acp 外部引擎插件的可执行入口。
// 进程首行优先拦截 --plume-mcp-stdio-bridge，供不支持 HTTP/ACP 通道的 CLI 通过本进程内置纯 Go MCP Stdio 桥回连宿主。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if hasFlag(os.Args[1:], enginekit.MCPStdioBridgeFlag) {
		if err := enginekit.RunMCPStdioBridge(ctx, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "[com.plumeai.acp] mcp stdio bridge error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	srv, plug, err := app.NewServer(app.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.acp] init error: %v\n", err)
		os.Exit(1)
	}
	defer plug.DisposeAll()

	if err := srv.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.acp] exit error: %v\n", err)
		os.Exit(1)
	}
}

func hasFlag(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}
