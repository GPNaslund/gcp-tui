//go:build unix && !linux

package runner

import "syscall"

// proxyAttr keeps Ctrl-C away from the proxy, so the command can still use the
// database while it cleans up. Only Linux can also tie the proxy to our lifetime.
func proxyAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
