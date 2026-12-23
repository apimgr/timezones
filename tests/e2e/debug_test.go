//go:build e2e

package e2e

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"gopkg.in/yaml.v3"
)

func TestDebugEndpointsRequireOperatorAndRenderErrorPage(t *testing.T) {
	secretFile := os.Getenv("E2E_OPERATOR_SECRET_FILE")
	if secretFile == "" {
		t.Fatal("E2E_OPERATOR_SECRET_FILE is not configured")
	}
	secretData, err := os.ReadFile(secretFile)
	if err != nil {
		t.Fatalf("read operator secret file: %v", err)
	}
	var secrets struct {
		Server struct {
			Token string `yaml:"token"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(secretData, &secrets); err != nil {
		t.Fatalf("parse operator secret file: %v", err)
	}
	if secrets.Server.Token == "" {
		t.Fatal("operator token is missing from the generated secret file")
	}

	client := &http.Client{Timeout: 15 * time.Second}
	unauthorized, err := client.Get(baseURL() + "/debug/error500")
	if err != nil {
		t.Fatalf("request unauthenticated debug endpoint: %v", err)
	}
	_, _ = io.Copy(io.Discard, unauthorized.Body)
	unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated debug status = %d, want 401", unauthorized.StatusCode)
	}

	request, err := http.NewRequest(http.MethodGet, baseURL()+"/debug/error500", nil)
	if err != nil {
		t.Fatalf("create authenticated debug request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+secrets.Server.Token)
	request.Header.Set("Accept", "text/html")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("request authenticated debug endpoint: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read themed error response: %v", err)
	}
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("authenticated debug error status = %d, want 500", response.StatusCode)
	}
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/html") || !strings.Contains(string(body), "Internal Server Error") {
		t.Fatal("debug error endpoint did not render the themed HTML 500 page")
	}
}

func TestDebugVariablesAndCommandLineRedactSecrets(t *testing.T) {
	secretFile := os.Getenv("E2E_OPERATOR_SECRET_FILE")
	secretData, err := os.ReadFile(secretFile)
	if err != nil {
		t.Fatalf("read operator secret file: %v", err)
	}
	var secrets struct {
		Server struct {
			Token string `yaml:"token"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(secretData, &secrets); err != nil {
		t.Fatalf("parse operator secret file: %v", err)
	}
	if secrets.Server.Token == "" {
		t.Fatal("operator token is missing from the generated secret file")
	}
	client := &http.Client{Timeout: 15 * time.Second}
	for _, endpoint := range []string{"/debug/vars", "/debug/pprof/cmdline"} {
		request, err := http.NewRequest(http.MethodGet, baseURL()+endpoint, nil)
		if err != nil {
			t.Fatalf("create %s request: %v", endpoint, err)
		}
		request.Header.Set("Authorization", "Bearer "+secrets.Server.Token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("request %s: %v", endpoint, err)
		}
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			t.Fatalf("read %s response: %v", endpoint, readErr)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", endpoint, response.StatusCode)
		}
		if strings.Contains(string(body), secrets.Server.Token) {
			t.Fatalf("%s exposed the operator token", endpoint)
		}
	}
}

func TestDebugComponentGalleryThemesAndDirections(t *testing.T) {
	secretData, err := os.ReadFile(os.Getenv("E2E_OPERATOR_SECRET_FILE"))
	if err != nil {
		t.Fatalf("read E2E operator secret: %v", err)
	}
	var secrets struct {
		Server struct {
			Token string `yaml:"token"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(secretData, &secrets); err != nil || secrets.Server.Token == "" {
		t.Fatalf("parse E2E operator secret: %v", err)
	}
	ctx, cancel := browserContext(t, false)
	defer cancel()
	var gallery struct {
		Variants      int      `json:"variants"`
		Missing       []string `json:"missing"`
		Indeterminate bool     `json:"indeterminate"`
		ThemeColors   []string `json:"themeColors"`
	}
	if err := chromedp.Run(ctx,
		network.Enable(),
		network.SetExtraHTTPHeaders(network.Headers{"Authorization": "Bearer " + secrets.Server.Token, "Accept": "text/html"}),
		chromedp.Navigate(baseURL()+"/debug/components"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`(()=>{const variants=[...document.querySelectorAll('.section-card[data-theme][dir]')];const missing=[];for(const theme of ['dark','light'])for(const dir of ['ltr','rtl'])if(!variants.some(node=>node.dataset.theme===theme&&node.dir===dir))missing.push(theme+'/'+dir);for(const selector of ['.btn-xl','.input-sm','.toggle','.check-box','.tile-xl','.badge-warning','.alert-error','.toast-removing','.tag--removable','.progress-lg','.panel[open]'])if(!document.querySelector(selector))missing.push(selector);const themeColors=['dark','light'].map(theme=>getComputedStyle(variants.find(node=>node.dataset.theme===theme)).backgroundColor);return {variants:variants.length,missing,indeterminate:document.querySelector('[data-indeterminate]')?.indeterminate===true,themeColors}})()`, &gallery),
	); err != nil {
		t.Fatalf("open component gallery: %v", err)
	}
	if gallery.Variants != 4 || len(gallery.Missing) != 0 || !gallery.Indeterminate || len(gallery.ThemeColors) != 2 || gallery.ThemeColors[0] == gallery.ThemeColors[1] {
		t.Fatalf("component gallery variants=%d missing=%v indeterminate=%t themeColors=%v", gallery.Variants, gallery.Missing, gallery.Indeterminate, gallery.ThemeColors)
	}
	for _, width := range []int{320, 768, 1280} {
		var overflow bool
		if err := chromedp.Run(ctx,
			emulation.SetDeviceMetricsOverride(int64(width), 900, 1, false),
			chromedp.Evaluate(`document.documentElement.scrollWidth>innerWidth`, &overflow),
		); err != nil {
			t.Fatalf("check gallery at %dpx: %v", width, err)
		}
		if overflow {
			t.Errorf("component gallery overflows at %dpx", width)
		}
	}
}
