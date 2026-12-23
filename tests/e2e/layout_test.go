//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"gopkg.in/yaml.v3"
)

type layoutViewport struct{ width, height int }

type layoutReport struct {
	Overflow      bool     `json:"overflow"`
	OutOfBounds   []string `json:"outOfBounds"`
	Unlabeled     []string `json:"unlabeled"`
	EmptySelect   []string `json:"emptySelect"`
	RawText       []string `json:"rawText"`
	SmallTargets  []string `json:"smallTargets"`
	Overlap       []string `json:"overlap"`
	Touching      []string `json:"touching"`
	ControlBounds []string `json:"controlBounds"`
	CLS           float64  `json:"cls"`
	AxeViolations []string `json:"axeViolations"`
}

// TestTier3LayoutAndAccessibilityMatrix checks each registered server-rendered
// page and the not-found page against the responsive and theme contract.
func TestTier3LayoutAndAccessibilityMatrix(t *testing.T) {
	paths := []string{
		"/", "/server/about", "/server/help", "/server/help/mcp", "/server/privacy",
		"/server/terms", "/server/dpo", "/server/security", "/server/security/policy",
		"/server/security/thanks", "/server/contact", "/server/preferences",
		"/server/preferences/tokens", "/server/preferences/sync", "/server/docs/swagger",
		"/server/docs/graphql", "/server/healthz", "/timezones", "/timezones/search?q=EST",
		"/timezones/random", "/timezones/offset/-5", "/timezones/abbr/EST",
		"/timezones/utc/America/New_York", "/timezones/value/Eastern%20Standard%20Time",
		"/timezones/current/America/New_York", "/stats", "/count", "/this-page-does-not-exist", "/debug/error500", "/debug/components",
	}
	viewports := []layoutViewport{
		{320, 640}, {375, 812}, {390, 844}, {639, 900}, {640, 900}, {767, 900}, {768, 1024},
		{820, 1180}, {1023, 900}, {1024, 768}, {1279, 900}, {1280, 800}, {1440, 900}, {1920, 1080},
	}
	axe, err := os.ReadFile("vendor/axe-core-4.14.1/axe.min.js")
	if err != nil {
		t.Fatalf("read pinned axe-core: %v", err)
	}
	secretFile := os.Getenv("E2E_OPERATOR_SECRET_FILE")
	secretData, err := os.ReadFile(secretFile)
	if secretFile == "" || err != nil {
		t.Fatalf("read E2E_OPERATOR_SECRET_FILE for themed 500 page: %v", err)
	}
	var secrets struct {
		Server struct {
			Token string `yaml:"token"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(secretData, &secrets); err != nil || secrets.Server.Token == "" {
		t.Fatalf("parse E2E operator secret for themed 500 page: %v", err)
	}
	alloc, stopAlloc := chromedp.NewRemoteAllocator(context.Background(), cdpURL())
	ctx, stopBrowser := chromedp.NewContext(alloc, chromedp.WithNewBrowserContext())
	ctx, cancel := context.WithTimeout(ctx, 25*time.Minute)
	defer func() { cancel(); stopBrowser(); stopAlloc() }()
	consoleEvents := make(chan string, 10000)
	chromedp.ListenTarget(ctx, func(event any) {
		switch ev := event.(type) {
		case *runtime.EventConsoleAPICalled:
			if ev.Type == runtime.APITypeWarning || ev.Type == runtime.APITypeError {
				select {
				case consoleEvents <- fmt.Sprintf("console.%s", ev.Type):
				default:
				}
			}
		case *runtime.EventExceptionThrown:
			select {
			case consoleEvents <- "uncaught browser exception: " + ev.ExceptionDetails.Error():
			default:
			}
		}
	})
	if err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(string(axe)).Do(ctx)
		return err
	})); err != nil {
		t.Fatalf("install axe-core: %v", err)
	}
	for _, path := range paths {
		for _, viewport := range viewports {
			for _, theme := range []string{"dark", "light"} {
				name := fmt.Sprintf("%s/%dx%d/%s", path, viewport.width, viewport.height, theme)
				t.Run(name, func(t *testing.T) {
					actions := []chromedp.Action{
						emulation.SetDeviceMetricsOverride(int64(viewport.width), int64(viewport.height), 1, false),
					}
					if strings.HasPrefix(path, "/debug/") {
						actions = append(actions, network.Enable(), network.SetExtraHTTPHeaders(network.Headers{"Authorization": "Bearer " + secrets.Server.Token, "Accept": "text/html"}))
					}
					actions = append(actions, chromedp.Navigate(baseURL()+path), chromedp.WaitReady("body", chromedp.ByQuery))
					if strings.HasPrefix(path, "/debug/") {
						actions = append(actions, network.SetExtraHTTPHeaders(network.Headers{}))
					}
					actions = append(actions, chromedp.Evaluate(`document.documentElement.classList.remove('theme-auto','theme-dark','theme-light');document.documentElement.classList.add('theme-`+theme+`');true`, new(bool)))
					if err := chromedp.Run(ctx, actions...); err != nil {
						t.Fatalf("navigate/layout setup: %v", err)
					}
					var report layoutReport
					if err := chromedp.Run(ctx, chromedp.Evaluate(layoutAuditScript, &report)); err != nil {
						t.Fatalf("run layout audit: %v", err)
					}
					if report.Overflow || len(report.OutOfBounds)+len(report.Unlabeled)+len(report.EmptySelect)+len(report.RawText)+len(report.SmallTargets)+len(report.Overlap)+len(report.Touching)+len(report.ControlBounds)+len(report.AxeViolations) > 0 || report.CLS >= 0.1 {
						t.Errorf("layout/accessibility violations: %+v", report)
					}
					var console []string
					for {
						select {
						case event := <-consoleEvents:
							console = append(console, event)
						default:
							if len(console) > 0 {
								t.Errorf("browser console warnings/errors: %s", strings.Join(console, "; "))
							}
							return
						}
					}
				})
			}
		}
	}
}

const layoutAuditScript = `(async()=>{
 const visible=e=>{const s=getComputedStyle(e),r=e.getBoundingClientRect();return s.display!=='none'&&s.visibility!=='hidden'&&Number(s.opacity)!==0&&r.width>0&&r.height>0};
 const label=e=>e.labels?.length||e.hasAttribute('aria-label')||(e.getAttribute('aria-labelledby')||'').split(/\s+/).some(id=>document.getElementById(id)?.textContent?.trim());
 const describe=e=>{const r=e.getBoundingClientRect();return e.tagName.toLowerCase()+(e.id?'#'+e.id:'')+(e.classList.length?'.'+[...e.classList].slice(0,2).join('.').replace(/\s/g,'.'):'')+' '+[r.x,r.y,r.width,r.height].map(n=>Math.round(n)).join(',')};
 const visibleEls=[...document.querySelectorAll('body *')].filter(visible), overflow=document.documentElement.scrollWidth>innerWidth;
 const outOfBounds=[],unlabeled=[],emptySelect=[],rawText=[],smallTargets=[],overlap=[],touching=[],controlBounds=[];
 const inScroller=e=>!!e.closest('.table-wrapper,.code-block');
 for(const e of visibleEls){const r=e.getBoundingClientRect();if(!inScroller(e)&&(r.left < -1||r.right > innerWidth+1))outOfBounds.push(describe(e));
  if(/^(INPUT|SELECT|TEXTAREA)$/.test(e.tagName)&&!['hidden','submit','button','reset'].includes(e.type)&&!label(e))unlabeled.push(describe(e));
  if(e.tagName==='SELECT'&&(!e.options.length||![...e.options].some(o=>o.selected&&o.value!=='')))emptySelect.push(describe(e));
  if(e.matches('a,button,input,select,textarea,[role="switch"],[role="radio"],[role="tab"]')){const sm=innerWidth>=768&&e.matches('.btn-sm,.control-sm,[data-size="sm"]'),min=sm?24:44;if(r.width+0.5<min||r.height+0.5<min)smallTargets.push(describe(e));}
  if(e.matches('.toggle-track,[role="switch"],[role="radio"],[role="tab"],.tile,.segmented-option')){const p=e.parentElement?.getBoundingClientRect();if(!r.width||!r.height||!p||r.left<p.left-1||r.right>p.right+1||r.top<p.top-1||r.bottom>p.bottom+1)controlBounds.push(describe(e));}
 }
 const rawPattern=/^[a-z0-9_]+(\.[a-z0-9_]+)+$/;
 const walker=document.createTreeWalker(document.body,NodeFilter.SHOW_TEXT);while(walker.nextNode()){const n=walker.currentNode,e=n.parentElement;if(!e||!visible(e))continue;const s=n.nodeValue.trim();if(s&&(rawPattern.test(s)||/undefined|null|NaN|\[object Object\]|\{\{|\}\}|TODO/i.test(s)))rawText.push(s.slice(0,100));}
 const candidates=visibleEls.filter(e=>{const s=getComputedStyle(e);return (e.matches('a,button,input,select,textarea,[role="switch"],[role="radio"],[role="tab"]')||e.children.length===0&&(e.innerText||e.textContent||'').trim())&&s.position!=='fixed'&&!e.closest('.nav-panel,.modal,.dialog,[role="dialog"]')}).map(e=>({e,r:e.getBoundingClientRect()})).sort((a,b)=>a.r.left-b.r.left);
 let active=[];for(const current of candidates){active=active.filter(item=>item.r.right-current.r.left>2);for(const item of active){const a=item.e,b=current.e;if(a.contains(b)||b.contains(a))continue;const ih=Math.min(item.r.bottom,current.r.bottom)-Math.max(item.r.top,current.r.top);if(ih>2&&overlap.length<30)overlap.push(describe(a)+' overlaps '+describe(b));}active.push(current);}
 const blocks=[...document.querySelectorAll('.section-card,.card,section,form')].filter(visible);for(let i=0;i<blocks.length;i++){const a=blocks[i],ar=a.getBoundingClientRect();for(const b of blocks.slice(i+1)){if(a.contains(b)||b.contains(a))continue;const br=b.getBoundingClientRect();if(Math.abs(ar.bottom-br.top)<0.5&&Math.min(ar.right,br.right)>Math.max(ar.left,br.left))touching.push(describe(a)+' touches '+describe(b));}}
 let axeViolations=[];if(window.axe){const results=await axe.run(document,{runOnly:{type:'tag',values:['wcag2a','wcag2aa','wcag21a','wcag21aa','wcag22aa','best-practice']}});axeViolations=results.violations.map(v=>v.id+': '+v.nodes.slice(0,4).map(n=>n.target.join(',')).join(' | '));}
 const shifts=performance.getEntriesByType('layout-shift').filter(x=>!x.hadRecentInput).reduce((n,x)=>n+x.value,0);
 return {overflow,outOfBounds:outOfBounds.slice(0,30),unlabeled,emptySelect,rawText:rawText.slice(0,30),smallTargets:smallTargets.slice(0,30),overlap:overlap.slice(0,30),touching:touching.slice(0,30),controlBounds,cls:shifts,axeViolations};
})()`

// TestTier3NavigationDrawer checks that the mobile panel fills the viewport and
// retains every navigation destination when opened.
func TestTier3NavigationDrawer(t *testing.T) {
	ctx, cancel := browserContext(t, false)
	defer cancel()
	var before, after string
	script := `(()=>{const input=document.querySelector('#nav-toggle');input.checked=true;const panel=document.querySelector('#nav-panel');return JSON.stringify({links:[...panel.querySelectorAll('a')].map(a=>a.getAttribute('href')).sort(),top:panel.getBoundingClientRect().top,bottom:panel.getBoundingClientRect().bottom,height:panel.getBoundingClientRect().height,viewport:innerHeight})})()`
	if err := chromedp.Run(ctx, emulation.SetDeviceMetricsOverride(375, 812, 1, false), chromedp.Navigate(baseURL()+"/"), chromedp.Evaluate(`JSON.stringify([...document.querySelectorAll('#main-nav a')].map(a=>a.getAttribute('href')).sort())`, &before), chromedp.Evaluate(script, &after)); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Links    []string `json:"links"`
		Top      float64  `json:"top"`
		Bottom   float64  `json:"bottom"`
		Height   float64  `json:"height"`
		Viewport float64  `json:"viewport"`
	}
	if err := json.Unmarshal([]byte(after), &got); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(before) != "["+strings.Join(mustJSONStringSlice(t, got.Links), ",")+"]" {
		t.Errorf("drawer navigation links changed: before=%s after=%v", before, got.Links)
	}
	if got.Height+1 < got.Viewport || got.Top > 1 || got.Bottom < got.Viewport-1 {
		t.Errorf("open nav drawer does not cover viewport: %+v", got)
	}
}

func mustJSONStringSlice(t *testing.T, values []string) []string {
	t.Helper()
	encoded := make([]string, 0, len(values))
	for _, value := range values {
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		encoded = append(encoded, string(b))
	}
	return encoded
}
