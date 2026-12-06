//go:build windows

package main

import (
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"spojka/internal/engine"
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procGetWindowRect       = user32.NewProc("GetWindowRect")
	procSetWindowPos        = user32.NewProc("SetWindowPos")
	procShowWindow          = user32.NewProc("ShowWindow")
	procIsZoomed            = user32.NewProc("IsZoomed")
	procIsIconic            = user32.NewProc("IsIconic")
	procEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfo      = user32.NewProc("GetMonitorInfoW")
)

type monitorInfo struct {
	size    uint32
	monitor rect
	work    rect
	flags   uint32
}

// Windows callbacky (syscall.NewCallback) se nikdy neuvolňují a proces jich smí mít jen ~2000.
// Proto vznikají jednou při startu a stav si předávají přes proměnné pod zámkem –
// dřív se tvořil nový callback při každém volání (každé 2 s + při každé změně průběhu
// na hlavním panelu) a aplikace po ~25 minutách spadla.
var (
	enumMu      sync.Mutex
	enumPid     = uint32(os.Getpid())
	enumFound   windows.HWND
	enumWorks   []rect
	enumPrimary rect

	enumWindowsCb = syscall.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
		var p uint32
		windows.GetWindowThreadProcessId(h, &p)
		if p != enumPid {
			return 1
		}
		buf := make([]uint16, 64)
		n, _ := windows.GetClassName(h, &buf[0], int32(len(buf)))
		if n > 0 && windows.UTF16ToString(buf[:n]) == "wailsWindow" {
			enumFound = h
			return 0
		}
		return 1
	})

	enumMonitorsCb = syscall.NewCallback(func(hm uintptr, _ uintptr, _ uintptr, _ uintptr) uintptr {
		mi := monitorInfo{size: uint32(unsafe.Sizeof(monitorInfo{}))}
		if r, _, _ := procGetMonitorInfo.Call(hm, uintptr(unsafe.Pointer(&mi))); r != 0 {
			enumWorks = append(enumWorks, mi.work)
			if mi.flags&1 != 0 { // MONITORINFOF_PRIMARY
				enumPrimary = mi.work
			}
		}
		return 1
	})
)

// ourWindow: hlavní okno Wails tohoto procesu (třída "wailsWindow").
func ourWindow() windows.HWND {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumFound = 0
	windows.EnumWindows(enumWindowsCb, nil)
	return enumFound
}

func monitors() (works []rect, primary rect) {
	enumMu.Lock()
	enumWorks, enumPrimary = nil, rect{}
	procEnumDisplayMonitors.Call(0, 0, enumMonitorsCb, 0)
	works, primary = enumWorks, enumPrimary
	enumWorks = nil
	enumMu.Unlock()
	if primary.w() == 0 && len(works) > 0 {
		primary = works[0]
	}
	return
}

// restoreWindow: vrátí okno tam, kde bylo (pokud ten monitor existuje), jinak na střed hlavního.
// Volá se se skrytým oknem (StartHidden), takže uživatel nevidí skok.
func restoreWindow(dataDir string) {
	s, ok := loadWinState(dataDir)
	h := ourWindow()
	if !ok || h == 0 {
		return
	}
	works, primary := monitors()
	if len(works) == 0 {
		return
	}
	r, same := fitRect(s.Normal, works, primary)
	const swpNoZOrder, swpNoActivate = 0x0004, 0x0010
	procSetWindowPos.Call(uintptr(h), 0, uintptr(r.L), uintptr(r.T), uintptr(r.w()), uintptr(r.h()), swpNoZOrder|swpNoActivate)
	if s.Max {
		procShowWindow.Call(uintptr(h), 3) // SW_MAXIMIZE – na monitoru, kde okno teď leží
	}
	if !same {
		engine.Log.Printf("okno: uložený monitor není připojený → hlavní monitor")
	}
}

// trackWindow: každé 2 s si poznamená normální pozici/velikost a maximalizaci; mění-li se, uloží.
func trackWindow(dataDir string, stop <-chan struct{}) {
	last, _ := loadWinState(dataDir)
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		if s, ok := currentWinState(last); ok && s != last {
			last = s
			saveWinState(dataDir, s)
		}
	}
}

func currentWinState(prev winState) (winState, bool) {
	h := ourWindow()
	if h == 0 {
		return prev, false
	}
	if r, _, _ := procIsIconic.Call(uintptr(h)); r != 0 {
		return prev, false // minimalizované – nechat poslední známý stav
	}
	if !windows.IsWindowVisible(h) {
		return prev, false // schované v liště
	}
	s := prev
	zoomed, _, _ := procIsZoomed.Call(uintptr(h))
	s.Max = zoomed != 0
	if !s.Max {
		var r rect
		if ok, _, _ := procGetWindowRect.Call(uintptr(h), uintptr(unsafe.Pointer(&r))); ok == 0 {
			return prev, false
		}
		s.Normal = r
	} else if prev.Normal.w() == 0 {
		// maximalizované dřív, než jsme viděli normální stav: aspoň monitor, kde je
		var r rect
		procGetWindowRect.Call(uintptr(h), uintptr(unsafe.Pointer(&r)))
		s.Normal = clampInto(rect{r.L + 100, r.T + 100, r.L + 1300, r.T + 900}, r)
	}
	return s, true
}

func saveWindowNow(dataDir string) {
	prev, _ := loadWinState(dataDir)
	if s, ok := currentWinState(prev); ok && s != prev {
		saveWinState(dataDir, s)
	}
}
