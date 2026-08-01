// Test overview:
//
// System under test: the a3logo asset manifest and the PNG writer behind cmd/a3-logo.
// These tests exercise the file list, the sizes each PNG is written at, and failures when the target directory is missing.
// The suite protects docs/assets from losing an icon size or gaining a differently sized logo.

package a3logo

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteAssetsRendersEveryPNG(t *testing.T) {
	dir := t.TempDir()

	if err := WriteAssets(dir); err != nil {
		t.Fatalf("write assets: %v", err)
	}

	for _, asset := range Assets() {
		path := filepath.Join(dir, asset.Name)
		file, err := os.Open(path)
		if err != nil {
			t.Fatalf("open %s: %v", asset.Name, err)
		}
		written, err := png.Decode(file)
		closeErr := file.Close()
		if err != nil {
			t.Fatalf("decode %s: %v", asset.Name, err)
		}
		if closeErr != nil {
			t.Fatalf("close %s: %v", asset.Name, closeErr)
		}

		bounds := written.Bounds()
		if bounds.Dx() != asset.Size || bounds.Dy() != asset.Size {
			t.Fatalf("%s should be %dpx square, got %dx%d", asset.Name, asset.Size, bounds.Dx(), bounds.Dy())
		}
	}
}

func TestWriteAssetsReportsMissingDirectory(t *testing.T) {
	err := WriteAssets(filepath.Join(t.TempDir(), "missing"))

	if err == nil {
		t.Fatal("writing into a missing directory should fail")
	}
}
