package proc

import (
	"io"
	"os"
	"sync"
)

func outputPipe(assign func(*os.File)) (io.Reader, func(), func(), error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	assign(writer)
	closeWriter := func() {
		_ = writer.Close()
	}
	closeBoth := func() {
		_ = reader.Close()
		_ = writer.Close()
	}
	return &autoCloseReader{reader: reader}, closeWriter, closeBoth, nil
}

type autoCloseReader struct {
	reader *os.File
	once   sync.Once
	err    error
}

func (r *autoCloseReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if err != nil {
		// Preserve the read error; Close retains its own error for explicit callers.
		_ = r.Close()
	}
	return n, err
}

func (r *autoCloseReader) Close() error {
	r.once.Do(func() {
		r.err = r.reader.Close()
	})
	return r.err
}
