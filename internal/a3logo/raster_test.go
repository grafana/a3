// Test overview:
//
// System under test: the scanline rasterizer and contour helpers the a3 mark is drawn with.
// These tests exercise coverage accuracy, even-odd holes, non-zero unions for stroked outlines, and corner rounding.
// The suite protects the logo drawing primitives from coverage or winding regressions that would punch holes in the mark.

package a3logo

import (
	"math"
	"testing"
)

func TestRasterizeCoversFilledArea(t *testing.T) {
	square := shape{contours: [][]point{{
		{x: 2, y: 2},
		{x: 8, y: 2},
		{x: 8, y: 6},
		{x: 2, y: 6},
	}}}

	coverage := rasterize(square, 10, 10)

	if got := coverage[4*10+4]; got != 1 {
		t.Fatalf("inside pixel should be fully covered, got %v", got)
	}
	if got := coverage[0]; got != 0 {
		t.Fatalf("outside pixel should be empty, got %v", got)
	}

	total := 0.0
	for _, value := range coverage {
		total += value
	}
	if math.Abs(total-24) > 0.01 {
		t.Fatalf("coverage should total the 24px area, got %v", total)
	}
}

func TestRasterizeAntiAliasesPartialPixels(t *testing.T) {
	half := shape{contours: [][]point{{
		{x: 0, y: 0},
		{x: 0.5, y: 0},
		{x: 0.5, y: 1},
		{x: 0, y: 1},
	}}}

	coverage := rasterize(half, 1, 1)

	if math.Abs(coverage[0]-0.5) > 0.01 {
		t.Fatalf("half-covered pixel should read 0.5, got %v", coverage[0])
	}
}

func TestRasterizeEvenOddLeavesHoles(t *testing.T) {
	ring := shape{contours: [][]point{
		{{x: 0, y: 0}, {x: 10, y: 0}, {x: 10, y: 10}, {x: 0, y: 10}},
		{{x: 3, y: 3}, {x: 7, y: 3}, {x: 7, y: 7}, {x: 3, y: 7}},
	}}

	coverage := rasterize(ring, 10, 10)

	if got := coverage[5*10+5]; got != 0 {
		t.Fatalf("hole should stay empty, got %v", got)
	}
	if got := coverage[1*10+1]; got != 1 {
		t.Fatalf("ring should stay filled, got %v", got)
	}
}

func TestRasterizeNonZeroUnionsOverlappingShapes(t *testing.T) {
	overlap := shape{
		rule: fillNonZero,
		contours: [][]point{
			counterClockwise([]point{{x: 0, y: 0}, {x: 6, y: 0}, {x: 6, y: 6}, {x: 0, y: 6}}),
			counterClockwise([]point{{x: 4, y: 4}, {x: 4, y: 10}, {x: 10, y: 10}, {x: 10, y: 4}}),
		},
	}

	coverage := rasterize(overlap, 10, 10)

	if got := coverage[5*10+5]; got != 1 {
		t.Fatalf("overlap should stay filled under the non-zero rule, got %v", got)
	}
}

func TestStrokeOpenPolylineDoesNotCloseThePath(t *testing.T) {
	path := []point{{x: 1, y: 8}, {x: 5, y: 1}, {x: 9, y: 8}}
	stroke := shape{
		contours: strokeOpenPolyline(path, 2),
		rule:     fillNonZero,
	}

	coverage := rasterize(stroke, 10, 10)

	if got := coverage[8*10+5]; got != 0 {
		t.Fatalf("open polyline should not draw the horizontal base, got coverage %v", got)
	}
	if got := coverage[4*10+3]; got == 0 {
		t.Fatal("open polyline should draw the left leg")
	}
	if got := coverage[4*10+7]; got == 0 {
		t.Fatal("open polyline should draw the right leg")
	}
}

func TestCounterClockwiseNormalizesWinding(t *testing.T) {
	clockwise := []point{{x: 0, y: 0}, {x: 4, y: 0}, {x: 4, y: 4}, {x: 0, y: 4}}

	normalized := counterClockwise(clockwise)

	if signedArea(normalized) <= 0 {
		t.Fatalf("normalized contour should wind counter-clockwise, got area %v", signedArea(normalized))
	}
	if signedArea(counterClockwise(normalized)) != signedArea(normalized) {
		t.Fatal("normalizing an already counter-clockwise contour should not change it")
	}
}

func TestRoundContourSoftensCornersWithinRadius(t *testing.T) {
	square := []point{{x: 0, y: 0}, {x: 10, y: 0}, {x: 10, y: 10}, {x: 0, y: 10}}

	rounded := roundContour(square, 2)

	if len(rounded) <= len(square) {
		t.Fatalf("rounding should add arc points, got %d", len(rounded))
	}
	for _, corner := range square {
		for _, got := range rounded {
			if got == corner {
				t.Fatalf("corner %v should be replaced by an arc", corner)
			}
		}
	}
	for _, got := range rounded {
		if got.x < -0.001 || got.x > 10.001 || got.y < -0.001 || got.y > 10.001 {
			t.Fatalf("rounded point %v escaped the original contour", got)
		}
	}
}
