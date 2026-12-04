package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestRegisteredPageConformance(t *testing.T) {
	s := newTestServer(t)
	pageIDs := make(map[string]map[string]bool)
	pageRoots := make(map[string]*html.Node)
	paths := []string{
		"/", "/server/about", "/server/help", "/server/help/mcp", "/server/privacy",
		"/server/terms", "/server/dpo", "/server/security", "/server/security/policy",
		"/server/security/thanks", "/server/contact", "/server/preferences",
		"/server/preferences/tokens", "/server/docs/swagger", "/server/docs/graphql",
		"/server/healthz", "/this-page-does-not-exist",
		"/timezones", "/timezones/search?q=EST", "/timezones/random", "/timezones/offset/-5",
		"/timezones/abbr/EST", "/timezones/utc/America/New_York",
		"/timezones/value/Eastern%20Standard%20Time", "/timezones/current/America/New_York",
		"/stats", "/count",
	}
	for _, hub := range []string{"help", "preferences"} {
		for _, page := range s.registeredPages(hub, "en") {
			paths = append(paths, page.Path)
		}
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Accept", "text/html")
			res := httptest.NewRecorder()
			serveTestRequest(s, res, req)
			wantStatus := http.StatusOK
			if path == "/this-page-does-not-exist" {
				wantStatus = http.StatusNotFound
			}
			if res.Code != wantStatus {
				t.Fatalf("GET %s = %d, want %d", path, res.Code, wantStatus)
			}
			root, err := html.Parse(strings.NewReader(res.Body.String()))
			if err != nil {
				t.Fatalf("parse rendered page: %v", err)
			}
			assertPageConformance(t, root)
			assertSkipLinksFirst(t, root)
			assertHeaderConformance(t, root, path)
			assertBreadcrumbConformance(t, root, path)
			pageURL, err := url.Parse(path)
			if err != nil {
				t.Fatalf("parse test page path %q: %v", path, err)
			}
			pageIDs[pageURL.Path] = collectIDs(root)
			pageRoots[pageURL.Path] = root
		})
	}
	for pagePath, root := range pageRoots {
		assertInternalLinksResolve(t, s, pagePath, root, pageIDs)
	}
}

func assertPageConformance(t *testing.T, root *html.Node) {
	t.Helper()
	counts := map[string]int{}
	ids := map[string]bool{}
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode {
			counts[node.Data]++
			attrs := make(map[string]string, len(node.Attr))
			for _, attr := range node.Attr {
				key := strings.ToLower(attr.Key)
				attrs[key] = attr.Val
				if key == "id" {
					ids[attr.Val] = true
				}
				if key == "style" || strings.HasPrefix(key, "on") {
					t.Errorf("forbidden %s attribute on <%s>", key, node.Data)
				}
			}
			switch node.Data {
			case "style":
				t.Error("style element is forbidden")
			case "script":
				typeAttr := strings.ToLower(attrs["type"])
				if typeAttr != "application/ld+json" && strings.TrimSpace(directText(node)) != "" {
					t.Error("inline executable script body is forbidden")
				}
			case "img":
				if _, ok := attrs["alt"]; !ok {
					t.Error("image is missing alt attribute")
				}
			case "table":
				if !hasDescendant(node, "thead") || !hasAncestorClass(node, "table-wrapper") {
					t.Error("table must have a thead and be inside .table-wrapper")
				}
			case "form":
				if strings.EqualFold(attrs["method"], http.MethodPost) && !hasNamedInput(node, "csrf_token") {
					t.Error("POST form is missing csrf_token")
				}
			case "input", "select", "textarea":
				if attrs["type"] != "hidden" && !controlHasLabel(root, node, attrs) {
					t.Errorf("<%s> control is missing a label", node.Data)
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	if counts["main"] != 1 || counts["h1"] != 1 {
		t.Errorf("page has %d main elements and %d h1 elements; want exactly one each", counts["main"], counts["h1"])
	}
	if !ids["main-content"] {
		t.Error("page is missing the main-content skip-link target")
	}
}

func assertSkipLinksFirst(t *testing.T, root *html.Node) {
	t.Helper()
	var focusable []*html.Node
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && isFocusable(node) {
			focusable = append(focusable, node)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	body := findElement(root, "body")
	if body == nil {
		t.Fatal("document is missing body")
	}
	walk(body)
	want := []string{"#main-content", "#main-nav"}
	if len(focusable) < len(want) {
		t.Fatalf("found %d focusable elements; want the two skip links first", len(focusable))
	}
	for index, target := range want {
		if focusable[index].Data != "a" || attributeValue(focusable[index], "href") != target || !hasClass(focusable[index], "skip-link") {
			t.Errorf("focusable element %d = <%s href=%q class=%q>; want the %s skip link", index+1, focusable[index].Data, attributeValue(focusable[index], "href"), attributeValue(focusable[index], "class"), target)
		}
	}
}

func assertHeaderConformance(t *testing.T, root *html.Node, pagePath string) {
	t.Helper()
	header := findElement(root, "header")
	if header == nil {
		t.Fatal("page is missing its shared header")
	}
	if !hasClass(header, "site-header") {
		t.Errorf("header classes = %q; want site-header", attributeValue(header, "class"))
	}
	children := elementChildren(header)
	wantTags := []string{"a", "nav", "label", "div"}
	wantClasses := []string{"site-brand", "nav-links", "nav-toggle", "site-header-actions"}
	if len(children) != len(wantTags) {
		t.Fatalf("header has %d top-level elements; want exactly %d", len(children), len(wantTags))
	}
	for index, child := range children {
		if child.Data != wantTags[index] || !hasClass(child, wantClasses[index]) {
			t.Errorf("header element %d is <%s class=%q>; want <%s class=%s>", index+1, child.Data, attributeValue(child, "class"), wantTags[index], wantClasses[index])
		}
	}
	for _, link := range descendants(children[1], "a") {
		ariaCurrent := attributeValue(link, "aria-current")
		if !hasClass(link, "nav-link") || hasClass(link, "active") || ariaCurrent != "" && ariaCurrent != "page" {
			t.Errorf("header navigation link %q must use .nav-link and aria-current without an .active class", attributeValue(link, "href"))
		}
	}
	if len(children) < 4 {
		return
	}
	actions := elementChildren(children[3])
	if len(actions) > 0 && (attributeValue(actions[0], "aria-label") == "" || strings.TrimSpace(directText(actions[0])) != "") {
		t.Error("preferences header link must be icon-only and have an accessible label")
	}
	if pagePath == "/server/healthz" || pagePath == "/server/preferences" {
		if len(actions) != 1 || actions[0].Data != "a" || !hasClass(actions[0], "site-header-link") {
			t.Errorf("%s header actions must contain only the preferences link", pagePath)
		}
		return
	}
	if len(actions) != 2 || actions[0].Data != "a" || !hasClass(actions[0], "site-header-link") || actions[1].Data != "form" || !hasClass(actions[1], "theme-toggle-form") || !strings.EqualFold(attributeValue(actions[1], "method"), http.MethodPost) {
		t.Errorf("header actions must contain the preferences link followed by the POST theme-toggle form")
	}
}

func assertBreadcrumbConformance(t *testing.T, root *html.Node, pagePath string) {
	t.Helper()
	var breadcrumbs []*html.Node
	_ = visitNodes(root, func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "nav" && hasClass(node, "breadcrumb") {
			breadcrumbs = append(breadcrumbs, node)
		}
	})
	hub := ""
	if strings.HasPrefix(pagePath, "/server/preferences/") {
		hub = "/server/preferences"
	} else if strings.HasPrefix(pagePath, "/server/help/") {
		hub = "/server/help"
	}
	if hub == "" {
		if len(breadcrumbs) != 0 {
			t.Errorf("page %s has %d breadcrumb navigations; want none", pagePath, len(breadcrumbs))
		}
		return
	}
	if len(breadcrumbs) != 1 {
		t.Fatalf("sub-page %s has %d breadcrumb navigations; want exactly one", pagePath, len(breadcrumbs))
	}
	links := descendants(breadcrumbs[0], "a")
	if len(links) != 1 || attributeValue(links[0], "href") != hub {
		t.Errorf("sub-page %s breadcrumb must contain exactly one link to %s", pagePath, hub)
	}
}

func assertInternalLinksResolve(t *testing.T, s *Server, pagePath string, root *html.Node, pageIDs map[string]map[string]bool) {
	t.Helper()
	_ = visitNodes(root, func(node *html.Node) {
		if node.Type != html.ElementNode || node.Data != "a" {
			return
		}
		href := strings.TrimSpace(attributeValue(node, "href"))
		if href == "" {
			t.Errorf("page %s has an anchor without href", pagePath)
			return
		}
		parsed, err := url.Parse(href)
		if err != nil {
			t.Errorf("page %s has invalid link %q: %v", pagePath, href, err)
			return
		}
		if parsed.IsAbs() || parsed.Host != "" || parsed.Scheme != "" {
			return
		}
		target := parsed.Path
		if target == "" {
			target = pagePath
		} else if !strings.HasPrefix(target, "/") {
			target = path.Join(path.Dir(pagePath), target)
		}
		target = path.Clean("/" + strings.TrimPrefix(target, "/"))
		basePath := normalizedBaseURL(s.config.Server.BaseURL)
		if basePath != "" && basePath != "/" && (target == basePath || strings.HasPrefix(target, basePath+"/")) {
			target = strings.TrimPrefix(target, basePath)
			if target == "" {
				target = "/"
			}
		}
		if strings.HasSuffix(target, "/") && target != "/" {
			target = strings.TrimSuffix(target, "/")
		}
		if target == pagePath {
			if fragment := parsed.Fragment; fragment != "" {
				if ids, ok := pageIDs[target]; ok && !ids[fragment] {
					t.Errorf("page %s links to missing fragment %s#%s", pagePath, target, fragment)
				}
			}
			return
		}
		if !s.matchesRoute(http.MethodGet, target) {
			t.Errorf("page %s links to unregistered internal path %q", pagePath, target)
			return
		}
		if fragment := parsed.Fragment; fragment != "" {
			if ids, ok := pageIDs[target]; ok && !ids[fragment] {
				t.Errorf("page %s links to missing fragment %s#%s", pagePath, target, fragment)
			}
		}
	})
}

func collectIDs(root *html.Node) map[string]bool {
	ids := make(map[string]bool)
	_ = visitNodes(root, func(node *html.Node) {
		if node.Type == html.ElementNode {
			if id := attributeValue(node, "id"); id != "" {
				ids[id] = true
			}
		}
	})
	return ids
}

func isFocusable(node *html.Node) bool {
	if hasAttribute(node, "hidden") || strings.EqualFold(attributeValue(node, "aria-hidden"), "true") || hasAttribute(node, "disabled") {
		return false
	}
	if tabindex := attributeValue(node, "tabindex"); tabindex != "" {
		value, err := strconv.Atoi(tabindex)
		return err == nil && value >= 0
	}
	switch node.Data {
	case "a", "area":
		return attributeValue(node, "href") != ""
	case "button", "select", "textarea", "iframe", "object", "embed", "summary":
		return true
	case "input":
		return !strings.EqualFold(attributeValue(node, "type"), "hidden")
	default:
		return false
	}
}

func hasAttribute(node *html.Node, name string) bool {
	for _, attribute := range node.Attr {
		if strings.EqualFold(attribute.Key, name) {
			return true
		}
	}
	return false
}

func findElement(root *html.Node, name string) *html.Node {
	if root.Type == html.ElementNode && root.Data == name {
		return root
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if found := findElement(child, name); found != nil {
			return found
		}
	}
	return nil
}

func elementChildren(root *html.Node) []*html.Node {
	children := make([]*html.Node, 0)
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode {
			children = append(children, child)
		}
	}
	return children
}

func descendants(root *html.Node, name string) []*html.Node {
	nodes := make([]*html.Node, 0)
	_ = visitNodes(root, func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == name {
			nodes = append(nodes, node)
		}
	})
	return nodes
}

func attributeValue(node *html.Node, name string) string {
	for _, attribute := range node.Attr {
		if strings.EqualFold(attribute.Key, name) {
			return attribute.Val
		}
	}
	return ""
}

func hasClass(node *html.Node, class string) bool {
	for _, candidate := range strings.Fields(attributeValue(node, "class")) {
		if candidate == class {
			return true
		}
	}
	return false
}

func directText(node *html.Node) string {
	var text strings.Builder
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.TextNode {
			text.WriteString(child.Data)
		}
	}
	return text.String()
}

func hasDescendant(node *html.Node, name string) bool {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && child.Data == name || hasDescendant(child, name) {
			return true
		}
	}
	return false
}

func hasAncestorClass(node *html.Node, class string) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		if parent.Type != html.ElementNode {
			continue
		}
		for _, attr := range parent.Attr {
			if attr.Key == "class" {
				for _, value := range strings.Fields(attr.Val) {
					if value == class {
						return true
					}
				}
			}
		}
	}
	return false
}

func hasNamedInput(node *html.Node, name string) bool {
	if node.Type == html.ElementNode && node.Data == "input" {
		for _, attr := range node.Attr {
			if attr.Key == "name" && attr.Val == name {
				return true
			}
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if hasNamedInput(child, name) {
			return true
		}
	}
	return false
}

func controlHasLabel(root, control *html.Node, attrs map[string]string) bool {
	if id := attrs["id"]; id != "" {
		var labeled bool
		_ = visitNodes(root, func(node *html.Node) {
			if node.Type == html.ElementNode && node.Data == "label" {
				for _, attr := range node.Attr {
					if attr.Key == "for" && attr.Val == id {
						labeled = true
					}
				}
			}
		})
		if labeled {
			return true
		}
	}
	for parent := control.Parent; parent != nil; parent = parent.Parent {
		if parent.Type == html.ElementNode && parent.Data == "label" {
			return true
		}
	}
	return attrs["aria-label"] != "" || attrs["aria-labelledby"] != ""
}

func visitNodes(root *html.Node, visit func(*html.Node)) error {
	if root == nil {
		return fmt.Errorf("nil HTML node")
	}
	visit(root)
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if err := visitNodes(child, visit); err != nil {
			return err
		}
	}
	return nil
}
