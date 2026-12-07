package main

import "os/exec"

// makeJunction: a directory junction (no admin rights needed, unlike a symlink).
func makeJunction(target, link string) error {
	return exec.Command("cmd", "/c", "mklink", "/J", link, target).Run()
}
