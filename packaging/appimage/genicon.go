//go:build ignore

package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

const size = 512

func main() {
	outPath := filepath.Join("packaging", "appimage", "ai-usage-tray.png")
	if len(os.Args) > 1 {
		outPath = os.Args[1]
	}

	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	// Rounded-square dark tile geometry with subtle padding.
	const (
		pad    = 24.0
		tileW  = size - pad*2
		tileH  = size - pad*2
		radius = 104.0
	)

	// Centered 2-bar pill motif matching the tray icon.
	topBar := capsule{x: 100, y: 186, w: 312, h: 66}
	bottomBar := capsule{x: 100, y: 280, w: 312, h: 42}
	topFill := capsule{x: 100, y: 186, w: 312 * 0.65, h: 66}
	bottomFill := capsule{x: 100, y: 280, w: 312 * 0.35, h: 42}

	for y := 0; y < size; y++ {
		py := float64(y) + 0.5
		t := py / float64(size)
		// Subtle vertical gradient: #141824 -> #0C0F17
		bgR := lerp(0x14, 0x0C, t)
		bgG := lerp(0x18, 0x0F, t)
		bgB := lerp(0x24, 0x17, t)

		for x := 0; x < size; x++ {
			px := float64(x) + 0.5
			tileDist := roundedRectSDF(px, py, pad, pad, tileW, tileH, radius)
			tileCov := clamp01(0.5 - tileDist)
			if tileCov <= 0 {
				continue
			}

			r, g, b, a := bgR, bgG, bgB, tileCov

			// Subtle inner border ring (#2C344A).
			if tileDist <= 0 && tileDist > -5.5 {
				ring := clamp01((tileDist + 5.5) / 1.5)
				if tileDist > -1.5 {
					ring *= clamp01(-tileDist / 1.5)
				}
				r, g, b = blendOver(r, g, b, 0x2C, 0x34, 0x4A, ring*0.95)
			}

			// Top bar track (#F8FAFC @ 25%) + fill (#F8FAFC @ 100%)
			if tc := topBar.coverage(px, py); tc > 0 {
				r, g, b = blendOver(r, g, b, 0xF8, 0xFA, 0xFC, tc*0.25)
				if fc := math.Min(tc, topFill.coverage(px, py)); fc > 0 {
					r, g, b = blendOver(r, g, b, 0xF8, 0xFA, 0xFC, fc)
				}
			}

			// Bottom bar track (#93C5FD @ 25%) + fill (#93C5FD @ 100%)
			if tc := bottomBar.coverage(px, py); tc > 0 {
				r, g, b = blendOver(r, g, b, 0x93, 0xC5, 0xFD, tc*0.25)
				if fc := math.Min(tc, bottomFill.coverage(px, py)); fc > 0 {
					r, g, b = blendOver(r, g, b, 0x93, 0xC5, 0xFD, fc)
				}
			}

			img.SetNRGBA(x, y, color.NRGBA{
				R: toByte(r),
				G: toByte(g),
				B: toByte(b),
				A: toByte(a * 255.0),
			})
		}
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir failed: %v\n", err)
		os.Exit(1)
	}
	f, err := os.Create(outPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create failed: %v\n", err)
		os.Exit(1)
	}
	defer f.Close()

	if err := png.Encode(f, img); err != nil {
		fmt.Fprintf(os.Stderr, "encode PNG failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s (%dx%d)\n", outPath, size, size)
}

type capsule struct {
	x, y, w, h float64
}

func (c capsule) coverage(px, py float64) float64 {
	r := c.h / 2.0
	ax := c.x + r
	bx := c.x + c.w - r
	cy := c.y + r
	cx := math.Max(ax, math.Min(px, bx))
	dist := math.Hypot(px-cx, py-cy) - r
	return clamp01(0.5 - dist)
}

func roundedRectSDF(px, py, x, y, w, h, r float64) float64 {
	cx := x + w/2.0
	cy := y + h/2.0
	dx := math.Abs(px-cx) - (w/2.0 - r)
	dy := math.Abs(py-cy) - (h/2.0 - r)
	ox := math.Max(dx, 0)
	oy := math.Max(dy, 0)
	return math.Hypot(ox, oy) + math.Min(math.Max(dx, dy), 0) - r
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*clamp01(t)
}

func blendOver(dstR, dstG, dstB, srcR, srcG, srcB, alpha float64) (float64, float64, float64) {
	inv := 1.0 - alpha
	return dstR*inv + srcR*alpha, dstG*inv + srcG*alpha, dstB*inv + srcB*alpha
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

func toByte(v float64) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(math.Round(v))
}
