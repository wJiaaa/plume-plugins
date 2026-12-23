//go:build linux

// proc_linux.go 在 Linux 平台附加 Pdeathsig=SIGKILL 纵深防护，并直接扫描 /proc 收集子孙进程树。
package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func configurePlatformProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}

func collectDescendantPIDs(rootPID int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := make(map[int][]int)
	for _, de := range entries {
		if !de.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(de.Name())
		if err != nil || pid <= 0 {
			continue
		}
		ppid, ok := readLinuxPPID(pid)
		if !ok || ppid <= 0 {
			continue
		}
		children[ppid] = append(children[ppid], pid)
	}
	return bfsDescendants(rootPID, children)
}

func readLinuxPPID(pid int) (int, bool) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, false
	}
	text := string(raw)
	rparen := strings.LastIndexByte(text, ')')
	if rparen < 0 || rparen+2 >= len(text) {
		return 0, false
	}
	fields := strings.Fields(text[rparen+2:])
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, false
	}
	return ppid, true
}

func bfsDescendants(rootPID int, children map[int][]int) []int {
	queue := []int{rootPID}
	visited := map[int]bool{rootPID: true}
	var out []int
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if visited[ch] {
				continue
			}
			visited[ch] = true
			out = append(out, ch)
			queue = append(queue, ch)
		}
	}
	return out
}
