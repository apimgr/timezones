package server

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
	xhtml "golang.org/x/net/html"
)

var (
	cssClassPattern = regexp.MustCompile(`\.([a-zA-Z_][a-zA-Z0-9_-]*)`)
	htmlClassPattern = regexp.MustCompile(`class="([^"]+)"`)
	pageHookPattern = regexp.MustCompile(`^page-[a-z0-9-]+$`)
	idSelectorPattern = regexp.MustCompile(`#([A-Za-z_-][A-Za-z0-9_-]*)`)
	classSpecificityPattern = regexp.MustCompile(`\.[A-Za-z_][A-Za-z0-9_-]*|\[[^]]+\]|:[A-Za-z_-][A-Za-z0-9_-]*`)
	zeroSpecificityPattern = regexp.MustCompile(`(?i):where\([^)]*\)`)
	functionalPseudoPattern = regexp.MustCompile(`(?i):(?:not|has|is)\(`)
	elementSpecificityPattern = regexp.MustCompile(`(?:^|[\s>+~])(?:[a-z][a-z0-9-]*)`)
	foreignElementSubjectPattern = regexp.MustCompile(`\.([A-Za-z_][A-Za-z0-9_-]*)\s+(?:[^,{]*\s)?([a-z][a-z0-9-]*)\b`)
	aiFluidHeroSize = "font-size: clamp(var(--font-size-2xl), 6vw, var(--font-size-4xl));"
	templateActionPattern = regexp.MustCompile(`(?s){{.*?}}`)
	forbiddenSizingPattern = regexp.MustCompile(`(?i)\b(?:inline-size|block-size|min-inline-size|max-inline-size|min-block-size|max-block-size)\s*:`)
	directionPhysicalPattern = regexp.MustCompile(`(?i)\b(?:margin|padding|inset|border)-(?:left|right|top|bottom)\s*:|\b(?:top|right|bottom|left)\s*:|\b(?:text-align|float|clear)\s*:\s*(?:left|right)\b`)
	tokenValuePattern = regexp.MustCompile(`(?i)(?:#(?:[0-9a-f]{3,8})\b|\b(?:font-size|margin(?:-[a-z-]+)?|padding(?:-[a-z-]+)?|gap|border-radius)\s*:\s*[^;]*(?:-?\d*\.?\d+)(?:px|rem|em|vh|vw|%)\b)`)
	hookOnlyClasses = map[string]bool{"privacy-policy": true, "about-page": true, "tagline": true, "key-point": true}
	allowedCatalogClasses = classSet(`
	site-main container container-sm container-md container-lg stack stack-6 cluster grid section-card section-card--flush page-header page-title page-lead breadcrumb form-actions table-wrapper
	visually-hidden text-start text-center text-end text-muted text-mono no-print print-include nowrap break-anywhere truncate mt-0 mt-1 mt-2 mt-3 mt-4 mt-6 mt-8 mb-0 mb-1 mb-2 mb-3 mb-4 mb-6 mb-8 gap-1 gap-2 gap-3 gap-4 gap-6
	btn btn-primary btn-secondary btn-danger btn-ghost btn-icon btn--block btn-sm btn-lg btn-xl input input-sm input-lg form-group form-group-label form-group-help form-group-error form-group--error form-group--success toggle toggle-track toggle-thumb toggle-label toggle-help toggle-sm toggle-lg check check-box check-label tile tile-icon tile-label tile-sm tile-lg tile-xl
	search-form search-form-row search-form-input search-form--lead
	result-list result-item result-title result-meta result-desc result-actions result-list--grid pagination pagination-link pagination-info
	stats-grid stat stat-label stat-value tag-list tag tag-link tag-form tag-meta tag-remove tag--removable progress progress-sm progress-lg
	filter-bar filter-bar-field filter-bar-toggle panel panel-header panel-title panel-actions panel-toolbar panel-body panel-chevron panel--wide
	icon-sm icon-lg icon-xl icon-hero empty-state-lg empty-state-xl tile-sm tile-lg tile-xl check-box check-label
	modal-header nav-links nav-link
	badge badge-ok badge-warning badge-error badge-info badge-neutral badge-production badge-development badge-debug badge-sm badge-lg alert alert-title alert-info alert-success alert-warning alert-error toast-container toast toast-success toast-info toast-warning toast-error toast-icon toast-message toast-progress toast-close toast-removing modal modal-body modal-actions
	data-table data-table-sm table-wrapper nav-links nav-link nav-panel nav-toggle nav-overlay nav-checkbox nav-close site-header site-brand site-header-actions site-header-link site-footer footer-onion footer-i2p footer-links footer-application-branding footer-build hub-list hub-item hub-link hub-title hub-desc info-list info-label info-value empty-state empty-state-icon empty-state-title empty-state-message empty-state-lg empty-state-xl site-banner site-banner-icon site-banner-text site-banner-dismiss site-banner-close site-banner-info site-banner-warning site-banner-error site-banner-success icon icon--mirror icon-sm icon-lg icon-xl icon-hero
	banner-dock cookie-banner cookie-banner-content cookie-message cookie-buttons policy-link nav-collapsed menu dropdown dropdown-content status status-ok status-info status-warning status-error status-neutral status-banner status-text spinner auto-refresh code-block code-content code-block-multi code-header code-lang copy-btn is-copied copy-icon copy-text copy-value long-string onion-address i2p-address monospace-data ip-address uuid api-token hash stats-grid feature-list feature-enabled feature-disabled node-list node-item theme-toggle-form theme-button skip-link

	theme-dark theme-light theme-auto page-home privacy-policy g-recaptcha h-captcha

`) 
	dynamicCatalogClasses = classSet(`
	theme-dark theme-light theme-auto nav-collapsed site-banner site-banner-info site-banner-text toast toast-success toast-info toast-warning toast-error toast-icon toast-message toast-close toast-progress is-copied feature-enabled feature-disabled status-ok status-warning status-error badge-production badge-development badge-debug badge-neutral badge-warning badge-error
	`)
)

func classSet(names string) map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	return set
}

func splitSelectorList(selector []byte) [][]byte {
	parts := [][]byte{}
	start, parentheses, brackets := 0, 0, 0
	var quote byte
	for index, current := range selector {
		if quote != 0 {
			if current == quote && (index == 0 || selector[index-1] != '\\') {
				quote = 0
			}
			continue
		}
		switch current {
		case '\'', '"':
			quote = current
		case '(':
			parentheses++
		case ')':
			parentheses--
		case '[':
			brackets++
		case ']':
			brackets--
		case ',':
			if parentheses == 0 && brackets == 0 {
				parts = append(parts, bytes.TrimSpace(selector[start:index]))
				start = index + 1
			}
		}
	}
	parts = append(parts, bytes.TrimSpace(selector[start:]))
	return parts
}

func componentClassSpecificity(selector []byte) int {
	normalized := zeroSpecificityPattern.ReplaceAll(selector, nil)
	normalized = functionalPseudoPattern.ReplaceAll(normalized, []byte("("))
	return len(classSpecificityPattern.FindAll(normalized, -1))
}

func TestProjectCSSAndTemplateClassConformance(t *testing.T) {
	styled := map[string]bool{}
	rendered := map[string]bool{}
	cssFiles := []string{"static/css/common.css", "static/css/components.css", "static/css/public.css"}
	for _, name := range cssFiles {
		data, err := fs.ReadFile(staticAssets, strings.TrimPrefix(name, "static/"))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		parser := css.NewParser(parse.NewInput(bytes.NewReader(data)), false)
		for {
			grammar, _, _ := parser.Next()
			if grammar == css.ErrorGrammar {
				if err := parser.Err(); err != nil && !errors.Is(err, io.EOF) && !strings.Contains(strings.ToLower(err.Error()), "eof") {
					t.Errorf("%s: invalid CSS: %v", name, err)
				}
				break
			}
			if grammar == css.BeginRulesetGrammar {
				selector := make([]byte, 0)
				for _, token := range parser.Values() {
					selector = append(selector, token.Data...)
				}
				if idSelectorPattern.Match(selector) {
					t.Errorf("%s: ID selector is forbidden: %s", name, selector)
				}
				if name == "static/css/components.css" {
					for _, part := range splitSelectorList(selector) {
						if componentClassSpecificity(part) > 4 || len(elementSpecificityPattern.FindAll(part, -1)) > 1 {
							t.Errorf("%s: component selector exceeds specificity (0,4,1): %s", name, part)
						}
					}
				}
				if name == "static/css/components.css" {
					for _, match := range foreignElementSubjectPattern.FindAllSubmatch(selector, -1) {
						owner := string(match[1])
						subject := string(match[2])
						allowed := map[string]map[string]bool{
							"info-list": {"dt": true, "dd": true},
							"data-table": {"th": true, "td": true},
							"code-block": {"pre": true, "code": true},
							"graphql-explorer": {"pre": true, "code": true, "input": true},
							"form-group": {"input": true, "label": true, "select": true, "textarea": true},
						}
						if !allowed[owner][subject] {
							t.Errorf("%s: component selector targets bare %s under foreign or generic .%s: %s", name, subject, owner, selector)
						}
					}
				}
			}
		}
		text := string(data)
		trimmed := strings.TrimSpace(text)
		validLayers := false
		switch name {
		case "static/css/common.css":
			validLayers = strings.HasPrefix(trimmed, "@layer reset, tokens, base, components, pages, utilities;") && strings.Contains(text, "@layer reset {") && strings.Contains(text, "@layer base {") && strings.Contains(text, "@layer tokens {") && strings.Contains(text, "@layer utilities {")
		case "static/css/components.css":
			validLayers = strings.HasPrefix(trimmed, "@layer components {") && strings.HasSuffix(trimmed, "}")
		case "static/css/public.css":
			validLayers = strings.HasPrefix(trimmed, "@layer pages {") && strings.HasSuffix(trimmed, "}")
		}
		if !validLayers {
			t.Errorf("%s: stylesheet is not contained by its required cascade layer", name)
		}
		if strings.Contains(text, "!important") {
			t.Errorf("%s: !important is forbidden outside print and reduced-motion rules", name)
		}
		if forbiddenSizingPattern.MatchString(text) {
			t.Errorf("%s: sizing must use width and height properties", name)
		}
		if directionPhysicalPattern.MatchString(text) {
			t.Errorf("%s: direction-dependent properties must use logical sides", name)
		}
		if name != "static/css/common.css" && tokenValuePattern.MatchString(strings.ReplaceAll(text, aiFluidHeroSize, "")) {
			t.Errorf("%s: design token values must be declared in common.css", name)
		}
		for _, match := range cssClassPattern.FindAllStringSubmatch(text, -1) {
			styled[match[1]] = true
			if !allowedCatalogClasses[match[1]] && !pageHookPattern.MatchString(match[1]) && !hookOnlyClasses[match[1]] {
				t.Errorf("%s: CSS class %q is not in the AI catalog, project components, or page hooks", name, match[1])
			}
		}
	}

	err := fs.WalkDir(templateFS, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(name, ".tmpl") {
			return walkErr
		}
		data, err := fs.ReadFile(templateFS, name)
		if err != nil {
			return err
		}
		markup := templateActionPattern.ReplaceAllString(string(data), " ")
		if _, err := xhtml.Parse(strings.NewReader(markup)); err != nil {
			t.Errorf("%s: invalid HTML template markup: %v", name, err)
		}
		for _, match := range htmlClassPattern.FindAllStringSubmatch(markup, -1) {
			classes := strings.Fields(match[1])
			styledPeer := false
			for _, className := range classes {
				if styled[className] {
					styledPeer = true
				}
			}
			for _, className := range classes {
				if strings.Contains(className, "{{") || strings.Contains(className, "}}") || strings.HasPrefix(className, ".") || strings.HasSuffix(className, "-") || className == "eq" || className == "if" || className == "disabled" || className == "enabled" || className == "ok" || className == "error" || className == "warning" {
					continue
				}
				if !allowedCatalogClasses[className] && !pageHookPattern.MatchString(className) && !hookOnlyClasses[className] {
					t.Errorf("%s: markup class %q is not in the AI catalog, project components, or page hooks", name, className)
				}
				rendered[className] = true
				if pageHookPattern.MatchString(className) || hookOnlyClasses[className] {
					if !styledPeer {
						t.Errorf("%s: hook-only class %q lacks a styled catalog class on the same element", name, className)
					}
					continue
				}
				if !styled[className] {
					t.Errorf("%s: class %q has no project stylesheet rule", name, className)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for className := range styled {
		if pageHookPattern.MatchString(className) && !rendered[className] {
			t.Errorf("page placement selector .%s has no rendered template target", className)
		} else if !rendered[className] && !dynamicCatalogClasses[className] {
			t.Errorf("CSS selector .%s has no target in any rendered page or documented runtime state", className)
		}
	}
}
