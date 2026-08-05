package a3logo

import (
	"image"
	"image/color"
	"math"
	"sort"
)

// subSamples is the number of scanlines sampled per pixel row. Horizontal
// coverage is exact, so sampling rows is the only approximation left.
const subSamples = 16

type point struct {
	x float64
	y float64
}

type fillRule int

const (
	fillEvenOdd fillRule = iota
	fillNonZero
)

// shape is a set of closed contours filled with one rule. Even-odd fills the
// letterforms so counters stay open; non-zero unions the quads and joins that
// make up a stroked outline.
type shape struct {
	contours [][]point
	rule     fillRule
}

type edge struct {
	topX    float64
	topY    float64
	bottomY float64
	slope   float64
	winding int
}

type crossing struct {
	x       float64
	winding int
}

// rasterize returns per-pixel coverage in [0,1] for the shape on a width×height grid.
func rasterize(s shape, width, height int) []float64 {
	coverage := make([]float64, width*height)
	edges := buildEdges(s.contours)
	if len(edges) == 0 {
		return coverage
	}

	weight := 1.0 / float64(subSamples)
	crossings := make([]crossing, 0, len(edges))
	for y := 0; y < height; y++ {
		row := coverage[y*width : (y+1)*width]
		for sample := 0; sample < subSamples; sample++ {
			scanY := float64(y) + (float64(sample)+0.5)/float64(subSamples)
			crossings = scanCrossings(edges, scanY, crossings[:0])
			if len(crossings) < 2 {
				continue
			}
			addSpans(row, crossings, s.rule, weight)
		}
	}
	return coverage
}

func buildEdges(contours [][]point) []edge {
	var edges []edge
	for _, contour := range contours {
		for i := range contour {
			start, end := contour[i], contour[(i+1)%len(contour)]
			if start.y == end.y {
				continue
			}
			winding := 1
			if start.y > end.y {
				start, end = end, start
				winding = -1
			}
			edges = append(edges, edge{
				topX:    start.x,
				topY:    start.y,
				bottomY: end.y,
				slope:   (end.x - start.x) / (end.y - start.y),
				winding: winding,
			})
		}
	}
	return edges
}

func scanCrossings(edges []edge, scanY float64, out []crossing) []crossing {
	for _, e := range edges {
		if scanY < e.topY || scanY >= e.bottomY {
			continue
		}
		out = append(out, crossing{
			x:       e.topX + (scanY-e.topY)*e.slope,
			winding: e.winding,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].x < out[j].x })
	return out
}

func addSpans(row []float64, crossings []crossing, rule fillRule, weight float64) {
	winding := 0
	for i := 0; i < len(crossings)-1; i++ {
		winding += crossings[i].winding
		if !insideSpan(rule, winding, i) {
			continue
		}
		addSpan(row, crossings[i].x, crossings[i+1].x, weight)
	}
}

func insideSpan(rule fillRule, winding, index int) bool {
	if rule == fillNonZero {
		return winding != 0
	}
	return index%2 == 0
}

// addSpan accumulates horizontal coverage for [startX,endX) with exact
// fractional coverage at both ends.
func addSpan(row []float64, startX, endX, weight float64) {
	if endX <= 0 || startX >= float64(len(row)) || endX <= startX {
		return
	}
	startX = math.Max(startX, 0)
	endX = math.Min(endX, float64(len(row)))

	first, last := int(startX), int(math.Ceil(endX))-1
	if first == last {
		row[first] += (endX - startX) * weight
		return
	}
	row[first] += (float64(first+1) - startX) * weight
	for x := first + 1; x < last; x++ {
		row[x] += weight
	}
	row[last] += (endX - float64(last)) * weight
}

// paint blends a solid or gradient colour onto the canvas using the coverage mask.
func paint(canvas *image.RGBA, coverage []float64, colorAt func(x, y int) color.RGBA) {
	bounds := canvas.Bounds()
	width := bounds.Dx()
	for y := 0; y < bounds.Dy(); y++ {
		for x := 0; x < width; x++ {
			alpha := coverage[y*width+x]
			if alpha <= 0 {
				continue
			}
			alpha = math.Min(alpha, 1)
			canvas.SetRGBA(bounds.Min.X+x, bounds.Min.Y+y, over(colorAt(x, y), canvas.RGBAAt(bounds.Min.X+x, bounds.Min.Y+y), alpha))
		}
	}
}

// over composites an opaque source colour onto a premultiplied destination.
func over(src, dst color.RGBA, alpha float64) color.RGBA {
	keep := 1 - alpha
	return color.RGBA{
		R: blendChannel(src.R, dst.R, alpha, keep),
		G: blendChannel(src.G, dst.G, alpha, keep),
		B: blendChannel(src.B, dst.B, alpha, keep),
		A: blendChannel(0xFF, dst.A, alpha, keep),
	}
}

func blendChannel(src, dst uint8, alpha, keep float64) uint8 {
	return uint8(math.Round(float64(src)*alpha + float64(dst)*keep))
}

func signedArea(contour []point) float64 {
	area := 0.0
	for i := range contour {
		start, end := contour[i], contour[(i+1)%len(contour)]
		area += start.x*end.y - end.x*start.y
	}
	return area / 2
}

// counterClockwise returns the contour wound counter-clockwise so overlapping
// stroke pieces union instead of cancelling under the non-zero rule.
func counterClockwise(contour []point) []point {
	if signedArea(contour) > 0 {
		return contour
	}
	reversed := make([]point, len(contour))
	for i, p := range contour {
		reversed[len(contour)-1-i] = p
	}
	return reversed
}

// roundContour replaces every corner with a tangent arc of at most the given
// radius, clamped so short edges keep their shape.
func roundContour(contour []point, radius float64) []point {
	const arcSteps = 8

	rounded := make([]point, 0, len(contour)*(arcSteps+1))
	for i := range contour {
		previous := contour[(i-1+len(contour))%len(contour)]
		corner := contour[i]
		next := contour[(i+1)%len(contour)]

		into, intoLen := direction(corner, previous)
		away, awayLen := direction(corner, next)
		cut := math.Min(radius, math.Min(intoLen, awayLen)/2)
		if cut <= 0 {
			rounded = append(rounded, corner)
			continue
		}

		start := point{x: corner.x + into.x*cut, y: corner.y + into.y*cut}
		end := point{x: corner.x + away.x*cut, y: corner.y + away.y*cut}
		rounded = append(rounded, start)
		for step := 1; step < arcSteps; step++ {
			t := float64(step) / float64(arcSteps)
			rounded = append(rounded, quadraticAt(start, corner, end, t))
		}
		rounded = append(rounded, end)
	}
	return rounded
}

func direction(from, to point) (point, float64) {
	dx, dy := to.x-from.x, to.y-from.y
	length := math.Hypot(dx, dy)
	if length == 0 {
		return point{}, 0
	}
	return point{x: dx / length, y: dy / length}, length
}

func quadraticAt(start, control, end point, t float64) point {
	inverse := 1 - t
	return point{
		x: inverse*inverse*start.x + 2*inverse*t*control.x + t*t*end.x,
		y: inverse*inverse*start.y + 2*inverse*t*control.y + t*t*end.y,
	}
}
