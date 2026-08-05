// Package a3logo draws the internal A3 Signal Echo mark.
//
// A clear foreground A3 is preceded by two restrained outline echoes. The
// layers suggest several agents converging on one result without weakening the
// literal project name at icon sizes.
//
// The mark is generated rather than hand-drawn so the README logo, docs site,
// and every icon size stay in step. Regenerate the PNGs in docs/assets with:
//
//	mise run logo
package a3logo

import (
	"fmt"
	"image"
	"image/color"
	"math"
)

// Theme selects colors tuned for the background behind the transparent mark.
type Theme int

const (
	// ThemeDark uses bright colors that hold their contrast on dark surfaces.
	ThemeDark Theme = iota
	// ThemeLight uses slightly deeper colors that hold their contrast on white.
	ThemeLight
)

// Echo describes one outline layer preceding the foreground A3.
type Echo struct {
	OffsetX float64
	OffsetY float64
	Color   color.RGBA
}

const (
	markWidth  = 1.30
	markHeight = 1.08

	foregroundStroke = 0.155
	echoStroke       = 0.032
	canvasMargin     = 0.07
	logoSize         = 1024
)

var (
	darkForeground  = color.RGBA{R: 0xF4, G: 0x68, B: 0x00, A: 0xFF}
	darkRedEcho     = color.RGBA{R: 0xF2, G: 0x3D, B: 0x3D, A: 0xFF}
	darkPurpleEcho  = color.RGBA{R: 0x8B, G: 0x5C, B: 0xF6, A: 0xFF}
	lightForeground = color.RGBA{R: 0xD9, G: 0x4F, B: 0x00, A: 0xFF}
	lightRedEcho    = color.RGBA{R: 0xC7, G: 0x2F, B: 0x3A, A: 0xFF}
	lightPurpleEcho = color.RGBA{R: 0x63, G: 0x43, B: 0xD1, A: 0xFF}
)

// Echoes returns the outline layers from furthest to nearest the foreground.
func Echoes(theme Theme) []Echo {
	purple, red := darkPurpleEcho, darkRedEcho
	if theme == ThemeLight {
		purple, red = lightPurpleEcho, lightRedEcho
	}
	return []Echo{
		{OffsetX: -0.11, OffsetY: -0.13, Color: purple},
		{OffsetX: -0.055, OffsetY: -0.065, Color: red},
	}
}

// Foreground returns the color of the literal A3 layer.
func Foreground(theme Theme) color.RGBA {
	if theme == ThemeLight {
		return lightForeground
	}
	return darkForeground
}

// Render draws the mark centered on a transparent square canvas of size pixels.
func Render(size int, theme Theme) (*image.RGBA, error) {
	if size < 1 {
		return nil, fmt.Errorf("logo size must be at least 1 pixel, got %d", size)
	}

	canvas := image.NewRGBA(image.Rect(0, 0, size, size))
	view := newViewport(size)
	for _, echo := range Echoes(theme) {
		drawGlyphs(canvas, view, echo.OffsetX, echo.OffsetY, echoStroke, echo.Color)
	}
	drawGlyphs(canvas, view, 0, 0, foregroundStroke, Foreground(theme))
	return canvas, nil
}

type viewport struct {
	size    int
	scale   float64
	originX float64
	originY float64
}

func newViewport(size int) viewport {
	scale := float64(size) * (1 - 2*canvasMargin) / math.Max(markWidth, markHeight)
	return viewport{
		size:    size,
		scale:   scale,
		originX: (float64(size) - markWidth*scale) / 2,
		originY: (float64(size) - markHeight*scale) / 2,
	}
}

func (v viewport) pixel(p point) point {
	return point{x: v.originX + p.x*v.scale, y: v.originY + p.y*v.scale}
}

func drawGlyphs(canvas *image.RGBA, view viewport, offsetX, offsetY, width float64, stroke color.RGBA) {
	paths := glyphPaths()
	for _, path := range paths {
		shifted := make([]point, 0, len(path))
		for _, p := range path {
			shifted = append(shifted, view.pixel(point{x: p.x + offsetX, y: p.y + offsetY}))
		}
		drawStroke(canvas, shifted, math.Max(width*view.scale, 1), stroke)
	}
}

// glyphPaths returns a deliberately small set of open strokes. The heavy
// foreground reads as solid custom lettering, while the same paths stay clear
// as thin echo outlines.
func glyphPaths() [][]point {
	return [][]point{
		// A legs and crossbar.
		{{x: 0.22, y: 0.94}, {x: 0.47, y: 0.28}, {x: 0.72, y: 0.94}},
		{{x: 0.34, y: 0.70}, {x: 0.60, y: 0.70}},
		// The 3 is one continuous open path through two rounded lobes.
		{{x: 0.82, y: 0.34}, {x: 1.05, y: 0.34}, {x: 1.15, y: 0.37}, {x: 1.20, y: 0.43}, {x: 1.21, y: 0.49}, {x: 1.17, y: 0.55}, {x: 1.08, y: 0.60}, {x: 0.92, y: 0.60}, {x: 1.08, y: 0.60}, {x: 1.18, y: 0.65}, {x: 1.22, y: 0.72}, {x: 1.22, y: 0.79}, {x: 1.17, y: 0.87}, {x: 1.06, y: 0.92}, {x: 0.82, y: 0.92}},
	}
}

func drawStroke(canvas *image.RGBA, path []point, width float64, stroke color.RGBA) {
	mark := shape{
		contours: strokeOpenPolyline(path, width),
		rule:     fillNonZero,
	}
	paint(canvas, rasterize(mark, canvas.Bounds().Dx(), canvas.Bounds().Dy()), solidPaint(stroke))
}

// strokeOpenPolyline turns an open path into filled quads and round caps so the
// mark can be stroked without a path library.
func strokeOpenPolyline(path []point, width float64) [][]point {
	if len(path) < 2 || width <= 0 {
		return nil
	}

	const capSteps = 12

	radius := width / 2
	stroked := make([][]point, 0, len(path)*2-1)
	for i := 0; i < len(path)-1; i++ {
		start, end := path[i], path[i+1]
		along, length := direction(start, end)
		if length == 0 {
			continue
		}
		offset := point{x: -along.y * radius, y: along.x * radius}
		stroked = append(stroked, counterClockwise([]point{
			{x: start.x + offset.x, y: start.y + offset.y},
			{x: end.x + offset.x, y: end.y + offset.y},
			{x: end.x - offset.x, y: end.y - offset.y},
			{x: start.x - offset.x, y: start.y - offset.y},
		}))
	}
	for _, p := range path {
		stroked = append(stroked, joinDisc(p, radius, capSteps))
	}
	return stroked
}

func joinDisc(center point, radius float64, steps int) []point {
	disc := make([]point, 0, steps)
	for i := 0; i < steps; i++ {
		angle := 2 * math.Pi * float64(i) / float64(steps)
		disc = append(disc, point{
			x: center.x + radius*math.Cos(angle),
			y: center.y + radius*math.Sin(angle),
		})
	}
	return counterClockwise(disc)
}

func solidPaint(c color.RGBA) func(int, int) color.RGBA {
	return func(int, int) color.RGBA { return c }
}
