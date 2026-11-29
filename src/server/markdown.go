package server

import (
	"bytes"
	"html/template"
	"net/url"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var markdownRenderer = goldmark.New()

func renderMarkdown(source string) template.HTML {
	var rendered bytes.Buffer
	if err := markdownRenderer.Convert([]byte(source), &rendered); err != nil {
		return ""
	}
	return sanitizeContentHTML(rendered.String(), false, false, true)
}

func renderMarkdownSource(source string) string {
	var rendered bytes.Buffer
	if err := markdownRenderer.Convert([]byte(source), &rendered); err != nil {
		return ""
	}
	return rendered.String()
}

func sanitizeContentHTML(source string, shiftHeadings, forbidContactLinks, document bool) template.HTML {
	context := &xhtml.Node{Type: xhtml.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := xhtml.ParseFragment(strings.NewReader(source), context)
	if err != nil {
		return ""
	}
	for _, node := range nodes {
		transformContentNode(node, shiftHeadings, forbidContactLinks)
	}
	var fragment bytes.Buffer
	for _, node := range nodes {
		if err := xhtml.Render(&fragment, node); err != nil {
			return ""
		}
	}
	clean := contentHTMLPolicy(document).Sanitize(fragment.String())
	return template.HTML(clean)
}

func transformContentNode(node *xhtml.Node, shiftHeadings, forbidContactLinks bool) {
	if node.Type == xhtml.ElementNode {
		if shiftHeadings && len(node.Data) == 2 && node.Data[0] == 'h' && node.Data[1] >= '1' && node.Data[1] <= '6' {
			level := int(node.Data[1]-'0') + 2
			if level > 6 {
				level = 6
			}
			node.Data = "h" + string(rune('0'+level))
			node.DataAtom = atom.Lookup([]byte(node.Data))
		}
		if forbidContactLinks && node.Data == "a" {
			for index := 0; index < len(node.Attr); index++ {
				if node.Attr[index].Key != "href" {
					continue
				}
				if isContactFormLink(node.Attr[index].Val) {
					node.Attr = append(node.Attr[:index], node.Attr[index+1:]...)
					index--
					continue
				}
				parsed, err := url.Parse(strings.TrimSpace(node.Attr[index].Val))
				if err == nil && (parsed.IsAbs() || strings.EqualFold(attrValue(node.Attr, "target"), "_blank")) {
					setAttr(node, "rel", "noopener noreferrer")
				}
			}
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		transformContentNode(child, shiftHeadings, forbidContactLinks)
	}
}

func attrValue(attrs []xhtml.Attribute, key string) string {
	for _, attr := range attrs {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}

func setAttr(node *xhtml.Node, key, value string) {
	for index := range node.Attr {
		if node.Attr[index].Key == key {
			node.Attr[index].Val = value
			return
		}
	}
	node.Attr = append(node.Attr, xhtml.Attribute{Key: key, Val: value})
}

func isContactFormLink(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (parsed.Path == "/server/contact" || strings.HasPrefix(parsed.Path, "/server/contact/"))
}

func contentHTMLPolicy(document bool) *bluemonday.Policy {
	policy := bluemonday.NewPolicy()
	policy.AllowElements("p", "br", "span", "div", "strong", "b", "em", "i", "u", "s", "small")
	policy.AllowElements("h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "li")
	policy.AllowAttrs("href", "title", "target", "rel").OnElements("a")
	policy.AllowAttrs("src", "alt", "title", "width", "height").OnElements("img")
	policy.AllowAttrs("class", "id").Globally()
	policy.AllowURLSchemes("https")
	policy.AllowRelativeURLs(true)
	policy.RequireNoReferrerOnLinks(true)
	if document {
		policy.AllowElements("table", "thead", "tbody", "tr", "th", "td", "pre", "code", "blockquote", "hr", "dl", "dt", "dd", "sup", "sub")
		policy.AllowAttrs("scope").OnElements("th")
		policy.AllowAttrs("colspan", "rowspan").OnElements("td", "th")
	}
	return policy
}
