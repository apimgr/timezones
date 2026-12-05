package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"golang.org/x/net/html"
)

type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *bufferedResponse) Header() http.Header { return w.header }

func (w *bufferedResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *bufferedResponse) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(body)
}

func (s *Server) contentNegotiationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addVary(w.Header(), "Accept", "User-Agent")
		if isStaticResponsePath(r.URL.Path) || isMCPPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		originalPath := r.URL.Path
		dispatchRequest, forceText := s.negotiatedRequest(r)
		captured := &bufferedResponse{header: w.Header()}
		next.ServeHTTP(captured, dispatchRequest)
		body := captured.body.Bytes()
		contentType := strings.ToLower(captured.header.Get("Content-Type"))
		if contentType == "" && len(body) > 0 {
			trimmed := bytes.TrimSpace(body)
			if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
				contentType = "application/json"
			} else {
				contentType = http.DetectContentType(body[:min(len(body), 512)])
			}
			captured.header.Set("Content-Type", contentType)
		}
		accept := strings.ToLower(r.Header.Get("Accept"))
		apiRequest := strings.HasPrefix(originalPath, "/api/")
		jsonRequested := strings.Contains(accept, "application/json")
		htmlRequested := strings.Contains(accept, "text/html")
		plainRequested := strings.Contains(accept, "text/plain")
		plainByClient := isHttpTool(r.UserAgent()) || apiRequest && isTextBrowser(r.UserAgent())
		binarySuccess := false
		if route, ok := s.routeFor(r.Method, originalPath); ok && route.Binary != "" && captured.status < http.StatusBadRequest {
			binarySuccess = true
		}

		switch {
		case binarySuccess:
			// Binary responses preserve the handler's media type and bytes.
		case forceText:
			if strings.Contains(contentType, "text/html") {
				body = []byte(HTML2TextConverter(body))
				captured.header.Set("Content-Type", "text/plain; charset=utf-8")
			} else if strings.Contains(contentType, "json") {
				body = []byte(s.apiJSONToText(body, r.Method, originalPath))
				captured.header.Set("Content-Type", "text/plain; charset=utf-8")
			}
		case jsonRequested:
			// Explicit JSON takes priority over client detection and text preferences.
		case apiRequest && (plainRequested || plainByClient):
			if strings.Contains(contentType, "json") {
				body = []byte(s.apiJSONToText(body, r.Method, originalPath))
				captured.header.Set("Content-Type", "text/plain; charset=utf-8")
			}
		case !apiRequest && htmlRequested:
			if isTextBrowser(r.UserAgent()) && strings.Contains(contentType, "text/html") {
				body = renderNoJSHTML(body)
			}
		case !apiRequest && plainRequested:
			if strings.Contains(contentType, "text/html") {
				body = []byte(HTML2TextConverter(body))
				captured.header.Set("Content-Type", "text/plain; charset=utf-8")
			} else if strings.Contains(contentType, "json") {
				body = []byte(s.apiJSONToText(body, r.Method, originalPath))
				captured.header.Set("Content-Type", "text/plain; charset=utf-8")
			}
		case !apiRequest && plainByClient:
			if strings.Contains(contentType, "text/html") {
				body = []byte(HTML2TextConverter(body))
				captured.header.Set("Content-Type", "text/plain; charset=utf-8")
			} else if strings.Contains(contentType, "json") {
				body = []byte(s.apiJSONToText(body, r.Method, originalPath))
				captured.header.Set("Content-Type", "text/plain; charset=utf-8")
			}
		case isTextBrowser(r.UserAgent()) && strings.Contains(contentType, "text/html"):
			body = renderNoJSHTML(body)
		}

		captured.header.Del("Content-Length")
		if captured.status != http.StatusNoContent && captured.status != http.StatusNotModified && len(body) > 0 {
			body = withSingleTrailingNewline(body)
		}
		if captured.status != 0 {
			w.WriteHeader(captured.status)
		}
		_, _ = w.Write(body)
	})
}

func withSingleTrailingNewline(body []byte) []byte {
	return append(bytes.TrimRight(body, "\r\n"), '\n')
}

func (s *Server) negotiatedRequest(r *http.Request) (*http.Request, bool) {
	path := r.URL.Path
	apiRequest := strings.HasPrefix(path, "/api/")
	if apiRequest && strings.HasSuffix(path, ".txt") {
		if s.matchesRoute(r.Method, path) {
			return r, false
		}
		basePath := strings.TrimSuffix(path, ".txt")
		if s.matchesRoute(r.Method, basePath) {
			return cloneRequestPath(r, basePath), true
		}
	}
	if apiRequest {
		return r, false
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	wantJSON := strings.Contains(accept, "application/json")
	if !wantJSON && !strings.Contains(accept, "text/html") && !strings.Contains(accept, "text/plain") {
		wantJSON = isOurCliClient(r.UserAgent())
	}
	if !wantJSON || s.router == nil || s.config == nil {
		return r, false
	}
	apiPath := path
	switch path {
	case "/server/docs/swagger":
		apiPath = "/server/swagger"
	case "/server/docs/graphql":
		apiPath = "/server/graphql"
	}
	apiPath = s.apiPrefix() + apiPath
	if !s.matchesRoute(r.Method, apiPath) {
		return r, false
	}
	return cloneRequestPath(r, apiPath), false
}

func (s *Server) matchesRoute(method, path string) bool {
	return s.router != nil && s.router.Match(chi.NewRouteContext(), method, path)
}

func cloneRequestPath(r *http.Request, path string) *http.Request {
	clone := r.Clone(r.Context())
	urlCopy := *r.URL
	urlCopy.Path = path
	urlCopy.RawPath = ""
	clone.URL = &urlCopy
	clone.RequestURI = urlCopy.RequestURI()
	return clone
}

func isMCPPath(path string) bool {
	return path == "/mcp" || path == "/api/mcp" || strings.HasSuffix(path, "/server/mcp")
}

func addVary(header http.Header, values ...string) {
	for _, value := range values {
		found := false
		for _, current := range header.Values("Vary") {
			for _, part := range strings.Split(current, ",") {
				if strings.EqualFold(strings.TrimSpace(part), value) {
					found = true
				}
			}
		}
		if !found {
			header.Add("Vary", value)
		}
	}
}

func isStaticResponsePath(path string) bool {
	return strings.HasPrefix(path, "/static/") || strings.HasPrefix(path, "/cli/binaries/") || path == "/sw.js" || path == "/manifest.json" ||
		path == "/robots.txt" || path == "/sitemap.xml" || path == "/feed.xml" || path == "/rss.xml" ||
		path == "/.well-known/security.txt" || path == "/.well-known/llms.txt" || path == "/llms.txt"
}

func isOurCliClient(userAgent string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(userAgent)), "timezones-cli/")
}

func isTextBrowser(userAgent string) bool {
	ua := strings.ToLower(userAgent)
	for _, marker := range []string{"lynx/", "w3m/", "links ", "links/", "elinks/", "browsh/", "carbonyl/", "netsurf"} {
		if strings.Contains(ua, marker) {
			return true
		}
	}
	return false
}

func isHttpTool(userAgent string) bool {
	if strings.TrimSpace(userAgent) == "" {
		return false
	}
	if isOurCliClient(userAgent) || isTextBrowser(userAgent) {
		return false
	}
	ua := strings.ToLower(userAgent)
	for _, marker := range []string{
		"curl/", "wget/", "httpie/", "xh/", "hurl/", "libcurl/",
		"python-requests/", "python-urllib/", "python-httpx/", "aiohttp/", "urllib3/",
		"go-http-client/", "go-resty/", "fasthttp", "reqwest/", "ureq/", "hyper/",
		"axios/", "node-fetch/", "undici", "superagent/", "deno/", "bun/",
		"okhttp/", "apache-httpclient/", "java/", "guzzlehttp/", "libwww-perl/", "lwp-trivial/", "faraday", "dart/", "windowspowershell/",
		"postmanruntime/", "insomnia/", "bruno-runtime/", "k6/",
	} {
		if strings.Contains(ua, marker) {
			return true
		}
	}
	return false
}

func isNonInteractiveClient(userAgent string) bool {
	return isHttpTool(userAgent)
}

func renderNoJSHTML(body []byte) []byte {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return body
	}
	var remove func(*html.Node)
	remove = func(parent *html.Node) {
		for node := parent.FirstChild; node != nil; {
			next := node.NextSibling
			if node.Type == html.ElementNode && strings.EqualFold(node.Data, "script") {
				parent.RemoveChild(node)
			} else {
				remove(node)
			}
			node = next
		}
	}
	remove(doc)
	var output bytes.Buffer
	if err := html.Render(&output, doc); err != nil {
		return body
	}
	return output.Bytes()
}

// HTML2TextConverter renders server HTML as wrapped, readable terminal text.
func HTML2TextConverter(body []byte) string {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return strings.TrimSpace(string(body))
	}
	var output strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode {
			name := strings.ToLower(node.Data)
			if name == "script" || name == "style" || name == "noscript" || name == "svg" || name == "form" || name == "input" || name == "button" {
				return
			}
			if isBlockElement(name) {
				writeLineBreak(&output)
			}
			switch name {
			case "h1":
				output.WriteString("═══ ")
			case "h2":
				output.WriteString("─── ")
			case "h3":
				output.WriteString("► ")
			case "li":
				output.WriteString("• ")
			case "td", "th":
				if output.Len() > 0 {
					output.WriteString(" │ ")
				}
			case "br":
				writeLineBreak(&output)
			}
		}
		if node.Type == html.TextNode {
			output.WriteString(node.Data)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
		if node.Type == html.ElementNode {
			name := strings.ToLower(node.Data)
			if name == "a" {
				for _, attr := range node.Attr {
					if attr.Key == "href" && attr.Val != "" {
						output.WriteString(" [")
						output.WriteString(attr.Val)
						output.WriteByte(']')
						break
					}
				}
			}
			if isBlockElement(name) {
				writeLineBreak(&output)
			}
		}
	}
	walk(doc)
	return wrapText(strings.TrimSpace(output.String()), 80)
}

func isBlockElement(name string) bool {
	switch name {
	case "article", "blockquote", "div", "footer", "h1", "h2", "h3", "header", "li", "main", "nav", "ol", "p", "section", "table", "tr", "ul":
		return true
	default:
		return false
	}
}

func writeLineBreak(output *strings.Builder) {
	if output.Len() == 0 {
		return
	}
	text := output.String()
	if !strings.HasSuffix(text, "\n") {
		output.WriteByte('\n')
	}
}

func wrapText(text string, width int) string {
	var result strings.Builder
	for _, line := range strings.Split(text, "\n") {
		words := strings.Fields(line)
		column := 0
		for _, word := range words {
			runes := []rune(word)
			if len(runes) > width {
				for len(runes) > width {
					if column > 0 {
						result.WriteByte('\n')
						column = 0
					}
					result.WriteString(string(runes[:width]))
					result.WriteByte('\n')
					runes = runes[width:]
				}
			}
			word = string(runes)
			wordWidth := len(runes)
			if column > 0 && column+1+wordWidth > width {
				result.WriteByte('\n')
				column = 0
			}
			if column > 0 {
				result.WriteByte(' ')
				column++
			}
			result.WriteString(word)
			column += wordWidth
		}
		result.WriteByte('\n')
	}
	return strings.TrimSpace(result.String())
}

func jsonToText(body []byte) string {
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return strings.TrimSpace(string(body))
	}
	var lines []string
	appendJSONText(&lines, value, "", 0)
	return strings.Join(lines, "\n")
}

type orderedJSONField struct {
	name  string
	value any
}

type orderedJSONObject []orderedJSONField

func apiJSONToText(body []byte, method, path string) string {
	return apiJSONToTextWithMetadata(body, method, path, "", "")
}

func (s *Server) apiJSONToText(body []byte, method, path string) string {
	primary := ""
	message := ""
	if route, ok := s.routeFor(method, path); ok && route.Primary != "" {
		primary = route.Primary
	}
	if route, ok := s.routeFor(method, path); ok {
		message = route.Message
	}
	return apiJSONToTextWithMetadata(body, method, path, primary, message)
}

func apiJSONToTextWithMetadata(body []byte, method, path, primary, defaultMessage string) string {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	value, err := decodeOrderedJSON(decoder)
	if err != nil {
		return jsonToText(body)
	}
	object, isObject := value.(orderedJSONObject)
	if strings.HasSuffix(strings.TrimSuffix(path, ".txt"), "/server/healthz") && isObject {
		var lines []string
		appendOrderedObject(&lines, object, "")
		return strings.Join(lines, "\n")
	}
	if !isObject {
		return jsonToText(body)
	}
	okValue, hasOK := orderedFieldValue(object, "ok")
	if !hasOK {
		return jsonToText(body)
	}
	if ok, _ := okValue.(bool); !ok {
		code, _ := orderedFieldValue(object, "error")
		message, _ := orderedFieldValue(object, "message")
		lines := []string{fmt.Sprintf("ERROR: %s: %s", scalarText(code), scalarText(message))}
		if details, exists := orderedFieldValue(object, "details"); exists {
			appendOrderedValue(&lines, "details", details, 0)
		}
		return strings.Join(lines, "\n")
	}
	message, _ := orderedFieldValue(object, "message")
	if message == nil || scalarText(message) == "" {
		message = defaultMessage
		if message == "" {
			message = defaultTextMessage(method)
		}
	}
	data, hasData := orderedFieldValue(object, "data")
	if primary != "" {
		if dataObject, ok := data.(orderedJSONObject); ok {
			if value, found := orderedFieldValue(dataObject, primary); found {
				return scalarText(value)
			}
		}
	}
	lines := make([]string, 0)
	switch current := data.(type) {
	case []any:
		lines = append(lines, fmt.Sprintf("OK: %d items found", len(current)))
		if len(current) > 0 {
			if _, objects := current[0].(orderedJSONObject); objects {
				for index, item := range current {
					if index > 0 {
						lines = append(lines, "")
					}
					appendOrderedValue(&lines, "", item, 0)
				}
			} else {
				for _, item := range current {
					lines = append(lines, scalarText(item))
				}
			}
		}
	case orderedJSONObject:
		lines = append(lines, "OK: "+scalarText(message))
		appendOrderedObject(&lines, current, "")
	case nil:
		if hasData {
			lines = append(lines, "OK: "+scalarText(message))
		} else {
			lines = append(lines, "OK: "+scalarText(message))
		}
	default:
		lines = append(lines, "OK: "+scalarText(message))
		lines = append(lines, "value: "+scalarText(current))
	}
	if pagination, exists := orderedFieldValue(object, "pagination"); exists {
		appendOrderedValue(&lines, "pagination", pagination, 0)
	}
	return strings.Join(lines, "\n")
}

func defaultTextMessage(method string) string {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead:
		return "Retrieved successfully"
	case http.MethodPost:
		return "Created successfully"
	case http.MethodPut, http.MethodPatch:
		return "Updated successfully"
	case http.MethodDelete:
		return "Deleted successfully"
	default:
		return "OK"
	}
}

func decodeOrderedJSON(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delimiter, isDelimiter := token.(json.Delim)
	if !isDelimiter {
		return token, nil
	}
	switch delimiter {
	case '{':
		object := make(orderedJSONObject, 0)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, fmt.Errorf("invalid JSON object key")
			}
			value, err := decodeOrderedJSON(decoder)
			if err != nil {
				return nil, err
			}
			object = append(object, orderedJSONField{name: key, value: value})
		}
		_, err := decoder.Token()
		return object, err
	case '[':
		array := make([]any, 0)
		for decoder.More() {
			value, err := decodeOrderedJSON(decoder)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		_, err := decoder.Token()
		return array, err
	default:
		return nil, fmt.Errorf("unexpected JSON delimiter %q", delimiter)
	}
}

func orderedFieldValue(object orderedJSONObject, name string) (any, bool) {
	for _, field := range object {
		if field.name == name {
			return field.value, true
		}
	}
	return nil, false
}

func appendOrderedObject(lines *[]string, object orderedJSONObject, prefix string) {
	for _, field := range object {
		name := field.name
		if prefix != "" {
			name = prefix + "." + name
		}
		appendOrderedValue(lines, name, field.value, 0)
	}
}

func appendOrderedValue(lines *[]string, name string, value any, depth int) {
	indent := strings.Repeat("  ", depth)
	switch current := value.(type) {
	case orderedJSONObject:
		appendOrderedObject(lines, current, name)
	case []any:
		if scalarList(current) {
			label := name
			if label != "" {
				label += ": "
			}
			items := make([]string, 0, len(current))
			for _, item := range current {
				items = append(items, scalarText(item))
			}
			*lines = append(*lines, indent+label+strings.Join(items, ", "))
			return
		}
		for index, item := range current {
			childName := fmt.Sprintf("%s.%d", name, index+1)
			appendOrderedValue(lines, childName, item, depth+1)
		}
	default:
		if name == "" {
			*lines = append(*lines, indent+scalarText(current))
		} else {
			*lines = append(*lines, indent+name+": "+scalarText(current))
		}
	}
}

func scalarList(values []any) bool {
	for _, value := range values {
		switch value.(type) {
		case orderedJSONObject, []any:
			return false
		}
	}
	return true
}

func scalarText(value any) string {
	switch current := value.(type) {
	case nil:
		return "null"
	case string:
		return current
	case json.Number:
		return current.String()
	default:
		return fmt.Sprint(current)
	}
}

func appendJSONText(lines *[]string, value any, prefix string, depth int) {
	indent := strings.Repeat("  ", depth)
	switch current := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(current))
		for key := range current {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			child := current[key]
			label := indent + key
			if prefix != "" {
				label = prefix + "." + key
			}
			switch child.(type) {
			case map[string]any, []any:
				*lines = append(*lines, label+":")
				appendJSONText(lines, child, "", depth+1)
			default:
				*lines = append(*lines, label+": "+fmt.Sprint(child))
			}
		}
	case []any:
		for index, child := range current {
			*lines = append(*lines, indent+fmt.Sprintf("• %d", index+1))
			appendJSONText(lines, child, "", depth+1)
		}
	default:
		*lines = append(*lines, indent+fmt.Sprint(current))
	}
}
