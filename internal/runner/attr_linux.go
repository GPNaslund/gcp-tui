package runner

import "syscall"

// proxyAttr keeps Ctrl-C away from the proxy, so the command can still use the
// database while it cleans up, and has the kernel kill the proxy if gcp-tui dies.
func proxyAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
