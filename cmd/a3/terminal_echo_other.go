//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows

package main

import "io"

func suppressTerminalEcho(io.Reader) (func() error, error) {
	return nil, nil
}
