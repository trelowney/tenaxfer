//go:build windows

package main

import (
	goruntime "runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"tenaxfer/internal/engine"
)

// Progress on the taskbar button (ITaskbarList3): green bar, yellow while reconnecting.

const (
	tbpfNoProgress = 0
	tbpfNormal     = 2
	tbpfPaused     = 8 // yellow – outage, reconnecting
)

type tbState struct {
	state       int
	done, total uint64
}

var (
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	clsidTaskbarList     = windows.GUID{Data1: 0x56FDF344, Data2: 0xFD6D, Data3: 0x11d0, Data4: [8]byte{0x95, 0x8A, 0x00, 0x60, 0x97, 0xC9, 0xA0, 0x90}}
	iidITaskbarList3     = windows.GUID{Data1: 0xEA1AFB91, Data2: 0x9E28, Data3: 0x4B86, Data4: [8]byte{0x90, 0xE9, 0x9E, 0x9F, 0x8A, 0x5E, 0xEF, 0xAF}}
)

// taskbarInit: COM object on its own thread; returns a channel for state changes (nil = unavailable).
func newTaskbar() chan tbState {
	ch := make(chan tbState, 8)
	ready := make(chan bool)
	go func() {
		goruntime.LockOSThread()
		windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED)
		var obj unsafe.Pointer
		hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidTaskbarList)), 0, 1, // CLSCTX_INPROC_SERVER
			uintptr(unsafe.Pointer(&iidITaskbarList3)), uintptr(unsafe.Pointer(&obj)))
		if hr != 0 || obj == nil {
			engine.Log.Printf("taskbar: ITaskbarList3 unavailable (0x%x)", hr)
			ready <- false
			return
		}
		vt := *(**[11]uintptr)(obj)
		syscall.SyscallN(vt[3], uintptr(obj)) // HrInit
		ready <- true
		last := tbState{state: -1}
		for st := range ch {
			if st == last {
				continue
			}
			h := ourWindow()
			if h == 0 {
				continue
			}
			syscall.SyscallN(vt[10], uintptr(obj), uintptr(h), uintptr(st.state)) // SetProgressState
			if st.state != tbpfNoProgress && st.total > 0 {
				syscall.SyscallN(vt[9], uintptr(obj), uintptr(h), uintptr(st.done), uintptr(st.total)) // SetProgressValue
			}
			last = st
		}
	}()
	if !<-ready {
		return nil
	}
	return ch
}
