package web

import (
	"math"
	"regexp"
	"strconv"
	"testing"
)

// colorToken matches a color token of app.css, with its light and dark
// values.
var colorToken = regexp.MustCompile(`--color-([a-z-]+): light-dark\(#([0-9a-f]{6}), #([0-9a-f]{6})\);`)

// srgb is a color's red, green and blue, each from 0 to 255.
type srgb [3]float64

func parseColor(t *testing.T, hex string) srgb {
	t.Helper()
	var c srgb
	for i := range c {
		v, err := strconv.ParseUint(hex[2*i:2*i+2], 16, 8)
		if err != nil {
			t.Fatalf("color #%s: %v", hex, err)
		}
		c[i] = float64(v)
	}
	return c
}

// luminance is c's relative luminance, as WCAG 2 defines it.
func luminance(c srgb) float64 {
	var l [3]float64
	for i, v := range c {
		v /= 255
		if v <= 0.04045 {
			l[i] = v / 12.92
		} else {
			l[i] = math.Pow((v+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*l[0] + 0.7152*l[1] + 0.0722*l[2]
}

// contrastRatio is the contrast ratio of a and b, as WCAG 2 defines it.
func contrastRatio(a, b srgb) float64 {
	la, lb := luminance(a), luminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

// over is c at the opacity alpha over bg, rounded as browsers composite it.
func over(c, bg srgb, alpha float64) srgb {
	var m srgb
	for i := range m {
		m[i] = math.Round(alpha*c[i] + (1-alpha)*bg[i])
	}
	return m
}

// TestContrast checks, in both themes, the contrast that docs/GUIDE.md
// promises: 4.5:1 for text, and 3:1 for what shows a component or its state,
// such as a field's border or an icon (WCAG 2.2, 1.4.3 and 1.4.11, level AA).
func TestContrast(t *testing.T) {
	values := map[string][2]string{}
	for _, m := range colorToken.FindAllStringSubmatch(appCSS, -1) {
		values[m[1]] = [2]string{m[2], m[3]}
	}
	const text, nonText = 4.5, 3.0
	for i, theme := range []string{"light", "dark"} {
		color := func(name string) srgb {
			t.Helper()
			if name == "white" {
				return srgb{255, 255, 255}
			}
			v, ok := values[name]
			if !ok {
				t.Fatalf("app.css has no color token %s in light-dark(#rrggbb, #rrggbb)", name)
			}
			return parseColor(t, v[i])
		}
		check := func(use, fg string, fgColor srgb, bg string, bgColor srgb, minimum float64) {
			t.Helper()
			if r := contrastRatio(fgColor, bgColor); r < minimum {
				t.Errorf("%s theme: %s, %s on %s, has a contrast of %.2f:1, want at least %.1f:1", theme, use, fg, bg, r, minimum)
			}
		}
		pair := func(use, fg, bg string, minimum float64) {
			t.Helper()
			check(use, fg, color(fg), bg, color(bg), minimum)
		}

		for _, fg := range []string{"fg", "muted", "accent", "danger", "warning", "success", "info"} {
			for _, bg := range []string{"page", "surface", "field", "hover"} {
				pair("text", fg, bg, text)
			}
		}
		pair("tags and table headers", "fg", "line", text)
		pair("a primary button's label", "white", "button", text)
		pair("a secondary button's label", "white", "button-secondary", text)
		pair("a switch's selected item, and a checked checkbox's checkmark", "page", "fg", text)
		pair("a danger ghost button on hover", "page", "danger", text)
		pair("a field's bottom border", "line-strong", "field", nonText)
		pair("a field's bottom border", "line-strong", "surface", nonText)

		// A usage bar's fill, by its level, shows against its track and the
		// panel around it, and the CPU chart's line against its field.
		for _, fill := range []string{"accent", "warning", "danger"} {
			for _, bg := range []string{"line", "surface", "page"} {
				pair("a usage bar's fill", fill, bg, nonText)
			}
		}
		pair("the CPU chart's line", "accent", "field", nonText)

		// A notice's background is its color at 10% over a page or a panel.
		for _, kind := range []string{"danger", "warning", "success", "info"} {
			for _, bg := range []string{"page", "surface"} {
				tint := over(color(kind), color(bg), 0.1)
				name := kind + "/10 over " + bg
				check("a notice's text", "fg", color("fg"), name, tint, text)
				check("a notice's icon", kind, color(kind), name, tint, nonText)
			}
		}
	}
}
