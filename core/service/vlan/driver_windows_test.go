//go:build windows

package vlan

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"golang.zx2c4.com/wintun"
)

func TestEmbeddedWintunDLL(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("内置 Wintun DLL 为 amd64")
	}
	const childPath = "LANLINK_TEST_WINTUN_DLL"
	if path := os.Getenv(childPath); path != "" {
		if err := loadWintunDLL(path); err != nil {
			t.Fatal(err)
		}
		if version := wintun.Version(); version != "0.14.1" {
			t.Fatalf("SDK 未找到已加载的 Wintun 0.14.1，版本为 %s", version)
		}
		return
	}
	dll := filepath.Join(t.TempDir(), "wintun.dll")
	if err := cacheWintunFile(dll, wintunDLL); err != nil {
		t.Fatal(err)
	}
	if err := cacheWintunFile(dll, wintunDLL); err != nil {
		t.Fatal(err)
	}
	if err := cacheWintunFile(dll, []byte("different")); err == nil {
		t.Fatal("未拒绝错误的 DLL 内容")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestEmbeddedWintunDLL$")
	cmd.Env = append(os.Environ(), childPath+"="+dll)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("加载内置 DLL：%v\n%s", err, out)
	}
}
