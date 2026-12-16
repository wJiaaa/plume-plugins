// Command com.plumeai.antigravity 是 Antigravity CLI (agy) 的独立 Plume v2.3 直跑 ACP 引擎插件入口。
package main

import "github.com/wJiaaa/plume-plugins/pkg/acpruntime"

func main() {
	acpruntime.RunMain(BuildConfig(acpruntime.Options{}, QuotaOptions{}))
}
