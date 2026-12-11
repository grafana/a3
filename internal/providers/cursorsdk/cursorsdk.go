// Package cursorsdk runs Cursor's local agent through the official
// @cursor/sdk package. a3 starts a small Node worker for each turn and talks
// to it in JSON lines; protocol.go and worker/protocol.mjs are the two sides
// of that protocol.
//

package cursorsdk

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/grafana/a3/internal/providers"
)

// workerFiles is the Node worker, built into the binary; a change to a
// worker script needs a rebuild.
//
//go:embed worker/*.mjs
var workerFiles embed.FS

// workerEntry is the script Node runs, inside the worker folder.
const workerEntry = "worker.mjs"

// Build returns the Node command that runs the worker. req.CommandPath is
// the Node executable; empty uses A3_CURSOR_SDK_NODE, then node on PATH. The
// worker reads its turn from stdin, so argv names only the script.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if len(req.ExtraArgs) > 0 {
		return providers.CommandSpec{}, errors.New("the Cursor SDK worker takes no extra arguments")
	}
	dir, err := workerDir()
	if err != nil {
		return providers.CommandSpec{}, err
	}
	node := req.CommandPath
	if node == "" {
		node = os.Getenv("A3_CURSOR_SDK_NODE")
	}
	if node == "" {
		node = "node"
	}
	return providers.CommandSpec{
		Path:    node,
		Args:    []string{filepath.Join(dir, workerEntry)},
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

var (
	workerOnce sync.Once
	workerPath string
	workerErr  error
)

// workerDir writes the embedded worker into a private folder named after its
// content, once per process, and returns the folder. A folder that holds the
// same content already is reused.
func workerDir() (string, error) {
	workerOnce.Do(func() { workerPath, workerErr = writeWorker() })
	return workerPath, workerErr
}

func writeWorker() (string, error) {
	files, err := fs.Glob(workerFiles, "worker/*.mjs")
	if err != nil {
		return "", err
	}
	contents := map[string][]byte{}
	sum := sha256.New()
	for _, name := range files {
		content, err := workerFiles.ReadFile(name)
		if err != nil {
			return "", err
		}
		contents[filepath.Base(name)] = content
		sum.Write([]byte(name))
		sum.Write(content)
	}
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "a3", "cursor-sdk-worker", hex.EncodeToString(sum.Sum(nil))[:16])
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create the Cursor SDK worker folder: %w", err)
	}
	for name, content := range contents {
		path := filepath.Join(dir, name)
		if existing, err := os.ReadFile(path); err == nil && string(existing) == string(content) { //nolint:gosec // a3's own cache folder.
			continue
		}
		// Write next to the file and rename, so a worker that starts
		// meanwhile never reads half a file.
		tmp, err := os.CreateTemp(dir, name+".*")
		if err != nil {
			return "", fmt.Errorf("write the Cursor SDK worker: %w", err)
		}
		_, writeErr := tmp.Write(content)
		closeErr := tmp.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			_ = os.Remove(tmp.Name())
			return "", fmt.Errorf("write the Cursor SDK worker: %w", err)
		}
		if err := os.Rename(tmp.Name(), path); err != nil {
			_ = os.Remove(tmp.Name())
			return "", fmt.Errorf("write the Cursor SDK worker: %w", err)
		}
	}
	return dir, nil
}
