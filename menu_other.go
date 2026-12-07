//go:build !darwin

package main

import "github.com/wailsapp/wails/v2/pkg/menu"

func appMenu() *menu.Menu { return nil }
