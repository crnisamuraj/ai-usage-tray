package icon

import (
	"fmt"
	"math"

	"github.com/crnisamuraj/ai-usage-tray/internal/provider"
)

// Sizes exported in StatusNotifierItem IconPixmap for crisp fractional HiDPI scaling.
var Sizes = []int{22, 32, 48, 64}

// Theme selects foreground bar color based on the panel background.
type Theme int

const (
	// ThemeDarkPanel draws white bars for dark panels.
	ThemeDarkPanel Theme = iota
	// ThemeLightPanel draws charcoal bars (#1E1E1E) for light panels.
	ThemeLightPanel
)

// Pixmap matches D-Bus StatusNotifierItem's a(iiay) struct (big-endian ARGB32).
type Pixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

// RenderKey returns a deterministic deduplication key for rounded bar values and theme.
func RenderKey(limits []provider.UsageLimit, theme Theme) string {
	switch len(limits) {
	case 0:
		return fmt.Sprintf("t=%d;n=0", theme)
	case 1:
		return fmt.Sprintf("t=%d;n=1;a=%d", theme, int(math.Round(clamp01To100(limits[0].Percent()))))
	default:
		return fmt.Sprintf("t=%d;n=2;a=%d;b=%d",
			theme,
			int(math.Round(clamp01To100(limits[0].Percent()))),
			int(math.Round(clamp01To100(limits[1].Percent()))),
		)
	}
}

// Render produces ARGB32 big-endian pixmaps at all standard tray sizes (22, 32, 48, 64).
func Render(limits []provider.UsageLimit, theme Theme) []Pixmap {
	out := make([]Pixmap, len(Sizes))
	for i, sz := range Sizes {
		out[i] = RenderSize(sz, limits, theme)
	}
	return out
}

// RenderSize renders a single square ARGB32 big-endian pixmap of side length size.
func RenderSize(size int, limits []provider.UsageLimit, theme Theme) Pixmap {
	if size <= 0 {
		return Pixmap{}
	}
	data := make([]byte, size*size*4)

	var fgR, fgG, fgB byte = 0xFF, 0xFF, 0xFF
	if theme == ThemeLightPanel {
		fgR, fgG, fgB = 0x1E, 0x1E, 0x1E
	}

	s := float64(size) / 22.0
	left := 2.0 * s
	width := float64(size) - 4.0*s
	topBar := capsule{x: left, y: 6.0 * s, w: width, h: 5.0 * s}
	bottomBar := capsule{x: left, y: 13.0 * s, w: width, h: 3.0 * s}

	type barSpec struct {
		geom    capsule
		percent float64
	}
	var bars []barSpec
	switch len(limits) {
	case 0:
		// Placeholder: both empty tracks (0% fill).
		bars = []barSpec{
			{geom: topBar, percent: 0},
			{geom: bottomBar, percent: 0},
		}
	case 1:
		bars = []barSpec{
			{geom: topBar, percent: clamp01To100(limits[0].Percent())},
		}
	default:
		bars = []barSpec{
			{geom: topBar, percent: clamp01To100(limits[0].Percent())},
			{geom: bottomBar, percent: clamp01To100(limits[1].Percent())},
		}
	}

	const trackAlpha = 0.30
	for y := 0; y < size; y++ {
		py := float64(y) + 0.5
		rowOff := y * size * 4
		for x := 0; x < size; x++ {
			px := float64(x) + 0.5
			var alpha float64

			for _, b := range bars {
				trackCov := b.geom.coverage(px, py)
				if trackCov <= 0 {
					continue
				}
				a := trackCov * trackAlpha
				if b.percent > 0 {
					fillW := b.geom.w * (b.percent / 100.0)
					fillGeom := capsule{x: b.geom.x, y: b.geom.y, w: fillW, h: b.geom.h}
					// Clip fill cleanly against track capsule so tiny percents stay inside rounded ends.
					fillCov := fillGeom.coverage(px, py)
					if fillCov > trackCov {
						fillCov = trackCov
					}
					// Composite opaque fill over semi-transparent track.
					comp := fillCov + a*(1.0-fillCov)
					if comp > a {
						a = comp
					}
				}
				if a > alpha {
					alpha = a
				}
			}

			if alpha <= 0 {
				continue
			}
			if alpha > 1 {
				alpha = 1
			}
			idx := rowOff + x*4
			// StatusNotifierItem expects big-endian ARGB32: [A, R, G, B].
			data[idx] = byte(math.Round(alpha * 255.0))
			data[idx+1] = fgR
			data[idx+2] = fgG
			data[idx+3] = fgB
		}
	}

	return Pixmap{
		Width:  int32(size),
		Height: int32(size),
		Data:   data,
	}
}

type capsule struct {
	x, y, w, h float64
}

// coverage returns anti-aliased pixel coverage in [0, 1] for a horizontal pill shape.
func (c capsule) coverage(px, py float64) float64 {
	if c.w <= 0 || c.h <= 0 {
		return 0
	}
	r := c.h / 2.0
	var dist float64
	if c.w < c.h {
		// Tiny fill width: intersect left-edge rounded pill via axis-aligned clamp.
		cx := c.x + c.w/2.0
		cy := c.y + r
		dx := math.Abs(px-cx) - c.w/2.0
		dy := math.Abs(py-cy) - r
		ox := math.Max(dx, 0)
		oy := math.Max(dy, 0)
		dist = math.Hypot(ox, oy) + math.Min(math.Max(dx, dy), 0)
	} else {
		// Horizontal stadium (capsule) SDF.
		ax := c.x + r
		bx := c.x + c.w - r
		cy := c.y + r
		clampedX := math.Max(ax, math.Min(px, bx))
		dist = math.Hypot(px-clampedX, py-cy) - r
	}
	// 1px smooth anti-aliasing transition around SDF boundary dist == 0.
	cov := 0.5 - dist
	if cov <= 0 {
		return 0
	}
	if cov >= 1 {
		return 1
	}
	return cov
}

func clamp01To100(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}
