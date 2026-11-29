package server

import (
	"strings"
	"testing"
)

func TestRenderMarkdownEscapesHTMLAndRendersSafeContent(t *testing.T) {
	got := string(renderMarkdown("# Timezones\n\nUse `searchTimezones` and **browse** records.\n\n- Find Pacific zones\n- [API docs](/server/docs/swagger)"))
	for _, want := range []string{
		"<h1>Timezones</h1>",
		"<code>searchTimezones</code>",
		"<strong>browse</strong>",
		"<ul>",
		`<a href="/server/docs/swagger" rel="noreferrer">API docs</a>`,
		"<code>searchTimezones</code>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("renderMarkdown() = %q, want it to contain %q", got, want)
		}
	}

	unsafe := string(renderMarkdown(`<script>alert(1)</script> [bad](javascript:alert(1))`))
	if strings.Contains(unsafe, "<script>") || strings.Contains(unsafe, "href=\"javascript:") {
		t.Fatalf("renderMarkdown() did not escape unsafe content: %q", unsafe)
	}
}
