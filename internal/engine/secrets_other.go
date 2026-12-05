//go:build !windows

package engine

func PlatformSecrets() Secrets { return NewMemSecrets() }
