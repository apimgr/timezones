package server

import (
	"embed"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
)

//go:embed template
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

var staticAssets fs.FS

var templates *template.Template

// initTemplates initializes HTML templates
func init() {
	var err error
	staticAssets, err = fs.Sub(staticFS, "static")
	if err != nil {
		panic("Failed to initialize static assets: " + err.Error())
	}
	templates, err = template.New("base").Funcs(template.FuncMap{
		"t":            func(string) string { return "" },
		"path":         func(_ string, target string) string { return target },
		"markdown":     func(string) template.HTML { return "" },
		"operatorHTML": func(string) template.HTML { return "" },
	}).ParseFS(templateFS,
		"template/layout/*.tmpl",
		"template/partial/*.tmpl",
		"template/partial/public/*.tmpl",
		"template/page/*.tmpl",
	)
	if err != nil {
		panic("Failed to parse templates: " + err.Error())
	}
}

// renderTemplate renders an HTML template
func renderTemplate(w http.ResponseWriter, tmpl string, data interface{}) error {
	lang := "en"
	if values, ok := data.(map[string]interface{}); ok {
		if requested, ok := values["Lang"].(string); ok && i18n.IsSupported(requested) {
			lang = requested
		}
		w.Header().Set("Cache-Control", "no-store")
		if stamp, ok := values["AssetStamp"].(string); ok && stamp != "" {
			w.Header().Set("ETag", `"`+stamp+`"`)
		}
		if publicOffline, ok := values["PublicOffline"].(bool); ok && publicOffline {
			w.Header().Set("X-Offline-Cache", "public")
			if variant, ok := values["OfflineVariant"].(string); ok && variant != "" {
				w.Header().Set("X-Offline-Variant", variant)
			}
			w.Header().Set("Vary", "Cookie, Accept-Language")
		}
	}
	renderer, err := templates.Clone()
	if err != nil {
		return err
	}
	renderer.Funcs(template.FuncMap{
		"t":        func(key string) string { return i18n.Translate(lang, key) },
		"path":     func(base, target string) string { return templatePath(base, target) },
		"markdown": renderMarkdown,
		"operatorHTML": func(name string) template.HTML {
			if values, ok := data.(map[string]interface{}); ok {
				if render, ok := values["OperatorHTML"].(func(string) template.HTML); ok {
					return render(name)
				}
			}
			return ""
		},
	})
	if tmpl == "base.html" {
		page := "error"
		if values, ok := data.(map[string]interface{}); ok {
			if requested, ok := values["Page"].(string); ok {
				page = templatePageName(requested)
			}
		}
		if _, err := renderer.New("content").Parse(`{{define "content"}}{{template "` + page + `" .}}{{end}}`); err != nil {
			return err
		}
		return renderer.ExecuteTemplate(w, "base", data)
	}
	return renderer.ExecuteTemplate(w, strings.TrimSuffix(tmpl, ".html"), data)
}

func templatePageName(page string) string {
	switch page {
	case "home":
		return "home"
	case "debug-components":
		return "debug-components"
	case "about", "help", "mcp-help", "privacy", "preferences", "preferences-sync", "tokens", "terms", "dpo", "health", "swagger", "graphql", "timezones", "stats", "current-time", "error":
		return page
	case "security", "security-policy", "security-thanks", "security-report", "contact", "contact-review", "contact-received", "security-review", "security-received":
		return page
	default:
		return "error"
	}
}

func templatePath(base, target string) string {
	parsed, err := url.Parse(target)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") {
		return target
	}
	prefix := normalizedBaseURL(base)
	if prefix != "" {
		parsed.Path = prefix + parsed.Path
	}
	return parsed.String()
}
