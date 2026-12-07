//go:build darwin

package main

import (
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"
)

// appMenu: macOS needs the app and Edit menus – without them ⌘C / ⌘V / ⌘A do nothing in text fields and ⌘Q
// does not quit.
func appMenu() *menu.Menu {
	m := menu.NewMenu()
	m.Append(menu.AppMenu())
	m.Append(menu.EditMenu())
	w := m.AddSubmenu("Window")
	w.AddText("Minimize", keys.CmdOrCtrl("m"), func(*menu.CallbackData) { minimizeWindow() })
	return m
}
