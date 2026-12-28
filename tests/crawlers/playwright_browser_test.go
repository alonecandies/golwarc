package crawlers_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/crawlers"
	"github.com/mxschmitt/playwright-go"
)

// requireDriver skips unless the driver is named, because starting Playwright
// otherwise writes to, and runs whatever is in, the user's cache folder.
func requireDriver(t *testing.T) {
	t.Helper()
	if os.Getenv("PLAYWRIGHT_DRIVER_PATH") == "" {
		t.Skip("Playwright not available: set PLAYWRIGHT_DRIVER_PATH (see TROUBLESHOOTING.md, Test Issues)")
	}
}

// newPlaywright skips when the Playwright driver or its browser is not
// installed. Any other failure to start is a test failure.
func newPlaywright(t *testing.T, config crawlers.PlaywrightConfig) *crawlers.PlaywrightClient {
	t.Helper()
	requireDriver(t)
	config.Headless = true
	client, err := crawlers.NewPlaywrightClient(config)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "please install the driver") || strings.Contains(msg, "Executable doesn't exist") {
			t.Skipf("Playwright not available (see TROUBLESHOOTING.md, Test Issues): %v", err)
		}
		t.Fatalf("NewPlaywrightClient() error = %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func goTo(t *testing.T, client *crawlers.PlaywrightClient, url string) {
	t.Helper()
	if err := client.Navigate(url); err != nil {
		t.Fatalf("Navigate(%s) error = %v", url, err)
	}
}

func run(t *testing.T, ops ...func() error) {
	t.Helper()
	for i, op := range ops {
		if err := op(); err != nil {
			t.Fatalf("step %d error = %v", i, err)
		}
	}
}

func TestPlaywrightBrowser_ReadPage(t *testing.T) {
	site := newSite(t)
	client := newPlaywright(t, crawlers.PlaywrightConfig{})
	goTo(t, client, site.URL)

	text := func(sel string) func() (string, error) {
		return func() (string, error) { return client.GetText(sel) }
	}
	want(t, "title", "Home", client.GetTitle)
	if got := client.GetURL(); got != site.URL+"/" {
		t.Errorf("GetURL() = %q", got)
	}
	want(t, "heading", "Hello crawler", text("#title"))
	want(t, "attribute", "42", func() (string, error) { return client.GetAttribute("#next", "data-id") })
	want(t, "missing attribute", "", func() (string, error) { return client.GetAttribute("#next", "data-none") })
	if html, err := client.GetContent(); err != nil || !strings.Contains(html, `<h1 id="title">Hello crawler</h1>`) {
		t.Errorf("GetContent() = %q, %v", html, err)
	}
	// The three ways of getting a locator, two of them deprecated.
	for name, locate := range map[string]func(string) playwright.Locator{
		"Locator":          client.Locator,
		"QuerySelector":    client.QuerySelector,    //nolint:staticcheck // still part of the API
		"QuerySelectorAll": client.QuerySelectorAll, //nolint:staticcheck // still part of the API
	} {
		if n, err := locate(".item").Count(); err != nil || n != 2 {
			t.Errorf("%s(.item) matches %d, %v", name, n, err)
		}
	}
}

func TestPlaywrightBrowser_Interact(t *testing.T) {
	site := newSite(t)
	client := newPlaywright(t, crawlers.PlaywrightConfig{RateLimit: 200 * time.Millisecond})

	start := time.Now()
	goTo(t, client, site.URL)
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Errorf("Navigate() took %v, want at least the rate limit", elapsed)
	}

	eval := func(script string) interface{} {
		t.Helper()
		res, err := client.Evaluate(script)
		if err != nil {
			t.Fatalf("Evaluate(%s) error = %v", script, err)
		}
		return res
	}
	value := `document.getElementById('name').value`
	text := func(sel string) func() (string, error) {
		return func() (string, error) { return client.GetText(sel) }
	}

	run(t,
		func() error { return client.WaitForSelector("#late") },
		func() error { return client.WaitForLoadState("load") },
		func() error { return client.Click("#count") },
		func() error { return client.Click("#count") },
	)
	want(t, "text added later", "arrived", text("#late"))
	want(t, "click count", "2", text("#count"))

	run(t, func() error { return client.Fill("#name", "go") })
	run(t, func() error { return client.Type("#name", "pher") })
	want(t, "echo of typed text", "gopher", text("#echo"))
	run(t, func() error { return client.Press("#name", "Escape") })
	if got := eval(value); got != "" {
		t.Errorf("after Escape value = %v", got)
	}

	if got := eval(`6 * 7`); got != 42 {
		t.Errorf("Evaluate() = %#v", got)
	}
	if _, err := client.Evaluate(`(() => { throw new Error('boom') })()`); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Evaluate() of a throwing script error = %v", err)
	}
	handle, err := client.EvaluateHandle(`document.getElementById('title')`)
	if err != nil {
		t.Fatalf("EvaluateHandle() error = %v", err)
	}
	if got, evalErr := handle.Evaluate(`el => el.tagName`); evalErr != nil || got != "H1" {
		t.Errorf("handle points at %v, %v", got, evalErr)
	}

	start = time.Now()
	client.WaitForTimeout(50 * time.Millisecond)
	if time.Since(start) < 50*time.Millisecond {
		t.Error("WaitForTimeout() returned early")
	}

	run(t,
		func() error { return client.Fill("#name", "crawler") },
		func() error { return client.Click("#send") },
		func() error { return client.WaitForSelector("#got") },
	)
	want(t, "submitted value", `"crawler"`, text("#got"))

	run(t,
		func() error { return client.Navigate(site.URL) },
		func() error { return client.Click("#next") },
		func() error { return client.WaitForSelector(`text=Second page`) },
	)
	want(t, "title after link", "Second", client.GetTitle)
	run(t, client.GoBack)
	want(t, "title after back", "Home", client.GetTitle)
	run(t, client.GoForward)
	want(t, "title after forward", "Second", client.GetTitle)
	eval(`document.title = 'changed'`)
	run(t, client.Reload)
	want(t, "title after reload", "Second", client.GetTitle)
}

func TestPlaywrightBrowser_TrackedFields(t *testing.T) {
	site := newSite(t)
	client := newPlaywright(t, crawlers.PlaywrightConfig{})

	for _, value := range []string{"", "new"} {
		for _, field := range []string{"#name", "#notes"} {
			goTo(t, client, site.URL+"/tracked")
			run(t, func() error { return client.Fill(field, value) })
			want(t, fmt.Sprintf("state of the page after Fill(%q, %q)", field, value), value,
				func() (string, error) { return client.GetText(field + "-state") })
		}
	}
}

func TestPlaywrightBrowser_CookieForCurrentSite(t *testing.T) {
	site := newSite(t)
	client := newPlaywright(t, crawlers.PlaywrightConfig{})

	if err := client.AddCookie("sid", "abc123", ""); err == nil {
		t.Error("AddCookie() without a domain should fail before the first visit")
	}
	goTo(t, client, site.URL+"/some/page")
	if err := client.AddCookie("sid", "abc123", ""); err != nil {
		t.Fatalf("AddCookie() without a domain error = %v", err)
	}
	goTo(t, client, site.URL+"/request")
	want(t, "cookie received by the server", "abc123", func() (string, error) { return client.GetText("#sid") })
}

func TestPlaywrightBrowser_CookiesAndHeaders(t *testing.T) {
	site := newSite(t)
	client := newPlaywright(t, crawlers.PlaywrightConfig{})

	if err := client.AddCookie("sid", "abc123", "127.0.0.1"); err != nil {
		t.Fatalf("AddCookie() error = %v", err)
	}
	run(t, func() error { return client.SetExtraHTTPHeaders(map[string]string{"X-Crawler": "golwarc"}) })
	goTo(t, client, site.URL+"/request")
	want(t, "cookie received by the server", "abc123", func() (string, error) { return client.GetText("#sid") })
	want(t, "header received by the server", "golwarc", func() (string, error) { return client.GetText("#header") })

	cookies, err := client.GetCookies()
	if err != nil || len(cookies) != 1 || cookies[0].Name != "sid" || cookies[0].Value != "abc123" {
		t.Errorf("GetCookies() = %+v, %v", cookies, err)
	}
}

func TestPlaywrightBrowser_Screenshots(t *testing.T) {
	site := newSite(t)
	client := newPlaywright(t, crawlers.PlaywrightConfig{})
	run(t, func() error { return client.SetViewportSize(640, 480) })
	goTo(t, client, site.URL)

	shot, err := client.ScreenshotBytes()
	if err != nil {
		t.Fatalf("ScreenshotBytes() error = %v", err)
	}
	if w, h := pngSize(t, shot); w != 640 || h != 480 {
		t.Errorf("ScreenshotBytes() is %dx%d, want 640x480", w, h)
	}
	path := filepath.Join(t.TempDir(), "shot.png")
	run(t, func() error { return client.Screenshot(path) })
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Screenshot() wrote no file: %v", err)
	}
	if w, h := pngSize(t, written); w != 640 || h != 480 {
		t.Errorf("Screenshot() file is %dx%d, want 640x480", w, h)
	}
}

func TestPlaywrightBrowser_FailuresAndTimeout(t *testing.T) {
	site := newSite(t)
	client := newPlaywright(t, crawlers.PlaywrightConfig{Timeout: 2 * time.Second})

	// An HTTP error status is a page like any other.
	goTo(t, client, site.URL+"/broken")
	want(t, "error page", "it broke", func() (string, error) { return client.GetText("#title") })

	timesOut := func(what string, op func() error) {
		t.Helper()
		start := time.Now()
		if err := op(); !errors.Is(err, playwright.ErrTimeout) {
			t.Errorf("%s error = %v, want a timeout", what, err)
		}
		if elapsed := time.Since(start); elapsed > 15*time.Second {
			t.Errorf("%s gave up after %v, want about 2s", what, elapsed)
		}
	}
	timesOut("Navigate() to a hanging page", func() error { return client.Navigate(site.URL + "/slow") })
	goTo(t, client, site.URL)
	timesOut("Click() on a missing element", func() error { return client.Click("#never") })

	// Extra pages follow the configured timeout too.
	page, err := client.NewPage()
	if err != nil {
		t.Fatalf("NewPage() error = %v", err)
	}
	timesOut("WaitFor() on a new page", func() error { return page.Locator("#never").WaitFor() })
	timesOut("Goto() on a new page", func() error { _, err := page.Goto(site.URL + "/slow"); return err })

	// Last, because Chrome's own error page interrupts a navigation started right after.
	if err := client.Navigate(deadURL()); err == nil || !strings.Contains(err.Error(), "ERR_CONNECTION_REFUSED") {
		t.Errorf("Navigate() to a dead server error = %v", err)
	}
}

// Playwright takes a limit of 0 as no limit, so a short timeout must not round down to it.
func TestPlaywrightBrowser_TimeoutBelowOneMillisecond(t *testing.T) {
	site := newSite(t)
	client := newPlaywright(t, crawlers.PlaywrightConfig{Timeout: 30}) // 30ns: the unit was forgotten

	done := make(chan error, 1)
	go func() { done <- client.Navigate(site.URL + "/slow") }()
	select {
	case err := <-done:
		if !errors.Is(err, playwright.ErrTimeout) {
			t.Errorf("Navigate() error = %v, want a timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Navigate() still waits after 5s, want a timeout")
	}
}

func TestNewPlaywrightClient_BadBrowserType(t *testing.T) {
	requireDriver(t)
	client, err := crawlers.NewPlaywrightClient(crawlers.PlaywrightConfig{BrowserType: "lynx"})
	if err != nil && strings.Contains(err.Error(), "please install the driver") {
		t.Skipf("Playwright not available (see TROUBLESHOOTING.md, Test Issues): %v", err)
	}
	if client != nil || err == nil || !strings.Contains(err.Error(), "unsupported browser type: lynx") {
		t.Errorf("NewPlaywrightClient() = %v, %v", client, err)
	}
}
