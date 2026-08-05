//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type fileCLITerminalReader struct {
	file *os.File
}

func isCLIStdinTerminal(reader io.Reader) bool {
	file, ok := reader.(*os.File)
	if !ok {
		return false
	}
	_, err := getCLITerminalState(int(file.Fd()))
	return err == nil
}

func newFileCLITerminalReader(reader io.Reader) cliTerminalReader {
	file, ok := reader.(*os.File)
	if !ok {
		return nil
	}
	return &fileCLITerminalReader{file: file}
}

func (r *fileCLITerminalReader) ReadLine(ctx context.Context, secret bool) (line string, resultErr error) {
	fd := int(r.file.Fd())
	if secret {
		state, err := getCLITerminalState(fd)
		if err != nil {
			return "", err
		}
		noEcho := *state
		noEcho.Lflag &^= unix.ECHO
		if err := setCLITerminalState(fd, &noEcho); err != nil {
			return "", err
		}
		defer func() {
			if err := setCLITerminalState(fd, state); resultErr == nil && err != nil {
				resultErr = err
			}
		}()
	}

	var value strings.Builder
	buffer := []byte{0}
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		ready, err := unix.Poll(poll, 50)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return "", err
		}
		if ready == 0 {
			continue
		}
		if poll[0].Revents&(unix.POLLERR|unix.POLLNVAL) != 0 {
			return "", io.ErrUnexpectedEOF
		}
		if poll[0].Revents&unix.POLLIN == 0 {
			if poll[0].Revents&unix.POLLHUP != 0 {
				return "", io.EOF
			}
			continue
		}
		read, err := r.file.Read(buffer)
		if read > 0 {
			switch buffer[0] {
			case '\n', '\r':
				return value.String(), nil
			default:
				value.WriteByte(buffer[0])
			}
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return "", err
		}
		if read == 0 {
			return "", io.EOF
		}
	}
}
