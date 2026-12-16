// Package proxytest provides a stand-in for cloud-sql-proxy, so tests can open
// "tunnels" without Google credentials or a network.
package proxytest

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	modeVar = "GCPTUI_FAKE_PROXY"
	logVar  = "GCPTUI_FAKE_PROXY_LOG"
)

// Main turns the test binary into the fake proxy when it was started as one.
// Call it first in TestMain; it does not return in that case.
func Main() {
	mode := os.Getenv(modeVar)
	if mode == "" || filepath.Base(os.Args[0]) != "cloud-sql-proxy" {
		return
	}
	args := os.Args[1:]
	line := fmt.Sprintf("%d %s\n", os.Getpid(), strings.Join(args, " "))
	if err := os.WriteFile(os.Getenv(logVar), []byte(line), 0o600); err != nil {
		panic(err)
	}
	if mode == "fail" {
		fmt.Fprintln(os.Stderr, "fake proxy: permission denied")
		os.Exit(1)
	}
	// The real proxy talks to Google before it binds, so a taken port shows late.
	fmt.Println("starting")
	time.Sleep(300 * time.Millisecond)
	ln, err := net.Listen("tcp", net.JoinHostPort(flag(args, "--address"), flag(args, "--port")))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("The proxy has started successfully and is ready for new connections!")
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM)
	<-sig
	os.Exit(0)
}

func flag(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// Install puts the fake first on PATH and returns a function giving the argument
// line it was last started with, or "" if it never was. mode is "ok" or "fail".
func Install(t *testing.T, mode string) (started func() string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(self, filepath.Join(dir, "cloud-sql-proxy")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "started")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(modeVar, mode)
	t.Setenv(logVar, log)
	return func() string {
		b, err := os.ReadFile(log)
		if err != nil {
			return ""
		}
		_, args, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
		return args
	}
}

// FreePort returns a port nothing listens on at address.
func FreePort(t *testing.T, address string) int {
	t.Helper()
	ln, err := net.Listen("tcp", address+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// Listening reports whether anything answers at address:port.
func Listening(address string, port int) bool {
	c, err := net.Dial("tcp", net.JoinHostPort(address, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}
