package main

import (
	"embed"
	"path/filepath"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

var version = "dev"

func main() {
	app := &App{dataDir: dataDir()}
	err := wails.Run(&options.App{
		Title:     "Spojka",
		Width:     1200,
		Height:    800,
		MinWidth:  1040, // + frontend si po startu změří přesné minimum (lišta fronty na 1 řádek)
		MinHeight: 520,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		StartHidden:   true, // ukáže se až po vrácení na uloženou pozici (OnDomReady)
		OnStartup:     app.startup,
		OnDomReady:    app.domReady,
		OnBeforeClose: app.beforeClose,
		OnShutdown:    app.shutdown,
		Bind:          []interface{}{app},
		// dvě instance by si přepisovaly frontu → druhé spuštění jen ukáže okno první
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               "cz.spojka.sftp.7f3c9a",
			OnSecondInstanceLaunch: app.secondInstance,
		},
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:     true,
			DisableWebViewDrop: true,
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
