//go:build windows

package main

import "testing"

// COM objekt hlavního panelu (ITaskbarList3) musí jít vytvořit; bez okna se stav jen zahodí.
func TestTaskbarInit(t *testing.T) {
	ch := newTaskbar()
	if ch == nil {
		t.Fatal("ITaskbarList3 nejde vytvořit")
	}
	ch <- tbState{state: tbpfNormal, done: 1, total: 2}
	close(ch)
}
