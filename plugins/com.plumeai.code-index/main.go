// main.go 是 com.plumeai.code-index 纯 Go 原生市场插件的薄入口，负责信号生命周期、内存软上限与 pluginsdk.Server 启动。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.code-index/internal/symbols"
)

const defaultSoftMemoryLimitBytes = 24 << 20

func main() {
	// 因为纯磁盘流式索引无需常驻大堆，在未显式配置 GOMEMLIMIT 时设定 24 MiB 软上限以约束扫描峰值并及时归还闲置页。
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(defaultSoftMemoryLimitBytes)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc, err := symbols.NewService(symbols.ServiceOptions{
		DataDir: os.Getenv("PLUME_PLUGIN_DATA_DIR"),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.code-index] init failed: %v\n", err)
		os.Exit(1)
	}
	defer svc.Close()

	if err := svc.Server().Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[com.plumeai.code-index] server exited with error: %v\n", err)
		os.Exit(1)
	}
}
