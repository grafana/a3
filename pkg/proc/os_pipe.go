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
}

func (r *autoCloseReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if err != nil {
		r.close()
	}
	return n, err
}

func (r *autoCloseReader) close() {
	r.once.Do(func() {
		_ = r.reader.Close()
	})
}
