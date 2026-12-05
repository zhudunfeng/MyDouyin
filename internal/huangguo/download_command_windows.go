package huangguo

import (
	"os/exec"
	"syscall"
)

// hideDownloadCommand 避免 Windows 后台封装任务弹出控制台窗口。
func hideDownloadCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
