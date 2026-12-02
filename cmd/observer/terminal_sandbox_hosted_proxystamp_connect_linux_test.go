//go:build linux && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
)

// TestHostedStampedConnect: a box's CONNECT (OpenCode's keyless Zen
// pass-through) reaches the model proxy as a CONNECT naming the run (the
// box's own run header replaced) with its proxy authorization kept, and the
// tunnel carries bytes both ways.
func TestHostedStampedConnect(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "proxy.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan *http.Request, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		got <- req
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		b := make([]byte, 16)
		n, _ := br.Read(b)
		_, _ = c.Write([]byte(strings.ToUpper(string(b[:n]))))
	}()
	box, err := dialHostedProxyStamped(sock, "run-9")
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	conn := box.(net.Conn)
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(conn, "CONNECT opencode.ai:443 HTTP/1.1\r\nHost: opencode.ai:443\r\nProxy-Authorization: Basic YmlnLXBpY2tsZTo=\r\n"+sandboxremote.RelayRunHeader+": other-run\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT answer %v %v", resp, err)
	}
	req := <-got
	if req.Method != http.MethodConnect || req.Host != "opencode.ai:443" || req.Header.Get(sandboxremote.RelayRunHeader) != "run-9" ||
		req.Header.Get("Proxy-Authorization") != "Basic YmlnLXBpY2tsZTo=" {
		t.Fatalf("proxy saw %s %s %v", req.Method, req.Host, req.Header)
	}
	_, _ = io.WriteString(conn, "hi")
	b := make([]byte, 2)
	if _, err := io.ReadFull(br, b); err != nil || string(b) != "HI" {
		t.Fatalf("tunnel read %q %v", b, err)
	}
}
