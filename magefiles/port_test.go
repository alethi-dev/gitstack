//go:build mage

package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestPortIsFree(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	occupied := ln.Addr().(*net.TCPAddr).Port
	if portIsFree(occupied) {
		t.Errorf("port %d held by listener but reported free", occupied)
	}
	_ = ln.Close()
	if !portIsFree(occupied) {
		t.Errorf("port %d free after close but reported busy", occupied)
	}
}

func TestFirstFreePortReturnsBindable(t *testing.T) {
	const base = 18481
	port, err := firstFreePort(base)
	if err != nil {
		t.Fatal(err)
	}
	if port < base {
		t.Errorf("port %d below base %d", port, base)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("firstFreePort returned unbindable port %d: %v", port, err)
	}
	_ = ln.Close()
}

func TestFirstFreePortSkipsOccupied(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	occupied := ln.Addr().(*net.TCPAddr).Port
	got, err := firstFreePort(occupied)
	if err != nil {
		t.Fatal(err)
	}
	if got == occupied {
		t.Errorf("firstFreePort returned the occupied port %d", occupied)
	}
}

func TestResolveSandboxPortMissing(t *testing.T) {
	p := Profile{EnvFile: filepath.Join(t.TempDir(), "sandbox.env")}
	port, err := resolveSandboxPort(p)
	if err != nil {
		t.Fatal(err)
	}
	if port != 0 {
		t.Errorf("port = %d; want 0 for a missing env file", port)
	}
}

func TestResolveSandboxPortReadsBaked(t *testing.T) {
	f := filepath.Join(t.TempDir(), "sandbox.env")
	if err := os.WriteFile(f, []byte("GITSTACK_LISTEN=\"127.0.0.1:18483\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	port, err := resolveSandboxPort(Profile{EnvFile: f})
	if err != nil {
		t.Fatal(err)
	}
	if port != 18483 {
		t.Errorf("port = %d; want 18483", port)
	}
}

func TestSandboxPortDerivedFromRoot(t *testing.T) {
	t.Setenv(sandboxPortEnv, "")
	a, err := sandboxPort("/src/gitstack/.worktrees/a")
	if err != nil {
		t.Fatal(err)
	}
	again, _ := sandboxPort("/src/gitstack/.worktrees/a")
	b, _ := sandboxPort("/src/gitstack/.worktrees/b")
	if a != again {
		t.Errorf("same root gave %d then %d; want stable", a, again)
	}
	if a == b {
		t.Errorf("roots a and b both got port %d", a)
	}
	for _, port := range []int{a, b} {
		if port < sandboxPortBase || port >= sandboxPortBase+sandboxPortSpan {
			t.Errorf("port %d outside [%d, %d)", port, sandboxPortBase, sandboxPortBase+sandboxPortSpan)
		}
	}
}

func TestSandboxPortOverride(t *testing.T) {
	t.Setenv(sandboxPortEnv, "23456")
	port, err := sandboxPort("/any")
	if err != nil {
		t.Fatal(err)
	}
	if port != 23456 {
		t.Errorf("port = %d; want 23456", port)
	}
	t.Setenv(sandboxPortEnv, "nope")
	if _, err := sandboxPort("/any"); err == nil {
		t.Error("want an error for a non-numeric override")
	}
}

func TestCheckSandboxPortRefusesPeerListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// No pid file: the listener belongs to someone else.
	p := Profile{PIDFile: filepath.Join(t.TempDir(), "server.pid"), Port: ln.Addr().(*net.TCPAddr).Port}
	if err := checkSandboxPort(p); err == nil {
		t.Error("want an error while another process holds the port")
	}
	_ = ln.Close()
	if err := checkSandboxPort(p); err != nil {
		t.Errorf("free port: %v", err)
	}
}
