//go:build windows

// proc_tree_windows.go 提供 Windows 平台的子孙进程快照与差集清理兼容入口
// （Windows 强杀阶段已通过嵌套 JobObject 与 taskkill /T /F 原子收割整棵进程树）。
package enginekit

import (
	"context"
	"time"
)

// SnapshotDescendantPIDs 在 Windows 平台返回空基线（单轮差集清理由 JobObject 与协议取消承接）。
func SnapshotDescendantPIDs(_ context.Context, _ int) map[int]struct{} {
	return nil
}

// KillNewDescendants 在 Windows 平台为空操作，返回 0。
func KillNewDescendants(_ int, _ map[int]struct{}, _ time.Duration) int {
	return 0
}
