//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 此项仅连接显式指定的本机 Miniflare，不创建公网房间或消耗真实 TURN 配额。
func TestExecutableWithWorker(t *testing.T) {
	base := os.Getenv("LANLINK_E2E_SIGNAL")
	if base == "" {
		t.Skip("设置 LANLINK_E2E_SIGNAL=http://127.0.0.1:18787 并启动 worker/test/serve.mjs")
	}
	if base != "http://127.0.0.1:18787" {
		t.Fatal("exe 联调仅允许本机测试 Worker")
	}
	// 发布二进制的 UAC 行为单独验证。数据转发回归可由普通用户运行。
	exe := filepath.Join(t.TempDir(), "lanlink.exe")
	build := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go.exe"), "build", "-o", exe, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("构建测试 CLI 失败：%v\n%s", err, output)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				data, err := io.ReadAll(conn)
				if err == nil {
					_, _ = conn.Write(data)
				}
			}()
		}
	}()
	go func() {
		b := make([]byte, 65536)
		for {
			n, addr, err := udp.ReadFromUDP(b)
			if err != nil {
				return
			}
			_, _ = udp.WriteToUDP(b[:n], addr)
		}
	}()
	start := func(name string, args ...string) string {
		path := filepath.Join(t.TempDir(), name+".log")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Stdout = file
		cmd.Stderr = file
		if err = cmd.Start(); err != nil {
			file.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			_ = file.Close()
			data, _ := os.ReadFile(path)
			if strings.Contains(string(data), "LanLink：") {
				t.Fatalf("exe启动失败：%s", data)
			}
			t.Logf("%s:\n%s", name, data)
		})
		return path
	}
	waitLog := func(path string, re *regexp.Regexp) []string {
		for {
			data, _ := os.ReadFile(path)
			if match := re.FindStringSubmatch(string(data)); match != nil {
				return match
			}
			if strings.Contains(string(data), "LanLink：") {
				t.Fatalf("exe启动失败：%s", data)
			}
			select {
			case <-ctx.Done():
				t.Fatalf("等待exe日志超时：%s\n%s", path, data)
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	hostLog := start("host", "host", "--signal", base, "--target", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), "--udp", strconv.Itoa(udp.LocalAddr().(*net.UDPAddr).Port), "--mc=false")
	code := waitLog(hostLog, regexp.MustCompile(`房间码：(\d{6})`))[1]
	guestPort := 0
	for range 20 {
		probe, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		candidate := probe.Addr().(*net.TCPAddr).Port
		udpProbe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: candidate})
		_ = probe.Close()
		if err == nil {
			_ = udpProbe.Close()
			guestPort = candidate
			break
		}
	}
	if guestPort == 0 {
		t.Fatal("找不到 TCP/UDP 均可监听的访客测试端口")
	}
	guestLog := start("guest", "join", code, "--signal", base, "--listen", net.JoinHostPort("127.0.0.1", strconv.Itoa(guestPort)), "--udp", "--mc=false")
	waitLog(guestLog, regexp.MustCompile(`P2P 直连`))
	waitLog(hostLog, regexp.MustCompile(`RTT`))
	waitLog(guestLog, regexp.MustCompile(`RTT`))
	conn, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(guestPort)), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	data := make([]byte, 2*1024*1024+137)
	if _, err = rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("TCP往返不一致：%d/%d", len(got), len(data))
	}
	client, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: guestPort})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	packet := []byte("LanLink exe UDP echo")
	if _, err = client.Write(packet); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1024)
	n, err := client.Read(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b[:n], packet) {
		t.Fatal("UDP往返不一致")
	}
}
