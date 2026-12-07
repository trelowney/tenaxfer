package main

import (
	"embed"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var assets embed.FS

var version = "dev"

var theApp *App

func minimizeWindow() {
	if theApp != nil && theApp.ctx != nil {
		runtime.WindowMinimise(theApp.ctx)
	}
}

func main() {
	afterUpdate(os.Args) // started by the previous version after an update: wait until it has quit
	app := &App{dataDir: dataDir(), engReady: make(chan struct{}), ready: make(chan struct{})}
	theApp = app
	err := wails.Run(&options.App{
		Title:     "Tenaxfer",
		Width:     1200,
		Height:    800,
		MinWidth:  820,
		MinHeight: 520,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		StartHidden:   true, // shown only after moving to the saved position (OnDomReady)
		OnStartup:     app.startup,
		OnDomReady:    app.domReady,
		OnBeforeClose: app.beforeClose,
		OnShutdown:    app.shutdown,
		Bind:          []interface{}{app},
		Menu:          appMenu(),
		// two instances would overwrite each other's queue → a second start just shows the first window
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               "cz.spojka.sftp.7f3c9a", // unchanged since the Spojka era: the old and the new exe must never run at once
			OnSecondInstanceLaunch: app.secondInstance,
		},
		DragAndDrop: &options.DragAndDrop{
			// the page handles drops itself (app.js: window.runtime.OnFileDrop) – files are never opened by the WebView
			EnableFileDrop: true,
		},
		Windows: &windows.Options{
			WebviewUserDataPath: filepath.Join(app.dataDir, "webview"),
			Theme:               windows.SystemDefault,
		},
	})
	if err != nil {
		println("Error:", err.Error())
	}
}
