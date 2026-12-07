//go:build windows

package main

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	toast "git.sr.ht/~jackmordaunt/go-toast/v2"
	"github.com/energye/systray"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"tenaxfer/internal/engine"
)

//go:embed assets/tray.ico
var trayIco []byte

//go:embed assets/icon.png
var iconPng []byte

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	powrprof                = windows.NewLazySystemDLL("powrprof.dll")
	shell32                 = windows.NewLazySystemDLL("shell32.dll")
	setThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
	getLogicalDrives        = kernel32.NewProc("GetLogicalDrives")
	setSuspendState         = powrprof.NewProc("SetSuspendState")
	getPwrCapabilities      = powrprof.NewProc("GetPwrCapabilities")
	shFileOperation         = shell32.NewProc("SHFileOperationW")
)

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001
)

// keepAwake: the PC does not sleep while a transfer runs (the screen may turn off).
// SetThreadExecutionState is per thread → its own locked thread.
func keepAwake() func(bool) {
	ch := make(chan bool, 8)
	go func() {
		goruntime.LockOSThread()
		cur := false
		for on := range ch {
			if on == cur {
				continue
			}
			cur = on
			if on {
				setThreadExecutionState.Call(esContinuous | esSystemRequired)
			} else {
				setThreadExecutionState.Call(esContinuous)
			}
		}
	}()
	var mu sync.Mutex
	last := false
	return func(on bool) {
		mu.Lock()
		defer mu.Unlock()
		if on != last {
			last = on
			select {
			case ch <- on:
			default:
			}
		}
	}
}

func hidden(c *exec.Cmd) *exec.Cmd {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return c
}

func openFile(p string) { hidden(exec.Command("rundll32", "url.dll,FileProtocolHandler", p)).Start() }

func showInFolder(p string) {
	if _, err := os.Stat(p); err != nil {
		exec.Command("explorer", filepath.Dir(p)).Start()
		return
	}
	exec.Command("explorer", "/select,", p).Start()
}

func drives() []string {
	m, _, _ := getLogicalDrives.Call()
	var out []string
	for i := 0; i < 26; i++ {
		if m&(1<<i) != 0 {
			out = append(out, string(rune('A'+i))+`:\`)
		}
	}
	return out
}

func hiddenLocal(p string, fi os.FileInfo) bool {
	if a, ok := fi.Sys().(*syscall.Win32FileAttributeData); ok {
		return a.FileAttributes&(windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_SYSTEM) != 0
	}
	return false
}

// toRecycleBin: delete into the Recycle Bin (SHFileOperation + FOF_ALLOWUNDO).
type shFileOpStruct struct {
	hwnd                  uintptr
	wFunc                 uint32
	pFrom                 *uint16
	pTo                   *uint16
	fFlags                uint16
	fAnyOperationsAborted int32
	hNameMappings         uintptr
	lpszProgressTitle     *uint16
}

// recycleBinOn: does deleting p in Explorer move it to the Recycle Bin? Not on network or removable drives,
// not when the bin is switched off for the drive ("Don't move files to the Recycle Bin") or by policy –
// then Windows deletes permanently and the UI must say so.
func recycleBinOn(p string) bool {
	if strings.HasPrefix(p, `\\`) {
		return false // network path
	}
	vol := make([]uint16, windows.MAX_PATH+1)
	pp, err := windows.UTF16PtrFromString(filepath.Clean(p))
	if err != nil || windows.GetVolumePathName(pp, &vol[0], uint32(len(vol))) != nil {
		return false
	}
	switch windows.GetDriveType(&vol[0]) {
	case windows.DRIVE_FIXED:
	default:
		return false // network, removable, CD…: no Recycle Bin
	}
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		if dword(root, `Software\Microsoft\Windows\CurrentVersion\Policies\Explorer`, "NoRecycleFiles") == 1 {
			return false
		}
	}
	const bb = `Software\Microsoft\Windows\CurrentVersion\Explorer\BitBucket`
	if dword(registry.CURRENT_USER, bb, "UseGlobalSettings") == 1 && dword(registry.CURRENT_USER, bb, "NukeOnDelete") == 1 {
		return false
	}
	name := make([]uint16, 64)
	if windows.GetVolumeNameForVolumeMountPoint(&vol[0], &name[0], uint32(len(name))) == nil {
		v := windows.UTF16ToString(name) // \\?\Volume{GUID}\
		if i, j := strings.Index(v, "{"), strings.Index(v, "}"); i >= 0 && j > i {
			if dword(registry.CURRENT_USER, bb+`\Volume\`+v[i:j+1], "NukeOnDelete") == 1 {
				return false
			}
		}
	}
	return true
}

func dword(root registry.Key, path, name string) uint64 {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return 0
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue(name)
	if err != nil {
		return 0
	}
	return v
}

func toRecycleBin(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	var buf []uint16
	for _, p := range paths {
		u, err := windows.UTF16FromString(filepath.Clean(p))
		if err != nil {
			return err
		}
		buf = append(buf, u...) // including the terminating zero
	}
	buf = append(buf, 0) // double zero at the end of the list
	const foDelete = 3
	const flags = 0x0040 | 0x0010 | 0x0004 | 0x0400 // ALLOWUNDO | NOCONFIRMATION | SILENT | NOERRORUI
	op := shFileOpStruct{wFunc: foDelete, pFrom: &buf[0], fFlags: flags}
	r, _, _ := shFileOperation.Call(uintptr(unsafe.Pointer(&op)))
	if r != 0 {
		return engine.Errf("moving to the Recycle Bin failed (code %d)", r)
	}
	if op.fAnyOperationsAborted != 0 {
		return engine.Err("deleting was interrupted")
	}
	return nil
}

// ---- power ----

func powerCaps() PowerCaps {
	var caps [128]byte // SYSTEM_POWER_CAPABILITIES – BOOLEANs at the start
	r, _, _ := getPwrCapabilities.Call(uintptr(unsafe.Pointer(&caps[0])))
	if r == 0 {
		return PowerCaps{Sleep: true, Why: engine.T("the power state cannot be determined")}
	}
	// [6] SystemS4 (hibernation supported), [8] HiberFilePresent (enabled)
	pc := PowerCaps{Sleep: true, Hibernate: caps[6] != 0 && caps[8] != 0}
	if !pc.Hibernate {
		pc.Why = engine.T("Hibernation is disabled in Windows – enable it with “powercfg /hibernate on” (as administrator).")
	}
	return pc
}

func powerAction(mode string) error {
	switch mode {
	case "shutdown":
		return hidden(exec.Command("shutdown", "/s", "/t", "0", "/d", "p:0:0")).Run()
	case "sleep", "hibernate":
		h := uintptr(0)
		if mode == "hibernate" {
			if !powerCaps().Hibernate {
				return engine.Err("hibernation is not enabled in Windows")
			}
			h = 1
		}
		r, _, err := setSuspendState.Call(h, 0, 0)
		if r == 0 {
			return engine.Errf("sleep failed: %v", err)
		}
	}
	return nil
}

// ---- notifications ----

var toastOnce sync.Once

func notifyOS(dataDir, title, body string) {
	toastOnce.Do(func() {
		icon := filepath.Join(dataDir, "tenaxfer.png")
		if _, err := os.Stat(icon); err != nil {
			os.WriteFile(icon, iconPng, 0o644)
		}
		exe, _ := os.Executable()
		toast.SetAppData(toast.AppData{AppID: "Tenaxfer", GUID: "{B3E1A7C4-58D2-4F6A-9C0E-2D7B8A1F4E39}", IconPath: icon, ActivationExe: exe})
	})
	n := toast.Notification{AppID: "Tenaxfer", Title: title, Body: body}
	if err := n.Push(); err != nil {
		engine.Log.Printf("notification failed: %v", err)
	}
}

// ---- tray icon ----

type platform struct {
	a         *App
	ready     atomic.Bool
	lastTip   time.Time
	lastTitle string
	mu        sync.Mutex
	tb        chan tbState
	pending   []engine.ItemView
	timerOn   bool
	trayHide  atomic.Bool
	trayOnce  sync.Once
}

func newPlatform(a *App) *platform {
	p := &platform{a: a, tb: newTaskbar()}
	p.applyTray() // tray icon only exists while "close to tray" is on
	return p
}

// startTray: systray.Run can run only once per process → started lazily, the first time
// the option is on; later off/on toggles delete/re-add the icon.
func (p *platform) startTray() {
	p.trayOnce.Do(func() {
		go func() {
			goruntime.LockOSThread()
			systray.Run(p.onReady, nil)
		}()
	})
}

func (p *platform) onReady() {
	systray.SetIcon(trayIco)
	systray.SetTitle("Tenaxfer")
	systray.SetTooltip("Tenaxfer")
	systray.SetOnClick(func(systray.IMenu) { p.a.showWindow() })
	systray.SetOnDClick(func(systray.IMenu) { p.a.showWindow() })
	systray.SetOnRClick(func(m systray.IMenu) { m.ShowMenu() })
	show := systray.AddMenuItem(engine.T("Show Tenaxfer"), "")
	show.Click(p.a.showWindow)
	systray.AddSeparator()
	stop := systray.AddMenuItem(engine.T("Stop all"), engine.T("Stop transfers and disconnect"))
	stop.Click(func() { go p.a.e().StopAll() })
	res := systray.AddMenuItem(engine.T("Resume all"), "")
	res.Click(func() { p.a.e().ResumeAll() })
	systray.AddSeparator()
	quit := systray.AddMenuItem(engine.T("Quit"), engine.T("Quit Tenaxfer (transfers resume on the next start)"))
	quit.Click(p.a.Quit)
	p.ready.Store(true)
	p.applyTray()
}

// applyTray: the icon is in the notification area ONLY while "close to tray" is on – without it
// the icon offers nothing (the X button quits anyway). Not hidden (NIS_HIDDEN proved unreliable),
// really removed.
func (p *platform) applyTray() {
	on := p.a.e().Settings().CloseToTray
	p.trayHide.Store(!on)
	switch {
	case !on:
		if p.ready.Load() {
			trayDelete()
		}
	case !p.ready.Load():
		p.startTray() // onReady adds the icon
	default:
		trayReAdd()
	}
}

var (
	procShellNotifyIcon       = shell32.NewProc("Shell_NotifyIconW")
	procFindWindowExW         = user32.NewProc("FindWindowExW")
	procRegisterWindowMessage = user32.NewProc("RegisterWindowMessageW")
	procPostMessageW          = user32.NewProc("PostMessageW")
	systrayClassName, _       = windows.UTF16PtrFromString("SystrayClass")
	taskbarCreatedName, _     = windows.UTF16PtrFromString("TaskbarCreated")
)

// nidState: NOTIFYICONDATAW (same layout as in the systray library); only Wnd+ID are used.
type nidState struct {
	Size                       uint32
	Wnd                        windows.HWND
	ID, Flags, CallbackMessage uint32
	Icon                       windows.Handle
	Tip                        [128]uint16
	State, StateMask           uint32
	Info                       [256]uint16
	Timeout, Version           uint32
	InfoTitle                  [64]uint16
	InfoFlags                  uint32
	GuidItem                   windows.GUID
	BalloonIcon                windows.Handle
}

// trayWindow: the systray library's window in this process (class "SystrayClass").
func trayWindow() windows.HWND {
	pid := uint32(os.Getpid())
	var h uintptr
	for i := 0; i < 1000; i++ {
		h, _, _ = procFindWindowExW.Call(0, h, uintptr(unsafe.Pointer(systrayClassName)), 0)
		if h == 0 {
			return 0
		}
		var p uint32
		windows.GetWindowThreadProcessId(windows.HWND(h), &p)
		if p == pid {
			return windows.HWND(h)
		}
	}
	return 0
}

// trayDelete removes the icon (NIM_DELETE; harmless when it is already gone).
func trayDelete() {
	h := trayWindow()
	if h == 0 {
		return
	}
	const nimDelete = 0x2
	n := nidState{Wnd: h, ID: 100} // ID 100 = the library's icon
	n.Size = uint32(unsafe.Sizeof(n))
	procShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&n)))
}

// trayReAdd: the library re-adds its icon on "TaskbarCreated" (Explorer restart) – reuse that.
func trayReAdd() {
	h := trayWindow()
	if h == 0 {
		return
	}
	msg, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(taskbarCreatedName)))
	if msg != 0 {
		procPostMessageW.Call(uintptr(h), msg, 0, 0)
	}
}

func (p *platform) hasTray() bool { return p.ready.Load() }

func (p *platform) tooltip(v []engine.ItemView) {
	p.mu.Lock()
	if wait := time.Second - time.Since(p.lastTip); wait > 0 {
		// at most once per second, but the last state (e.g. "all done") must not get lost
		p.pending = v
		if !p.timerOn {
			p.timerOn = true
			time.AfterFunc(wait, func() {
				p.mu.Lock()
				last := p.pending
				p.pending, p.timerOn = nil, false
				p.mu.Unlock()
				if last != nil {
					p.tooltip(last)
				}
			})
		}
		p.mu.Unlock()
		return
	}
	p.lastTip = time.Now()
	p.mu.Unlock()
	run, wait, retry := 0, 0, 0
	var speed float64
	var done, total int64
	for _, it := range v {
		switch it.Status {
		case engine.StRunning, engine.StRetrying, engine.StVerifying:
			run++
			speed += it.Speed
			if it.Status == engine.StRetrying {
				retry++
			}
		case engine.StQueued:
			wait++
		}
		if it.Status != engine.StDone && it.Status != engine.StError && it.Status != engine.StPaused {
			done += it.Done
			total += it.Size
		}
	}
	mbs := strings.Replace(fmt.Sprintf("%.1f", speed/(1<<20)), ".", ",", 1)
	tip, title := engine.T("Tenaxfer – nothing is transferring"), "Tenaxfer"
	st := tbState{state: tbpfNoProgress}
	if run+wait > 0 {
		tip = engine.Tf("Tenaxfer – running %d, waiting %d, %s MB/s", run, wait, mbs)
		if total > 0 {
			pct := done * 100 / total
			title = fmt.Sprintf("Tenaxfer – %d %% · %s MB/s", pct, mbs)
			if speed > 0 {
				title += " · " + engine.Tf("%s left", humanDur(float64(total-done)/speed))
			}
			if retry > 0 && retry == run {
				title = engine.Tf("Tenaxfer – %d %% · reconnecting", pct)
			}
			st = tbState{state: tbpfNormal, done: uint64(done), total: uint64(total)}
			if retry > 0 && retry == run {
				st.state = tbpfPaused
			}
		}
	}
	if p.tb != nil {
		select {
		case p.tb <- st:
		default:
		}
	}
	if title != p.lastTitle && p.a.ctx != nil {
		p.lastTitle = title
		runtime.WindowSetTitle(p.a.ctx, title)
	}
	if p.ready.Load() {
		systray.SetTooltip(tip)
		if p.trayHide.Load() {
			trayDelete() // an Explorer restart makes the library add it again
		}
	}
}

func humanDur(s float64) string {
	n := int(s + 0.5)
	switch {
	case n < 60:
		return fmt.Sprintf("%d s", n)
	case n < 3600:
		return fmt.Sprintf("%d min", (n+30)/60)
	default:
		return fmt.Sprintf("%d h %d min", n/3600, (n%3600)/60)
	}
}

func (p *platform) close() {
	if p.ready.Load() {
		systray.Quit()
	}
}
