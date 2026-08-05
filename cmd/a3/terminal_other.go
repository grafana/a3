//go:build !darwin && !linux

package main

import "io"

func isCLIStdinTerminal(io.Reader) bool { return false }

func newFileCLITerminalReader(io.Reader) cliTerminalReader { return nil }
