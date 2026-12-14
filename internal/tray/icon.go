package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

// RenderIconPNG generates a crisp 32x32 RGBA PNG tray icon representing the current status.
// Windows Vista+ CreateIconFromResourceEx accepts raw PNG bytes directly to create an HICON.
func RenderIconPNG(state StatusState) ([]byte, error) {
	const size = 32
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	bg := statusColor(state)
	border := darkenColor(bg, 0.72)
	fg := color.NRGBA{R: 255, G: 255, B: 255, A: 255}

	cx, cy := 15.5, 15.5
	outerR := 14.5
	innerR := 12.6

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx := float64(x) - cx
			dy := float64(y) - cy
			dist := math.Hypot(dx, dy)

			if dist > outerR+0.7 {
				continue
			}

			// Smooth outer edge antialiasing
			alpha := clamp01(outerR + 0.5 - dist)
			c := bg
			if dist > innerR {
				t := clamp01((dist - innerR) / (outerR - innerR))
				c = blendColor(bg, border, t)
			}

			// Draw a clean ticket / voucher silhouette in the center
			if isTicketSymbol(x, y, state) {
				c = fg
			}

			c.A = uint8(math.Round(alpha * 255))
			img.SetNRGBA(x, y, c)
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func isTicketSymbol(x, y int, state StatusState) bool {
	// Voucher card rectangle: x in [7..24], y in [10..21]
	if x < 7 || x > 24 || y < 10 || y > 21 {
		return false
	}
	// Semicircular ticket notches on left & right middle edges
	if (x == 7 || x == 24) && (y == 15 || y == 16) {
		return false
	}
	if (x == 8 || x == 23) && (y == 15 || y == 16) {
		return false
	}
	// Subtle vertical perforation dots on the right third
	if x == 19 && (y == 12 || y == 14 || y == 17 || y == 19) {
		return false
	}
	// When stopped, carve a diagonal slash / pause bar inside the ticket
	if state == StateStopped {
		if x >= 11 && x <= 16 && (y == 15 || y == 16) {
			return false
		}
	}
	return true
}

func statusColor(state StatusState) color.NRGBA {
	switch state {
	case StateRunning:
		return color.NRGBA{R: 22, G: 163, B: 74, A: 255} // Green (#16A34A)
	case StateDegraded:
		return color.NRGBA{R: 217, G: 119, B: 6, A: 255} // Amber (#D97706)
	case StateStopped:
		return color.NRGBA{R: 220, G: 38, B: 38, A: 255} // Red (#DC2626)
	default:
		return color.NRGBA{R: 71, G: 85, B: 105, A: 255} // Slate (#475569)
	}
}

func darkenColor(c color.NRGBA, factor float64) color.NRGBA {
	return color.NRGBA{
		R: uint8(math.Round(float64(c.R) * factor)),
		G: uint8(math.Round(float64(c.G) * factor)),
		B: uint8(math.Round(float64(c.B) * factor)),
		A: c.A,
	}
}

func blendColor(a, b color.NRGBA, t float64) color.NRGBA {
	return color.NRGBA{
		R: uint8(math.Round(float64(a.R)*(1-t) + float64(b.R)*t)),
		G: uint8(math.Round(float64(a.G)*(1-t) + float64(b.G)*t)),
		B: uint8(math.Round(float64(a.B)*(1-t) + float64(b.B)*t)),
		A: 255,
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
