package imagehelpertest

import (
	"image"
	"image/color"
	"math"
	"testing"
)

// Near reports whether the pixel of m at x and y is want, give or take
// tolerance in each channel.
func Near(m image.Image, x, y int, want color.NRGBA, tolerance float64) bool {
	c := color.NRGBAModel.Convert(m.At(m.Bounds().Min.X+x, m.Bounds().Min.Y+y)).(color.NRGBA)
	for _, d := range []float64{float64(c.R) - float64(want.R), float64(c.G) - float64(want.G), float64(c.B) - float64(want.B), float64(c.A) - float64(want.A)} {
		if math.Abs(d) > tolerance {
			return false
		}
	}
	return true
}

// The four quarters of the orientation files' picture, stood upright.
var quarters = [4]color.NRGBA{{220, 30, 30, 255}, {30, 180, 60, 255}, {40, 70, 210, 255}, {235, 235, 235, 255}}

// WantUpright fails the test unless m is that picture, upright.
func WantUpright(t testing.TB, m image.Image) {
	t.Helper()
	w, h := m.Bounds().Dx(), m.Bounds().Dy()
	for i, want := range quarters {
		if x, y := w/4+i%2*w/2, h/4+i/2*h/2; !Near(m, x, y, want, 6) {
			t.Errorf("quarter %d is %v, want %v", i, m.At(x, y), want)
		}
	}
}
