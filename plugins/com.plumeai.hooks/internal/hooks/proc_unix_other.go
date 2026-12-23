//go:build !windows && !linux

// proc_unix_other.go 在 macOS / BSD 平台保持与插件同进程组，并通过 ps 扫描子孙进程树供单条命令超时回收。
package hooks

import (
	"os/exec"
	"strconv"
	"strings"
)

func configurePlatformProcAttr(_ *exec.Cmd) {}

func collectDescendantPIDs(rootPID int) []int {
	out, err := exec.Command("/bin/ps", "-axo", "pid=,ppid=").Output()
	if err != nil {
		return nil
	}
	children := make(map[int][]int)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 || ppid <= 0 {
			continue
		}
		children[ppid] = append(children[ppid], pid)
	}
	queue := []int{rootPID}
	visited := map[int]bool{rootPID: true}
	var result []int
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if visited[ch] {
				continue
			}
			visited[ch] = true
			result = append(result, ch)
			queue = append(queue, ch)
		}
	}
	return result
}
