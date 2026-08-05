// Package a3logo draws the internal a3 mark assets: three overlapping A-shaped
// arrowheads followed by a 3. The fading As make the name readable while
// retaining the original three-A motif.
//
// The mark is generated rather than hand-drawn so the README logo, the docs
// site logo, and every icon size stay in step. Regenerate the PNGs in
// docs/assets with:
//
//	mise run logo
package a3logo

import (
	"fmt"
	"image"
	"image/color"
	"math"
)

// Theme selects how the mark is drawn for the background behind it.
type Theme int

const (
	// ThemeDark draws dark background-coloured separation around the arrowheads,
	// which reads well on GitHub dark backgrounds and at icon sizes.
	ThemeDark Theme = iota
	// ThemeLight draws white separation around the arrowheads so the mark keeps
	// its overlapping shape against light backgrounds such as the README on
	// github.com.
	ThemeLight
)

// Letter is one A-shaped arrowhead in the mark, positioned in letter units where
// an A is one unit tall.
type Letter struct {
	// Left is the x position in letter units.
	Left float64
	// Top is the y position in letter units.
	Top float64
	// Width is the arrowhead width in letter units.
	Width float64
	// Height is the arrowhead height in letter units.
	Height float64
	// Start is the colour at the top of the arrowhead.
	Start color.RGBA
	// End is the colour at the foot of the arrowhead.
	End color.RGBA
}

const (
	// These proportions match docs/assets/logo-options/a3-option-05-folded-ribbon.svg:
	// each arrowhead is 80x162px, with the next one starting 64px to the right.
	arrowheadWidth       = 80.0 / 162.0
	arrowheadHeight      = 1.0
	arrowheadStep        = 64.0 / 162.0
	arrowheadStrokeWidth = 19.0 / 162.0
	separatorStrokeWidth = 31.0 / 162.0

	// threeGap separates the A motif from the trailing numeral. threeWidth
	// deliberately keeps the numeral narrow enough to read as one compact mark.
	threeGap   = 0.16
	threeWidth = 0.31

	// canvasMargin is the share of the canvas kept clear around the mark.
	canvasMargin = 0.08

	// logoSize is the pixel size of the full logo assets.
	logoSize = 1024
)

var (
	darkSeparator  = color.RGBA{R: 0x0D, G: 0x11, B: 0x17, A: 0xFF}
	lightSeparator = color.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF}
)

// Letters returns the three As from left to right. The first two use lighter,
// warmer orange tones so they recede behind the strongest final A. Later
// letters are painted on top so their background-coloured separators keep the
// overlaps readable.
func Letters() []Letter {
	colors := []color.RGBA{
		{R: 0xFF, G: 0xD3, B: 0xAC, A: 0xFF},
		{R: 0xFB, G: 0xA9, B: 0x5C, A: 0xFF},
		{R: 0xF4, G: 0x77, B: 0x21, A: 0xFF},
	}

	letters := make([]Letter, 0, len(colors))
	for i, c := range colors {
		letters = append(letters, Letter{
			Left:   float64(i) * arrowheadStep,
			Top:    0,
			Width:  arrowheadWidth,
			Height: arrowheadHeight,
			Start:  c,
			End:    c,
		})
	}
	return letters
}

// Three returns the trailing numeral in the same coordinate system as Letters.
func Three() Letter {
	return Letter{
		Left:   arrowheadWidth + 2*arrowheadStep + threeGap,
		Top:    0,
		Width:  threeWidth,
		Height: arrowheadHeight,
		Start:  color.RGBA{R: 0xD3, G: 0x4B, B: 0x11, A: 0xFF},
		End:    color.RGBA{R: 0xD3, G: 0x4B, B: 0x11, A: 0xFF},
	}
}

// Render draws the mark centred on a transparent square canvas of size pixels.
func Render(size int, theme Theme) (*image.RGBA, error) {
	if size < 1 {
		return nil, fmt.Errorf("logo size must be at least 1 pixel, got %d", size)
	}

	canvas := image.NewRGBA(image.Rect(0, 0, size, size))
	view := newViewport(size)
	for _, letter := range Letters() {
		drawLetter(canvas, letter, theme, view)
	}
	drawThree(canvas, Three(), theme, view)
	return canvas, nil
}

// viewport maps letter units onto pixels on a square canvas.
type viewport struct {
	size    int
	scale   float64
	originX float64
	originY float64
}

func newViewport(size int) viewport {
	markWidth := Three().Left + threeWidth
	markHeight := arrowheadHeight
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

func drawLetter(canvas *image.RGBA, letter Letter, theme Theme, view viewport) {
	drawStroke(canvas, arrowheadPath(letter), letter.Start, theme, view)
}

func drawThree(canvas *image.RGBA, three Letter, theme Theme, view viewport) {
	// A continuous path gives the 3 the same rounded, folded-ribbon character
	// as the A strokes while leaving its left side open and unmistakable.
	path := []point{
		{x: three.Left, y: three.Top},
		{x: three.Left + three.Width, y: three.Top},
		{x: three.Left + three.Width, y: three.Top + three.Height/2},
		{x: three.Left, y: three.Top + three.Height/2},
		{x: three.Left + three.Width, y: three.Top + three.Height/2},
		{x: three.Left + three.Width, y: three.Top + three.Height},
		{x: three.Left, y: three.Top + three.Height},
	}
	drawStroke(canvas, path, three.Start, theme, view)
}

func drawStroke(canvas *image.RGBA, path []point, stroke color.RGBA, theme Theme, view viewport) {
	pixels := make([]point, 0, len(path))
	for _, p := range path {
		pixels = append(pixels, view.pixel(p))
	}

	separator := shape{
		contours: strokeOpenPolyline(pixels, math.Max(separatorStrokeWidth*view.scale, 1)),
		rule:     fillNonZero,
	}
	paint(canvas, rasterize(separator, view.size, view.size), solidPaint(separatorColor(theme)))

	fold := shape{
		contours: strokeOpenPolyline(pixels, math.Max(arrowheadStrokeWidth*view.scale, 1)),
		rule:     fillNonZero,
	}
	paint(canvas, rasterize(fold, view.size, view.size), solidPaint(stroke))
}

func arrowheadPath(letter Letter) []point {
	return []point{
		{x: letter.Left, y: letter.Top + letter.Height},
		{x: letter.Left + letter.Width/2, y: letter.Top},
		{x: letter.Left + letter.Width, y: letter.Top + letter.Height},
	}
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
	return func(int, int) color.RGBA {
		return c
	}
}

func separatorColor(theme Theme) color.RGBA {
	if theme == ThemeLight {
		return lightSeparator
	}
	return darkSeparator
}
