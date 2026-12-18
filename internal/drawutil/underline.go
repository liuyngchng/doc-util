// Package drawutil provides drawing utilities for image annotation.
package drawutil

import (
	"image"
	"image/color"
	"math"
)

// Red is a bright red color for hotword underlines.
var Red = color.RGBA{R: 255, G: 0, B: 0, A: 255}

// DrawUnderline draws a wavy red underline on an RGBA image.
// (x, y) is the baseline the wave hangs below; the curve stays at or below y
// so it does not overlap the text above it.
// width and thickness are in pixels.
func DrawUnderline(img *image.RGBA, x, y, width, thickness int) {
	if width <= 0 || thickness <= 0 {
		return
	}
	bounds := img.Bounds()
	x0 := clamp(x, 0, bounds.Max.X)
	x1 := clamp(x+width, 0, bounds.Max.X)
	if x1 <= x0 {
		return
	}

	// Wavy underline: a sine curve spanning [y, y+amplitude]. amplitude and
	// wavelength scale with thickness so the wave stays proportional at any
	// DPI (thickness is 2px at 150dpi, 4px in the OCR path).
	amplitude := float64(2 * thickness) // total vertical span below y
	period := float64(3 * thickness)    // wavelength; 6px at the default 2px
	if period < 6 {
		period = 6
	}

	for px := x0; px < x1; px++ {
		// Phase uses (px-x) so the wave begins at y (a crest) at the left edge.
		wave := 0.5 - 0.5*math.Cos(2*math.Pi*float64(px-x)/period) // [0, 1]
		cy := y + int(math.Round(wave*amplitude))
		py0 := clamp(cy, 0, bounds.Max.Y)
		py1 := clamp(cy+thickness, 0, bounds.Max.Y)
		for py := py0; py < py1; py++ {
			off := py*img.Stride + px*4
			img.Pix[off+0] = Red.R
			img.Pix[off+1] = Red.G
			img.Pix[off+2] = Red.B
			img.Pix[off+3] = Red.A
		}
	}
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}