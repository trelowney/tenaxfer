//go:build darwin

package main

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation
#import <Foundation/Foundation.h>
#include <stdlib.h>

// trashItem: Finder's Trash (Put Back works). Returns NULL or the error text (caller frees).
static char *trashItem(const char *path) {
	@autoreleasepool {
		NSURL *u = [NSURL fileURLWithPath:[NSString stringWithUTF8String:path]];
		NSError *err = nil;
		if ([[NSFileManager defaultManager] trashItemAtURL:u resultingItemURL:nil error:&err]) return NULL;
		return strdup(err ? [[err localizedDescription] UTF8String] : "unknown error");
	}
}
*/
import "C"

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"tenaxfer/internal/engine"
)

func openFile(p string)     { exec.Command("open", p).Start() }
func showInFolder(p string) { exec.Command("open", "-R", p).Start() }

func hiddenFlag(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Flags&0x8000 != 0 // UF_HIDDEN
}

func mountGlobs() []string { return []string{"/Volumes/*"} }

// awakeCmd: caffeinate keeps the Mac awake (not the display) and ends with Tenaxfer (-w).
func awakeCmd() *exec.Cmd {
	return exec.Command("caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
}

// trashable: a local disk (a network share has no Trash – Finder deletes there too).
func trashable(p string) bool {
	var st syscall.Statfs_t
	for d := p; ; {
		if syscall.Statfs(d, &st) == nil {
			return st.Flags&0x1000 != 0 // MNT_LOCAL
		}
		up := d[:max(strings.LastIndex(d, "/"), 1)]
		if up == d {
			return false
		}
		d = up
	}
}

func trash(p string) error {
	cs := C.CString(p)
	defer C.free(unsafe.Pointer(cs))
	if e := C.trashItem(cs); e != nil {
		defer C.free(unsafe.Pointer(e))
		return errors.New(C.GoString(e))
	}
	return nil
}

// ---- power ----

func powerCaps() PowerCaps {
	return PowerCaps{Sleep: true, Why: engine.T("macOS hibernates by itself when needed.")}
}

func powerAction(mode string) error {
	var c *exec.Cmd
	switch mode {
	case "shutdown":
		c = exec.Command("osascript", "-e", `tell application "System Events" to shut down`)
	case "sleep":
		c = exec.Command("pmset", "sleepnow")
	default:
		return engine.Err("hibernation is not available on this system")
	}
	if out, err := c.CombinedOutput(); err != nil {
		return engine.Errf("%s failed: %s", mode, strings.TrimSpace(string(out)))
	}
	return nil
}

// ---- notifications ----

func notifyOS(dataDir, title, body string) {
	q := func(s string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"` }
	if err := exec.Command("osascript", "-e", "display notification "+q(body)+" with title "+q(title)).Run(); err != nil {
		engine.Log.Printf("notification failed: %v", err)
	}
}
