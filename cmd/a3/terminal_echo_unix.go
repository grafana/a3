//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package main

import (
	"errors"
	"fmt"
	"io"
	"syscall"

	"golang.org/x/sys/unix"
)

type fileDescriptor interface {
	Fd() uintptr
}

func suppressTerminalEcho(input io.Reader) (func() error, error) {
	file, ok := input.(fileDescriptor)
	if !ok {
		return nil, nil
	}
	fd := int(file.Fd())
	state, err := getTerminalState(fd)
	if errors.Is(err, unix.ENOTTY) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect terminal: %w", err)
	}
	if state.Lflag&syscall.ECHO == 0 {
		return nil, nil
	}
	secretState := *state
	secretState.Lflag &^= syscall.ECHO
	if err := setTerminalState(fd, &secretState); err != nil {
		return nil, fmt.Errorf("disable terminal echo: %w", err)
	}
	return func() error {
		if err := setTerminalState(fd, state); err != nil {
			return fmt.Errorf("restore terminal state: %w", err)
		}
		return nil
	}, nil
}
