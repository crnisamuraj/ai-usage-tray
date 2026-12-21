package icon

import (
	"testing"

	"github.com/crnisamuraj/ai-usage-tray/internal/provider"
)

func pixelAt(pm Pixmap, x, y int) (a, r, g, b byte) {
	idx := (y*int(pm.Width) + x) * 4
	return pm.Data[idx], pm.Data[idx+1], pm.Data[idx+2], pm.Data[idx+3]
}

func TestRenderAllSizesAndByteLengths(t *testing.T) {
	limits := []provider.UsageLimit{
		{Label: "Session", Used: 40, Total: 100},
		{Label: "Weekly", Used: 70, Total: 100},
	}
	pixmaps := Render(limits, ThemeDarkPanel)
	if len(pixmaps) != len(Sizes) {
		t.Fatalf("got %d pixmaps, want %d", len(pixmaps), len(Sizes))
	}
	for i, sz := range Sizes {
		pm := pixmaps[i]
		if int(pm.Width) != sz || int(pm.Height) != sz {
			t.Fatalf("pixmap[%d] dims = %dx%d, want %dx%d", i, pm.Width, pm.Height, sz, sz)
		}
		if len(pm.Data) != sz*sz*4 {
			t.Fatalf("pixmap[%d] len = %d, want %d", i, len(pm.Data), sz*sz*4)
		}
	}
}

func TestARGBOrderAndThemes(t *testing.T) {
	limits := []provider.UsageLimit{
		{Label: "Session", Used: 50, Total: 100},
		{Label: "Weekly", Used: 0, Total: 100},
	}

	// Dark panel -> white foreground (#FFFFFF)
	dark := RenderSize(22, limits, ThemeDarkPanel)
	// Corner pixel must be fully transparent.
	if a, r, g, b := pixelAt(dark, 0, 0); a != 0 || r != 0 || g != 0 || b != 0 {
		t.Fatalf("dark corner = (%d,%d,%d,%d), want (0,0,0,0)", a, r, g, b)
	}
	// Top bar left interior (filled): opaque white.
	if a, r, g, b := pixelAt(dark, 6, 8); a != 255 || r != 255 || g != 255 || b != 255 {
		t.Fatalf("dark filled pixel = (%d,%d,%d,%d), want (255,255,255,255)", a, r, g, b)
	}
	// Top bar right interior (track only): ~30% alpha white.
	if a, r, g, b := pixelAt(dark, 16, 8); a < 70 || a > 85 || r != 255 || g != 255 || b != 255 {
		t.Fatalf("dark track pixel = (%d,%d,%d,%d), want alpha~77 white", a, r, g, b)
	}

	// Light panel -> dark foreground (#1E1E1E)
	light := RenderSize(22, limits, ThemeLightPanel)
	if a, r, g, b := pixelAt(light, 6, 8); a != 255 || r != 0x1E || g != 0x1E || b != 0x1E {
		t.Fatalf("light filled pixel = (%d,%d,%d,%d), want (255,30,30,30)", a, r, g, b)
	}
}

func TestPlaceholderAndClamping(t *testing.T) {
	placeholder := RenderSize(22, nil, ThemeDarkPanel)
	// Both top bar (y=8) and bottom bar (y=14) should show track alpha (~77), never opaque.
	if a, _, _, _ := pixelAt(placeholder, 10, 8); a < 70 || a > 85 {
		t.Fatalf("placeholder top track alpha = %d, want ~77", a)
	}
	if a, _, _, _ := pixelAt(placeholder, 10, 14); a < 70 || a > 85 {
		t.Fatalf("placeholder bottom track alpha = %d, want ~77", a)
	}

	// Clamping > 100 and < 0.
	clamped := RenderSize(22, []provider.UsageLimit{
		{Used: 250, Total: 100},
		{Used: -50, Total: 100},
	}, ThemeDarkPanel)
	if a, _, _, _ := pixelAt(clamped, 16, 8); a != 255 {
		t.Fatalf("clamped 250%% top bar right alpha = %d, want 255", a)
	}
	if a, _, _, _ := pixelAt(clamped, 6, 14); a < 70 || a > 85 {
		t.Fatalf("clamped -50%% bottom bar left alpha = %d, want ~77", a)
	}

	// Single limit renders top bar only; bottom bar area remains empty.
	single := RenderSize(22, []provider.UsageLimit{
		{Used: 50, Total: 100},
	}, ThemeDarkPanel)
	if a, _, _, _ := pixelAt(single, 10, 14); a != 0 {
		t.Fatalf("single-limit bottom bar pixel alpha = %d, want 0", a)
	}
}

func TestRenderKeyDeduplication(t *testing.T) {
	k1 := RenderKey([]provider.UsageLimit{{Used: 12.2, Total: 100}}, ThemeDarkPanel)
	k2 := RenderKey([]provider.UsageLimit{{Used: 12.4, Total: 100}}, ThemeDarkPanel)
	k3 := RenderKey([]provider.UsageLimit{{Used: 12.6, Total: 100}}, ThemeDarkPanel)
	k4 := RenderKey([]provider.UsageLimit{{Used: 12.2, Total: 100}}, ThemeLightPanel)

	if k1 != k2 {
		t.Fatalf("expected same key for rounded 12%%: %q vs %q", k1, k2)
	}
	if k1 == k3 {
		t.Fatalf("expected different key for 12%% vs 13%%")
	}
	if k1 == k4 {
		t.Fatalf("expected different key across themes")
	}

	k0 := RenderKey(nil, ThemeDarkPanel)
	kTwo := RenderKey([]provider.UsageLimit{
		{Used: 10, Total: 100},
		{Used: 80, Total: 100},
	}, ThemeDarkPanel)
	if k0 == k1 || k1 == kTwo {
		t.Fatalf("expected distinct keys for 0/1/2 limits: %q, %q, %q", k0, k1, kTwo)
	}
}

func TestTinyFillAndZeroSize(t *testing.T) {
	// Zero/negative size returns empty pixmap cleanly.
	if pm := RenderSize(0, nil, ThemeDarkPanel); pm.Width != 0 || len(pm.Data) != 0 {
		t.Fatalf("RenderSize(0) = %+v, want empty", pm)
	}

	// 1% and 3% produce fillW < barHeight on 22px (exercises tiny-fill SDF branch).
	pm := RenderSize(22, []provider.UsageLimit{
		{Used: 1, Total: 100},
		{Used: 3, Total: 100},
	}, ThemeDarkPanel)
	if len(pm.Data) != 22*22*4 {
		t.Fatalf("unexpected byte length: %d", len(pm.Data))
	}
	// Right edge of top bar must remain track-only alpha (~77).
	if a, _, _, _ := pixelAt(pm, 18, 8); a < 70 || a > 85 {
		t.Fatalf("tiny fill leaked to right edge: alpha=%d", a)
	}
	// Left edge of top bar should be strictly darker/more opaque than empty track.
	if a, _, _, _ := pixelAt(pm, 2, 8); a == 0 {
		t.Fatalf("expected non-zero alpha on left edge of tiny fill")
	}
}
