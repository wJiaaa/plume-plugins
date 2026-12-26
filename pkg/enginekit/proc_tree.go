// proc_tree.go 实现跨平台纯计算的子孙进程树自底向上遍历与基线差集算法，
// 供单轮取消时按差集清理新增孤儿命令及 Unix 强杀阶段递归收割子孙进程。
package enginekit

import "strconv"
import "strings"

// ProcessEntry 表示操作系统进程表中的一条 (PID, PPID) 父子关系记录。
type ProcessEntry struct {
	PID  int
	PPID int
}

// parseUnixPSOutput 解析 `ps -eo pid=,ppid=` 输出，忽略空行与非法行。
func parseUnixPSOutput(raw string) []ProcessEntry {
	lines := strings.Split(raw, "\n")
	out := make([]ProcessEntry, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 || ppid < 0 {
			continue
		}
		out = append(out, ProcessEntry{PID: pid, PPID: ppid})
	}
	return out
}

// collectDescendantsBottomUp 按自底向上顺序返回 rootPID 名下的全部子孙 PID（不含 rootPID 与 selfPID）。
func collectDescendantsBottomUp(entries []ProcessEntry, rootPID, selfPID int) []int {
	if rootPID <= 0 || len(entries) == 0 {
		return nil
	}
	children := make(map[int][]int, len(entries)/4+1)
	for _, e := range entries {
		if e.PID <= 0 || e.PID == e.PPID {
			continue
		}
		children[e.PPID] = append(children[e.PPID], e.PID)
	}
	visited := map[int]struct{}{rootPID: {}}
	if selfPID > 0 {
		visited[selfPID] = struct{}{}
	}
	queue := []int{rootPID}
	var bfsOrder []int
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range children[cur] {
			if _, seen := visited[child]; seen {
				continue
			}
			visited[child] = struct{}{}
			bfsOrder = append(bfsOrder, child)
			queue = append(queue, child)
		}
	}
	// 反转 BFS 序使深层孙进程优先于其父进程收到终止信号，防止父进程先退导致孙进程逃逸。
	for i, j := 0, len(bfsOrder)-1; i < j; i, j = i+1, j-1 {
		bfsOrder[i], bfsOrder[j] = bfsOrder[j], bfsOrder[i]
	}
	return bfsOrder
}

// diffDescendantPIDs 计算当前子孙列表相对 baseline 的新增 PID（保持自底向上顺序）。
// 若 baseline 为 nil（基线采集失败），返回 nil 以避免误杀未知既有进程。
func diffDescendantPIDs(current []int, baseline map[int]struct{}) []int {
	if baseline == nil || len(current) == 0 {
		return nil
	}
	delta := make([]int, 0, len(current))
	for _, pid := range current {
		if _, existed := baseline[pid]; existed {
			continue
		}
		delta = append(delta, pid)
	}
	return delta
}
