// Test overview:
//
// System under test: the a3logo package that draws the three-A a3 mark and the PNG assets it ships as.
// These tests exercise letter layout, canvas geometry, per-letter colour, theme outlines, render determinism, and the asset manifest.
// The suite protects the published logo from silently losing an A, its transparent canvas, or its light-background outline.

package a3logo

import (
	"image"
	"image/color"
	"math"
	"testing"
)

func TestLettersSpellThreeAs(t *testing.T) {
	letters := Letters()
	if len(letters) != 3 {
		t.Fatalf("a3 mark should use three As, got %d", len(letters))
	}

	for i, letter := range letters {
		if letter.Width <= 0 || letter.Height <= 0 {
			t.Fatalf("letter %d has empty box %vx%v", i, letter.Width, letter.Height)
		}
		if i == 0 {
			continue
		}
		previous := letters[i-1]
		if letter.Left <= previous.Left {
			t.Fatalf("letter %d should cascade right of letter %d, got %v then %v", i, i-1, previous.Left, letter.Left)
		}
		if letter.Top <= previous.Top {
			t.Fatalf("letter %d should cascade below letter %d, got %v then %v", i, i-1, previous.Top, letter.Top)
		}
		if letter.Left >= previous.Left+previous.Width {
			t.Fatalf("letter %d should overlap letter %d, got left %v after right edge %v", i, i-1, letter.Left, previous.Left+previous.Width)
		}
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
			total++
			visible[nearestLetter(letters, pixel)]++
		}
	}

	if total == 0 {
		t.Fatal("mark has no opaque pixels")
	}
	for i, count := range visible {
		if share := float64(count) / float64(total); share < 0.1 {
			t.Fatalf("letter %d covers only %.1f%% of the mark, it should stay visible", i, share*100)
		}
	}
}

func TestRenderOutlinesTheMarkOnlyForLightBackgrounds(t *testing.T) {
	for _, tt := range []struct {
		name    string
		theme   Theme
		outline bool
	}{
		{name: "light", theme: ThemeLight, outline: true},
		{name: "dark", theme: ThemeDark, outline: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mark, err := Render(512, tt.theme)
			if err != nil {
				t.Fatalf("render: %v", err)
			}

			ink := 0
			bounds := mark.Bounds()
			for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
				for x := bounds.Min.X; x < bounds.Max.X; x++ {
					pixel := mark.RGBAAt(x, y)
					if pixel.A == 0xFF && luminance(pixel) < 80 {
						ink++
					}
				}
			}

			if tt.outline && ink < 512 {
				t.Fatalf("light theme should outline the mark, got %d ink pixels", ink)
			}
			if !tt.outline && ink != 0 {
				t.Fatalf("dark theme should not outline the mark, got %d ink pixels", ink)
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

func luminance(pixel color.RGBA) float64 {
	return 0.2126*float64(pixel.R) + 0.7152*float64(pixel.G) + 0.0722*float64(pixel.B)
}
