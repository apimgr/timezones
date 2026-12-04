package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strings"

	"github.com/apimgr/timezones/src/common/theme"
)

var accentColorPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (s *Server) runtimeCSS() (string, string) {
	values := s.currentConfig().Values
	toastDuration := configIntAt(values, "server", "notifications", "webui", "duration")
	warningDuration := configIntAt(values, "server", "notifications", "webui", "warning_duration")
	if toastDuration < 0 {
		toastDuration = 3
	}
	if warningDuration < 0 {
		warningDuration = 5
	}
	var css strings.Builder
	fmt.Fprintf(&css, "@layer tokens { :root { --toast-duration: %ds; --toast-duration-warning: %ds; }", toastDuration, warningDuration)
	accent := configStringAt(values, "web", "ui", "accent")
	if accentColorPattern.MatchString(accent) {
		for _, theme := range []struct{ selector, bg string }{{":root", "#282a36"}, {"html.theme-light", "#ffffff"}} {
			color := contrastAccent(accent, theme.bg)
			writeAccentRules(&css, theme.selector, color, theme.bg == "#ffffff")
		}
		darkAccent := contrastAccent(accent, "#282a36")
		lightAccent := contrastAccent(accent, "#ffffff")
		css.WriteString(" @media (prefers-color-scheme: dark) {")
		writeAccentRules(&css, "html.theme-auto", darkAccent, false)
		css.WriteString(" } @media (prefers-color-scheme: light) {")
		writeAccentRules(&css, "html.theme-auto", lightAccent, true)
		css.WriteString(" }")
	}
	css.WriteString(" }")
	body := css.String()
	digest := sha256.Sum256([]byte(body))
	return body, hex.EncodeToString(digest[:8])
}

func writeAccentRules(css *strings.Builder, selector, color string, light bool) {
	alpha := "15%"
	if light {
		alpha = "12%"
	}
	fmt.Fprintf(css, " %s { --color-primary: %s; --color-primary-bg: color-mix(in srgb, %s %s, transparent); }", selector, color, color, alpha)
}

func (s *Server) handleRuntimeCSS(w http.ResponseWriter, r *http.Request) {
	body, stamp := s.runtimeCSS()
	etag := `"` + stamp + `"`
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if ifNoneMatch(r.Header, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write([]byte(body))
}

func (s *Server) generatedThemeCSS(name string) (string, string) {
	var css strings.Builder
	write := func(selector string, palette theme.ThemePalette) {
		if name == "swagger-theme.css" {
			fmt.Fprintf(&css, "%s { --swagger-background: %s; --swagger-surface: %s; --swagger-surface-alt: %s; --swagger-text: %s; --swagger-muted: %s; --swagger-border: %s; --swagger-primary: %s; --swagger-success: %s; --swagger-warning: %s; --swagger-error: %s; --swagger-info: %s; }\n", selector, palette.Background, palette.Surface, palette.SurfaceAlt, palette.Foreground, palette.Muted, palette.Border, palette.Primary, palette.Success, palette.Warning, palette.Error, palette.Info)
			return
		}
		fmt.Fprintf(&css, "%s { --graphql-background: %s; --graphql-surface: %s; --graphql-text: %s; --graphql-muted: %s; --graphql-border: %s; --graphql-primary: %s; }\n", selector, palette.Background, palette.Surface, palette.Foreground, palette.Muted, palette.Border, palette.Primary)
	}
	write("html.theme-dark", theme.ThemePaletteDark)
	write("html.theme-light", theme.ThemePaletteLight)
	css.WriteString("@media (prefers-color-scheme: dark) {\n")
	write("html.theme-auto", theme.ThemePaletteDark)
	css.WriteString("}\n@media (prefers-color-scheme: light) {\n")
	write("html.theme-auto", theme.ThemePaletteLight)
	css.WriteString("}\n")
	if name == "swagger-theme.css" {
		css.WriteString(`.swagger-ui { background: var(--swagger-background); color: var(--swagger-text); font-family: inherit; }
.swagger-ui .topbar { background: var(--swagger-surface-alt); }
.swagger-ui .info, .swagger-ui .scheme-container, .swagger-ui .opblock-tag, .swagger-ui .opblock .opblock-section-header, .swagger-ui section.models { background: var(--swagger-surface); }
.swagger-ui .info .title, .swagger-ui .opblock-tag, .swagger-ui .opblock .opblock-summary-description, .swagger-ui label, .swagger-ui .parameter__name, .swagger-ui .parameter__type { color: var(--swagger-text); }
.swagger-ui .opblock .opblock-section-header { border-color: var(--swagger-border); }
.swagger-ui .opblock-summary-method { background: var(--swagger-info); color: var(--swagger-background); }
.swagger-ui .opblock-post .opblock-summary-method { background: var(--swagger-success); }
.swagger-ui .opblock-put .opblock-summary-method { background: var(--swagger-warning); }
.swagger-ui .opblock-delete .opblock-summary-method { background: var(--swagger-error); }
.swagger-ui a { color: var(--swagger-primary); }
`)
	} else {
		css.WriteString(`[data-js-graphql] { color: var(--graphql-text); }
[data-js-graphql] pre, [data-js-graphql] textarea { border-color: var(--graphql-border); background: var(--graphql-surface); color: var(--graphql-text); }
[data-js-graphql] button { border-color: var(--graphql-border); background: var(--graphql-surface); color: var(--graphql-primary); }
`)
	}
	body := css.String()
	digest := sha256.Sum256([]byte(name + "\x00" + body))
	return body, hex.EncodeToString(digest[:8])
}

func (s *Server) handleGeneratedThemeCSS(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/static/css/")
	if name != "swagger-theme.css" && name != "graphql-theme.css" {
		http.NotFound(w, r)
		return
	}
	body, stamp := s.generatedThemeCSS(name)
	etag := `"` + stamp + `"`
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if ifNoneMatch(r.Header, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write([]byte(body))
}

func contrastAccent(value, background string) string {
	r, g, b := parseRGB(value)
	br, bg, bb := parseRGB(background)
	h, s, l := rgbToHSL(r, g, b)
	if contrastRatio(r, g, b, br, bg, bb) >= 4.5 {
		return value
	}
	step := 1.0
	if background == "#ffffff" {
		step = -1
	}
	for lightness := l + step/100; lightness >= 0 && lightness <= 1; lightness += step / 100 {
		cr, cg, cb := hslToRGB(h, s, lightness)
		if contrastRatio(float64(cr), float64(cg), float64(cb), br, bg, bb) >= 4.5 {
			return fmt.Sprintf("#%02x%02x%02x", cr, cg, cb)
		}
	}
	return value
}

func parseRGB(value string) (float64, float64, float64) {
	var r, g, b uint8
	_, _ = fmt.Sscanf(value, "#%02x%02x%02x", &r, &g, &b)
	return float64(r) / 255, float64(g) / 255, float64(b) / 255
}

func rgbToHSL(r, g, b float64) (float64, float64, float64) {
	maxValue, minValue := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	h, l := 0.0, (maxValue+minValue)/2
	if maxValue == minValue {
		return h, 0, l
	}
	delta := maxValue - minValue
	s := delta / (1 - math.Abs(2*l-1))
	switch maxValue {
	case r:
		h = math.Mod((g-b)/delta, 6)
	case g:
		h = (b-r)/delta + 2
	default:
		h = (r-g)/delta + 4
	}
	return h * 60, s, l
}

func hslToRGB(h, s, l float64) (uint8, uint8, uint8) {
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := l - c/2
	var r, g, b float64
	switch {
	case h < 60:
		r, g = c, x
	case h < 120:
		r, g = x, c
	case h < 180:
		g, b = c, x
	case h < 240:
		g, b = x, c
	case h < 300:
		r, b = x, c
	default:
		r, b = c, x
	}
	return uint8(math.Round((r + m) * 255)), uint8(math.Round((g + m) * 255)), uint8(math.Round((b + m) * 255))
}

func contrastRatio(r, g, b, br, bg, bb float64) float64 {
	linear := func(value float64) float64 {
		if value <= 0.04045 {
			return value / 12.92
		}
		return math.Pow((value+0.055)/1.055, 2.4)
	}
	luminance := func(red, green, blue float64) float64 {
		return 0.2126*linear(red) + 0.7152*linear(green) + 0.0722*linear(blue)
	}
	first, second := luminance(r, g, b), luminance(br, bg, bb)
	if first < second {
		first, second = second, first
	}
	return (first + 0.05) / (second + 0.05)
}
