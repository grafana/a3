// Test overview:
//
// System under test: the internal a3logo renderer for the three-arrowhead-plus-3 a3 mark.
// These tests exercise arrowhead layout, the trailing numeral, canvas geometry,
// per-arrowhead colour, theme separators, render determinism, and the asset manifest.
// The suite protects the published logo from silently losing an A or 3, its
// transparent canvas, or its background-coloured separation.

package a3logo

import (
	"image"
	"image/color"
	"math"
	"testing"
)

func TestLettersSpellThreeArrowheadAs(t *testing.T) {
	letters := Letters()
	if len(letters) != 3 {
		t.Fatalf("a3 mark should use three As, got %d", len(letters))
	}

	wantColors := []color.RGBA{
		{R: 0xFF, G: 0xD3, B: 0xAC, A: 0xFF},
		{R: 0xFB, G: 0xA9, B: 0x5C, A: 0xFF},
		{R: 0xF4, G: 0x77, B: 0x21, A: 0xFF},
	}
	for i, letter := range letters {
		if letter.Width <= 0 || letter.Height <= 0 {
			t.Fatalf("letter %d has empty box %vx%v", i, letter.Width, letter.Height)
		}
		if letter.Start != wantColors[i] || letter.End != wantColors[i] {
			t.Fatalf("letter %d should use its warm solid colour %v, got %v to %v", i, wantColors[i], letter.Start, letter.End)
		}
		if i == 0 {
			continue
		}
		previous := letters[i-1]
		if letter.Left <= previous.Left {
			t.Fatalf("letter %d should sit right of letter %d, got %v then %v", i, i-1, previous.Left, letter.Left)
		}
		if letter.Top != previous.Top {
			t.Fatalf("letter %d should share a baseline with letter %d, got tops %v and %v", i, i-1, letter.Top, previous.Top)
		}
		if letter.Left >= previous.Left+previous.Width {
			t.Fatalf("letter %d should overlap letter %d, got left %v after right edge %v", i, i-1, letter.Left, previous.Left+previous.Width)
		}
		if letter.Left <= previous.Left+previous.Width/2 {
			t.Fatalf("letter %d should leave each arrowhead readable, got left %v too close to %v", i, letter.Left, previous.Left)
		}
	}

	three := Three()
	if three.Left <= letters[len(letters)-1].Left+letters[len(letters)-1].Width {
		t.Fatalf("trailing 3 should follow the A motif, got left %v", three.Left)
	}
	if three.Start != (color.RGBA{R: 0xD3, G: 0x4B, B: 0x11, A: 0xFF}) || three.End != three.Start {
		t.Fatalf("trailing 3 should use the strongest orange, got %v to %v", three.Start, three.End)
	}

	for i, letter := range letters {
		for j, other := range letters {
			if i >= j {
				continue
			}
			if colorDistance(midColor(letter), midColor(other)) < 24 {
				t.Fatalf("letters %d and %d need visibly different gradients, got %v and %v", i, j, midColor(letter), midColor(other))
			}
		}
	}
}

func TestRenderUsesTransparentSquareCanvas(t *testing.T) {
	for _, tt := range []struct {
		name  string
		size  int
		theme Theme
	}{
		{name: "icon dark", size: 32, theme: ThemeDark},
		{name: "icon light", size: 64, theme: ThemeLight},
		{name: "logo dark", size: 256, theme: ThemeDark},
		{name: "logo light", size: 256, theme: ThemeLight},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mark, err := Render(tt.size, tt.theme)
			if err != nil {
				t.Fatalf("render: %v", err)
			}

			bounds := mark.Bounds()
			if bounds.Dx() != tt.size || bounds.Dy() != tt.size {
				t.Fatalf("canvas should be %dx%d, got %dx%d", tt.size, tt.size, bounds.Dx(), bounds.Dy())
			}
			for _, corner := range []image.Point{
				{X: bounds.Min.X, Y: bounds.Min.Y},
				{X: bounds.Max.X - 1, Y: bounds.Min.Y},
				{X: bounds.Min.X, Y: bounds.Max.Y - 1},
				{X: bounds.Max.X - 1, Y: bounds.Max.Y - 1},
			} {
				if _, _, _, alpha := mark.At(corner.X, corner.Y).RGBA(); alpha != 0 {
					t.Fatalf("corner %v should be transparent, got alpha %d", corner, alpha)
				}
			}
			if painted := countPainted(mark); painted < tt.size*tt.size/10 {
				t.Fatalf("mark should fill the canvas, got %d painted pixels of %d", painted, tt.size*tt.size)
			}
		})
	}
}

func TestRenderShowsEveryLetter(t *testing.T) {
	mark, err := Render(512, ThemeDark)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	letters := Letters()
	visible := make([]int, len(letters))
	total := 0
	bounds := mark.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			pixel := mark.RGBAAt(x, y)
			if pixel.A != 0xFF {
				continue
			}
			nearest := nearestLetter(letters, pixel)
			if colorDistance(midColor(letters[nearest]), pixel) > 40 {
				continue
			}
			total++
			visible[nearest]++
		}
	}

	if total == 0 {
		t.Fatal("mark has no coloured arrowhead pixels")
	}
	for i, count := range visible {
		if share := float64(count) / float64(total); share < 0.1 {
			t.Fatalf("letter %d covers only %.1f%% of the coloured mark, it should stay visible", i, share*100)
		}
	}
}

func TestRenderShowsTrailingThree(t *testing.T) {
	mark, err := Render(512, ThemeDark)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	three := Three()
	visible := 0
	for y := mark.Bounds().Min.Y; y < mark.Bounds().Max.Y; y++ {
		for x := mark.Bounds().Min.X; x < mark.Bounds().Max.X; x++ {
			pixel := mark.RGBAAt(x, y)
			if pixel.A == 0xFF && colorDistance(pixel, three.Start) < 40 {
				visible++
			}
		}
	}
	if visible < 512 {
		t.Fatalf("trailing 3 should remain visible, got %d coloured pixels", visible)
	}
}

func TestRenderUsesThemeColoredSeparation(t *testing.T) {
	for _, tt := range []struct {
		name      string
		theme     Theme
		separator color.RGBA
	}{
		{name: "light", theme: ThemeLight, separator: color.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF}},
		{name: "dark", theme: ThemeDark, separator: color.RGBA{R: 0x0D, G: 0x11, B: 0x17, A: 0xFF}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mark, err := Render(512, tt.theme)
			if err != nil {
				t.Fatalf("render: %v", err)
			}

			separation := 0
			bounds := mark.Bounds()
			for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
				for x := bounds.Min.X; x < bounds.Max.X; x++ {
					pixel := mark.RGBAAt(x, y)
					if pixel.A == 0xFF && colorDistance(pixel, tt.separator) < 4 {
						separation++
					}
				}
			}

			if separation < 512 {
				t.Fatalf("%s theme should draw background-coloured separation, got %d pixels", tt.name, separation)
			}
		})
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	first, err := Render(128, ThemeLight)
	if err != nil {
		t.Fatalf("render first: %v", err)
	}
	second, err := Render(128, ThemeLight)
	if err != nil {
		t.Fatalf("render second: %v", err)
	}

	if len(first.Pix) != len(second.Pix) {
		t.Fatalf("renders differ in size, got %d and %d bytes", len(first.Pix), len(second.Pix))
	}
	for i := range first.Pix {
		if first.Pix[i] != second.Pix[i] {
			t.Fatalf("renders differ at byte %d, got %d and %d", i, first.Pix[i], second.Pix[i])
		}
	}
}

func TestRenderRejectsEmptyCanvas(t *testing.T) {
	for _, size := range []int{0, -8} {
		if _, err := Render(size, ThemeDark); err == nil {
			t.Fatalf("render(%d) should fail", size)
		}
	}
}

func TestAssetsCoverLogosAndIconSizes(t *testing.T) {
	wantSizes := map[string]int{
		"a3-logo.png":       logoSize,
		"a3-logo-dark.png":  logoSize,
		"a3-logo-light.png": logoSize,
		"a3-icon-32.png":    32,
		"a3-icon-64.png":    64,
		"a3-icon-128.png":   128,
		"a3-icon-256.png":   256,
		"a3-icon-512.png":   512,
	}

	got := make(map[string]int)
	for _, asset := range Assets() {
		if _, seen := got[asset.Name]; seen {
			t.Fatalf("asset %s listed twice", asset.Name)
		}
		got[asset.Name] = asset.Size
	}

	if len(got) != len(wantSizes) {
		t.Fatalf("assets should list %d files, got %d", len(wantSizes), len(got))
	}
	for name, size := range wantSizes {
		if got[name] != size {
			t.Fatalf("asset %s should be %dpx, got %dpx", name, size, got[name])
		}
	}
}

func countPainted(mark *image.RGBA) int {
	painted := 0
	bounds := mark.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if mark.RGBAAt(x, y).A != 0 {
				painted++
			}
		}
	}
	return painted
}

func nearestLetter(letters []Letter, pixel color.RGBA) int {
	nearest := 0
	best := math.Inf(1)
	for i, letter := range letters {
		if distance := colorDistance(midColor(letter), pixel); distance < best {
			nearest, best = i, distance
		}
	}
	return nearest
}

func midColor(letter Letter) color.RGBA {
	return color.RGBA{
		R: uint8((int(letter.Start.R) + int(letter.End.R)) / 2),
		G: uint8((int(letter.Start.G) + int(letter.End.G)) / 2),
		B: uint8((int(letter.Start.B) + int(letter.End.B)) / 2),
		A: 0xFF,
	}
}

func colorDistance(a, b color.RGBA) float64 {
	dr := float64(a.R) - float64(b.R)
	dg := float64(a.G) - float64(b.G)
	db := float64(a.B) - float64(b.B)
	return math.Sqrt(dr*dr + dg*dg + db*db)
}
