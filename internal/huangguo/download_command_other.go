//go:build !windows

package huangguo

import "os/exec"

// hideDownloadCommand 在非 Windows 平台使用默认的后台子进程行为。
func hideDownloadCommand(cmd *exec.Cmd) {}
