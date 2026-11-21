package main

import (
	"context"
	"embed"
	"flag"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	mock := flag.Bool("mock", false, "演示模式")
	flag.Bool("real", true, "兼容旧版启动参数")
	flag.Parse()
	bridge := newBridge(!*mock)
	if dir, err := os.UserConfigDir(); err == nil {
		bridge.proxyFile = filepath.Join(dir, "LanLink", "proxy-port")
	}
	var tray atomic.Pointer[trayWindow]
	var quitting atomic.Bool
	show := func() {
		bridge.mu.Lock()
		ctx := bridge.appContext
		bridge.mu.Unlock()
		if ctx != nil && !quitting.Load() {
			runtime.WindowShow(ctx)
		}
	}
	if err := wails.Run(&options.App{
		Title: "LanLink", Width: 1180, Height: 760, MinWidth: 980, MinHeight: 640,
		AssetServer:        &assetserver.Options{Assets: assets},
		SingleInstanceLock: &options.SingleInstanceLock{UniqueId: "LanLink-a25e564c-7e55-4859-9df8-9a4f8afd7eab", OnSecondInstanceLaunch: func(options.SecondInstanceData) { show() }},
		OnStartup: func(ctx context.Context) {
			bridge.startup(ctx)
			t, err := startTray(show, func() {
				if quitting.CompareAndSwap(false, true) {
					runtime.Quit(ctx)
				}
			})
			if err != nil {
				log.Print(err)
				return
			}
			tray.Store(t)
			if quitting.Load() {
				tray.Swap(nil).close()
			}
		},
		OnBeforeClose: func(ctx context.Context) bool {
			if t := tray.Load(); !quitting.Load() && t != nil {
				select {
				case <-t.done:
				default:
					runtime.WindowHide(ctx)
					return true
				}
			}
			quitting.Store(true)
			return false
		},
		OnShutdown: func(ctx context.Context) {
			quitting.Store(true)
			tray.Swap(nil).close()
			bridge.shutdown(ctx)
		},
		Bind: []interface{}{bridge},
	}); err != nil {
		log.Fatal(err)
	}
}
