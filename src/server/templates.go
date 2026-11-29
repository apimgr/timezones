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

//go:embed templates/*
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
	templates, err = template.New("base.html").Funcs(template.FuncMap{
		"t":            func(string) string { return "" },
		"path":         func(_ string, target string) string { return target },
		"markdown":     func(string) template.HTML { return "" },
		"operatorHTML": func(string) template.HTML { return "" },
	}).ParseFS(templateFS, "templates/*.html")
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
		return renderer.ExecuteTemplate(w, "base.html", data)
	}
	return renderer.ExecuteTemplate(w, strings.TrimSuffix(tmpl, ".html"), data)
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
