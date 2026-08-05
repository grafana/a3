// a3-logo regenerates the a3 mark PNGs used by the README, the docs site, and
// anywhere else the project needs an icon.
//
// Usage:
//
//	go run ./internal/cmd/a3-logo [-dir docs/assets]
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/grafana/a3/internal/a3logo"
)

func main() {
	dir := flag.String("dir", filepath.Join("docs", "assets"), "directory to write the logo and icon PNGs into")
	flag.Parse()

	if err := a3logo.WriteAssets(*dir); err != nil {
		fmt.Fprintln(os.Stderr, "a3-logo:", err)
		os.Exit(1)
	}
	for _, asset := range a3logo.Assets() {
		fmt.Println("wrote", filepath.Join(*dir, asset.Name))
	}
}
