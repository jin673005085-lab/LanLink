//go:build windows

package vlan

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"golang.org/x/sys/windows"
)

//go:embed assets/wintun.dll
var wintunDLL []byte

//go:embed assets/Wintun-LICENSE.txt
var wintunLicense []byte

var loadWintun = sync.OnceValue(func() error {
	if err := preloadWintun(); err != nil {
		return fmt.Errorf("加载内置 Wintun 失败：%w", err)
	}
	return nil
})

func preloadWintun() error {
	if runtime.GOARCH != "amd64" {
		return fmt.Errorf("当前发布版虚拟网卡仅支持 Windows amd64")
	}
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "LanLink-Wintun-0.14.1")
	if err := os.Mkdir(dir, 0755); err != nil && !os.IsExist(err) {
		return err
	}
	if err := rejectReparsePoint(dir); err != nil {
		return err
	}
	if err := cacheWintunFile(filepath.Join(dir, "Wintun-LICENSE.txt"), wintunLicense); err != nil {
		return err
	}
	path := filepath.Join(dir, "wintun.dll")
	if err := cacheWintunFile(path, wintunDLL); err != nil {
		return err
	}
	return loadWintunDLL(path)
}

func loadWintunDLL(path string) error {
	name := windows.StringToUTF16Ptr("wintun.dll")
	var loaded windows.Handle
	const unchangedRefcount = 2
	if err := windows.GetModuleHandleEx(unchangedRefcount, name, &loaded); err == nil {
		return fmt.Errorf("进程已加载另一份 wintun.dll，请重新启动 LanLink")
	}
	// The Go Wintun package resolves this already-loaded module by basename.
	module, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return err
	}
	if err := windows.GetModuleHandleEx(unchangedRefcount, name, &loaded); err != nil || loaded != module {
		_ = windows.FreeLibrary(module)
		return fmt.Errorf("无法确认已加载内置 wintun.dll")
	}
	return nil
}

func rejectReparsePoint(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attrs, err := windows.GetFileAttributes(name)
	if err != nil {
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("Wintun 缓存路径不能包含重解析点：%s", path)
	}
	return nil
}

func cacheWintunFile(path string, contents []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err == nil {
		_, err = file.Write(contents)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(path)
		}
		return err
	}
	if !os.IsExist(err) {
		return err
	}
	if err = rejectReparsePoint(path); err != nil {
		return err
	}
	stat, err := os.Stat(path)
	if err != nil {
		return err
	}
	if stat.Mode().IsRegular() && stat.Size() == int64(len(contents)) {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if sha256.Sum256(data) == sha256.Sum256(contents) {
			return nil
		}
	}
	return fmt.Errorf("Wintun 缓存文件校验不一致：%s", path)
}
