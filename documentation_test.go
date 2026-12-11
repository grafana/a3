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

func TestTransparentLogoHasSafePadding(t *testing.T) {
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
	wantBounds := image.Rect(0, 0, 1024, 1024)
	if logo.Bounds() != wantBounds {
		t.Fatalf("logo bounds = %v, want %v", logo.Bounds(), wantBounds)
	}

	visible := image.Rectangle{}
	for y := logo.Bounds().Min.Y; y < logo.Bounds().Max.Y; y++ {
		for x := logo.Bounds().Min.X; x < logo.Bounds().Max.X; x++ {
			_, _, _, alpha := logo.At(x, y).RGBA()
			// Ignore nearly transparent chroma-key edge noise that is invisible in
			// browsers but can extend the formal alpha bounds by a pixel.
			if alpha >= 0x0100 {
				point := image.Rect(x, y, x+1, y+1)
				visible = visible.Union(point)
			}
		}
	}
	if visible.Empty() {
		t.Fatal("transparent logo has no visible pixels")
	}
	margins := []int{
		visible.Min.X - logo.Bounds().Min.X,
		visible.Min.Y - logo.Bounds().Min.Y,
		logo.Bounds().Max.X - visible.Max.X,
		logo.Bounds().Max.Y - visible.Max.Y,
	}
	for _, margin := range margins {
		if margin < 48 || margin > 160 {
			t.Fatalf("visible logo bounds = %v, want 48-160px safe margins", visible)
		}
	}
	if delta := margins[0] - margins[2]; delta < -24 || delta > 24 {
		t.Fatalf("horizontal margins = %d and %d, want within 24px", margins[0], margins[2])
	}
	if delta := margins[1] - margins[3]; delta < -24 || delta > 24 {
		t.Fatalf("vertical margins = %d and %d, want within 24px", margins[1], margins[3])
	}
}
