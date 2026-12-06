//go:build windows

package main

import "testing"

// The taskbar COM object (ITaskbarList3) must be creatable; without a window the state is just dropped.
func TestTaskbarInit(t *testing.T) {
	ch := newTaskbar()
	if ch == nil {
		t.Fatal("ITaskbarList3 cannot be created")
	}
	ch <- tbState{state: tbpfNormal, done: 1, total: 2}
	close(ch)
}
