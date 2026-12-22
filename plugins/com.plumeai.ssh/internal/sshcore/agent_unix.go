//go:build !windows

// agent_unix.go 通过 SSH_AUTH_SOCK Unix Domain Socket 连接本机 ssh-agent。
package sshcore

import (
	"net"
	"os"
	"strings"
	"time"
)

func dialSSHAgent() (net.Conn, error) {
	sock := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK"))
	if sock == "" {
		return nil, os.ErrNotExist
	}
	return net.DialTimeout("unix", sock, 2*time.Second)
}
