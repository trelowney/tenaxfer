//go:build !windows

package main

import "errors"

func makeJunction(target, link string) error { return errors.New("junctions are Windows only") }
