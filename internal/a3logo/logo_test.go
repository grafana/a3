// Test overview:
//
// System under test: the deterministic Signal Echo A3 renderer.
// These tests protect the two converging echo layers, literal foreground mark,
// theme colors, icon legibility, transparent canvas, and asset manifest.
package a3logo

import (
	"image"
	"image/color"
	"testing"
)

func TestSignalEchoLayersLeadToOneForegroundMark(t *testing.T) {
	echoes := Echoes(ThemeDark)
	if len(echoes) != 2 {
		t.Fatalf("signal echo mark should have two echoes, got %d", len(echoes))
	}
	if echoes[0].OffsetX >= echoes[1].OffsetX || echoes[0].OffsetY >= echoes[1].OffsetY {
		t.Fatalf("echoes should converge on the foreground, got %+v", echoes)
	}
	if echoes[0].Color == echoes[1].Color {
		t.Fatalf("echoes should use distinct restrained accents, got %v", echoes[0].Color)
	}
	if got := Foreground(ThemeDark); got != (color.RGBA{R: 0xF4, G: 0x68, B: 0x00, A: 0xFF}) {
		t.Fatalf("foreground should use the Grafana-adjacent orange, got %v", got)
	}
}

func TestThemesKeepEveryLayerVisible(t *testing.T) {
	for _, tt := range []struct {
		name  string
		theme Theme
	}{
		{name: "dark", theme: ThemeDark},
		{name: "light", theme: ThemeLight},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mark, err := Render(512, tt.theme)
			if err != nil {
				t.Fatalf("render: %v", err)
			}

			colors := []color.RGBA{Echoes(tt.theme)[0].Color, Echoes(tt.theme)[1].Color, Foreground(tt.theme)}
			for _, want := range colors {
				if got := countNearColor(mark, want, 10); got < 128 {
					t.Fatalf("layer %v should remain visible, got %d pixels", want, got)
				}
			}
		})
	}
}

func TestGlyphPathsDescribeLiteralA3(t *testing.T) {
	paths := glyphPaths()
	if len(paths) != 3 {
		t.Fatalf("A3 should use two A strokes and one continuous 3, got %d paths", len(paths))
	}
	if len(paths[0]) != 3 || len(paths[1]) != 2 {
		t.Fatalf("A should have two legs and one crossbar, got %v", paths[:2])
	}
	if len(paths[2]) < 12 {
		t.Fatalf("3 should retain two rounded open lobes, got %v", paths[2])
	}
	if paths[0][2].x >= paths[2][0].x {
		t.Fatalf("A should finish before the 3 begins, got %v and %v", paths[0][2], paths[2][0])
	}
}

func TestRenderUsesTransparentSquareCanvasAtLogoAndIconSizes(t *testing.T) {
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
			if mark.Bounds().Dx() != tt.size || mark.Bounds().Dy() != tt.size {
				t.Fatalf("canvas should be %dx%d, got %v", tt.size, tt.size, mark.Bounds())
			}
			for _, corner := range []image.Point{{}, {X: tt.size - 1}, {Y: tt.size - 1}, {X: tt.size - 1, Y: tt.size - 1}} {
				if mark.RGBAAt(corner.X, corner.Y).A != 0 {
					t.Fatalf("corner %v should be transparent", corner)
				}
			}
			if got := countNearColor(mark, Foreground(tt.theme), 20); got < tt.size*tt.size/20 {
				t.Fatalf("literal A3 foreground should remain strong at %dpx, got %d pixels", tt.size, got)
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
	if string(first.Pix) != string(second.Pix) {
		t.Fatal("repeated renders should be byte-identical")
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
	want := map[string]int{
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
		got[asset.Name] = asset.Size
	}
	if len(got) != len(want) {
		t.Fatalf("assets should list %d files, got %d", len(want), len(got))
	}
	for name, size := range want {
		if got[name] != size {
			t.Fatalf("asset %s should be %dpx, got %d", name, size, got[name])
		}
	}
}

func countNearColor(mark *image.RGBA, want color.RGBA, tolerance uint8) int {
	count := 0
	for y := 0; y < mark.Bounds().Dy(); y++ {
		for x := 0; x < mark.Bounds().Dx(); x++ {
			got := mark.RGBAAt(x, y)
			if channelDistance(got.R, want.R) <= tolerance && channelDistance(got.G, want.G) <= tolerance && channelDistance(got.B, want.B) <= tolerance && got.A > 0xE0 {
				count++
			}
		}
	}
	return count
}

func channelDistance(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}
