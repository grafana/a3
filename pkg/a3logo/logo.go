// Package a3logo draws the a3 mark: three overlapping capital As that cascade
// down and to the right, one A for each of the three ways to run a3.
//
// The mark is generated rather than hand-drawn so the README logo, the docs
// site logo, and every icon size stay in step. Regenerate the PNGs in
// docs/assets with:
//
//	go run ./cmd/a3-logo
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
	// ThemeDark draws the gradient letterforms alone, which reads well on dark
	// backgrounds and at icon sizes.
	ThemeDark Theme = iota
	// ThemeLight adds a thin ink outline so the mark keeps its shape against
	// white backgrounds such as the README on github.com.
	ThemeLight
)

// Letter is one A in the mark, positioned in letter units where an A is one
// unit tall.
type Letter struct {
	// Left is the x position in letter units.
	Left float64
	// Top is the y position in letter units.
	Top float64
	// Width is the letter width in letter units.
	Width float64
	// Height is the letter height in letter units.
	Height float64
	// Start is the gradient color at the top of the letter.
	Start color.RGBA
	// End is the gradient color at the foot of the letter.
	End color.RGBA
}

const (
	letterWidth  = 0.8
	letterHeight = 1.0

	// cascadeX and cascadeY step each A down and to the right of the one in
	// front of it. The step is wide enough to clear the counter of the A behind
	// and short enough to keep the three As overlapping on a near-square canvas.
	cascadeX = 0.45
	cascadeY = 0.40

	// canvasMargin is the share of the canvas kept clear around the mark.
	canvasMargin = 0.06

	// outlineWidth is the light-theme stroke width in letter units.
	outlineWidth = 0.010

	// logoSize is the pixel size of the full logo assets.
	logoSize = 1024
)

var outlineColor = color.RGBA{R: 0x1B, G: 0x1B, B: 0x1F, A: 0xFF}

// Letters returns the three As from front to back: the first A is the darkest
// and sits on top of the others.
func Letters() []Letter {
	gradients := [][2]color.RGBA{
		{{R: 0xE0, G: 0x4B, B: 0x12, A: 0xFF}, {R: 0xEE, G: 0x6C, B: 0x1F, A: 0xFF}},
		{{R: 0xF1, G: 0x86, B: 0x1F, A: 0xFF}, {R: 0xF7, G: 0x9E, B: 0x28, A: 0xFF}},
		{{R: 0xF9, G: 0xB0, B: 0x2D, A: 0xFF}, {R: 0xFD, G: 0xC9, B: 0x43, A: 0xFF}},
	}

	letters := make([]Letter, 0, len(gradients))
	for i, gradient := range gradients {
		letters = append(letters, Letter{
			Left:   float64(i) * cascadeX,
			Top:    float64(i) * cascadeY,
			Width:  letterWidth,
			Height: letterHeight,
			Start:  gradient[0],
			End:    gradient[1],
		})
	}
	return letters
}

// Render draws the mark centred on a transparent square canvas of size pixels.
func Render(size int, theme Theme) (*image.RGBA, error) {
	if size < 1 {
		return nil, fmt.Errorf("logo size must be at least 1 pixel, got %d", size)
	}

	canvas := image.NewRGBA(image.Rect(0, 0, size, size))
	view := newViewport(size)
	letters := Letters()
	for i := len(letters) - 1; i >= 0; i-- {
		drawLetter(canvas, letters[i], theme, view)
	}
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
	markWidth := letterWidth + 2*cascadeX
	markHeight := letterHeight + 2*cascadeY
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

func (v viewport) unitX(x int) float64 {
	return (float64(x) + 0.5 - v.originX) / v.scale
}

func (v viewport) unitY(y int) float64 {
	return (float64(y) + 0.5 - v.originY) / v.scale
}

func drawLetter(canvas *image.RGBA, letter Letter, theme Theme, view viewport) {
	contours := make([][]point, 0, 2)
	for _, contour := range letterContours(letter) {
		pixels := make([]point, 0, len(contour))
		for _, p := range contour {
			pixels = append(pixels, view.pixel(p))
		}
		contours = append(contours, pixels)
	}

	if theme == ThemeLight {
		stroke := shape{contours: strokeContours(contours, math.Max(outlineWidth*view.scale, 1)), rule: fillNonZero}
		paint(canvas, rasterize(stroke, view.size, view.size), func(int, int) color.RGBA { return outlineColor })
	}

	fill := shape{contours: contours}
	paint(canvas, rasterize(fill, view.size, view.size), gradientPaint(letter, view))
}

// letterContours returns the A outline and its counter, rounded at the corners,
// in letter units.
func letterContours(letter Letter) [][]point {
	const (
		legInset     = 0.17 // horizontal width of a leg at the foot.
		counterApex  = 0.215
		crossbarTop  = 0.46
		crossbarFoot = 0.60
		outlineRound = 0.022
		counterRound = 0.014
	)

	at := func(fx, fy float64) point {
		return point{x: letter.Left + fx*letter.Width, y: letter.Top + fy*letter.Height}
	}
	// inner walks the straight inner edge of a leg, shared by the counter above
	// the crossbar and the open gap below it.
	inner := func(fy, side float64) float64 {
		return 0.5 + side*(0.5-legInset)*(fy-counterApex)/(1-counterApex)
	}

	outline := []point{
		at(0.5, 0),
		at(1, 1),
		at(1-legInset, 1),
		at(inner(crossbarFoot, 1), crossbarFoot),
		at(inner(crossbarFoot, -1), crossbarFoot),
		at(legInset, 1),
		at(0, 1),
	}
	counter := []point{
		at(0.5, counterApex),
		at(inner(crossbarTop, 1), crossbarTop),
		at(inner(crossbarTop, -1), crossbarTop),
	}

	return [][]point{
		roundContour(outline, outlineRound*letter.Height),
		roundContour(counter, counterRound*letter.Height),
	}
}

// strokeContours turns outlines into filled quads and round joins so the mark
// can be stroked without a path library.
func strokeContours(contours [][]point, width float64) [][]point {
	const joinSteps = 12

	radius := width / 2
	stroked := make([][]point, 0, len(contours))
	for _, contour := range contours {
		for i := range contour {
			start, end := contour[i], contour[(i+1)%len(contour)]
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
			stroked = append(stroked, joinDisc(start, radius, joinSteps))
		}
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

// gradientPaint shades a letter from Start at its apex to End at its feet, with
// a slight lean to the right so the three As catch the light the same way.
func gradientPaint(letter Letter, view viewport) func(x, y int) color.RGBA {
	const lean = 0.3

	span := lean*letter.Width + letter.Height
	return func(x, y int) color.RGBA {
		along := lean*(view.unitX(x)-letter.Left) + (view.unitY(y) - letter.Top)
		return lerpColor(letter.Start, letter.End, clamp(along/span, 0, 1))
	}
}

func lerpColor(from, to color.RGBA, t float64) color.RGBA {
	return color.RGBA{
		R: lerpChannel(from.R, to.R, t),
		G: lerpChannel(from.G, to.G, t),
		B: lerpChannel(from.B, to.B, t),
		A: 0xFF,
	}
}

func lerpChannel(from, to uint8, t float64) uint8 {
	return uint8(math.Round(float64(from) + (float64(to)-float64(from))*t))
}

func clamp(value, low, high float64) float64 {
	return math.Min(math.Max(value, low), high)
}
