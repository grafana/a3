package a3

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestDocumentationUsesLowercaseBrand(t *testing.T) {
	t.Parallel()

	uppercaseBrand := regexp.MustCompile(`(^|[^[:alnum:]_])A3([^[:alnum:]_]|$)`)
	paths := []string{"README.md", "exp/README.md", "pkg/ai-ui/README.md"}
	err := filepath.WalkDir("docs", func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		switch filepath.Ext(path) {
		case ".html", ".md", ".yaml", ".yml":
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range paths {
		contents, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if uppercaseBrand.Match(contents) {
			t.Errorf("%s contains uppercase a3 branding", path)
		}
	}
}

func TestTransparentLogoHasEvenPadding(t *testing.T) {
	t.Parallel()

	file, err := os.Open("docs/assets/a3-logo-transparent.png")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	logo, err := png.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	wantBounds := image.Rect(0, 0, 824, 580)
	if logo.Bounds() != wantBounds {
		t.Fatalf("logo bounds = %v, want %v", logo.Bounds(), wantBounds)
	}

	visible := image.Rectangle{}
	for y := logo.Bounds().Min.Y; y < logo.Bounds().Max.Y; y++ {
		for x := logo.Bounds().Min.X; x < logo.Bounds().Max.X; x++ {
			_, _, _, alpha := logo.At(x, y).RGBA()
			if alpha != 0 {
				point := image.Rect(x, y, x+1, y+1)
				visible = visible.Union(point)
			}
		}
	}
	wantVisible := image.Rect(32, 32, 792, 548)
	if visible != wantVisible {
		t.Fatalf("visible logo bounds = %v, want %v", visible, wantVisible)
	}
}
