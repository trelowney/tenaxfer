package main

import (
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// the installer's AppId (build/installer/tenaxfer.iss) – Inno Setup stores the uninstall entry under "<AppId>_is1"
const uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\{6E0B7A52-3C1D-4F8E-9A27-5D4C8B1E2F63}_is1`

// waitForExit waits until the process has quit (or the time runs out).
func waitForExit(pid int, max time.Duration) {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return // already gone
	}
	defer windows.CloseHandle(h)
	windows.WaitForSingleObject(h, uint32(max.Milliseconds()))
}

// setInstalledVersion: "Apps & features" shows the version the exe now has.
func setInstalledVersion(v string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, uninstallKey, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	v = strings.TrimPrefix(v, "v")
	k.SetStringValue("DisplayVersion", v)
}
