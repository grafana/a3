//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"

	"golang.org/x/sys/windows"
)

type fileDescriptor interface {
	Fd() uintptr
}

func suppressTerminalEcho(input io.Reader) (func() error, error) {
	file, ok := input.(fileDescriptor)
	if !ok {
		return nil, nil
	}
	handle := windows.Handle(file.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(handle, &mode); errors.Is(err, windows.ERROR_INVALID_HANDLE) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("inspect console: %w", err)
	}
	if mode&windows.ENABLE_ECHO_INPUT == 0 {
		return nil, nil
	}
	if err := windows.SetConsoleMode(handle, mode&^windows.ENABLE_ECHO_INPUT); err != nil {
		return nil, fmt.Errorf("disable console echo: %w", err)
	}
	return func() error {
		if err := windows.SetConsoleMode(handle, mode); err != nil {
			return fmt.Errorf("restore console mode: %w", err)
		}
		return nil
	}, nil
}
