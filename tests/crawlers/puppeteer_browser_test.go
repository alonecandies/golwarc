package crawlers_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/crawlers"
	"github.com/chromedp/chromedp"
)

// chromeEnv names the binary the chromedp tests drive. They never fall back to
// a browser installed on the machine.
const chromeEnv = "GOLWARC_CHROME_PATH"

func newPuppeteer(t *testing.T, timeout time.Duration) *crawlers.PuppeteerClient {
	t.Helper()
	path := os.Getenv(chromeEnv)
	if path == "" {
		t.Skipf("Chrome not available: set %s to a Chrome or headless-shell binary (see TROUBLESHOOTING.md, Test Issues)", chromeEnv)
	}
	client, err := crawlers.NewPuppeteerClient(crawlers.PuppeteerConfig{Headless: true, Timeout: timeout, ExecPath: path})
	if err != nil {
		t.Fatalf("NewPuppeteerClient() error = %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// visit opens a page, failing the test if that does not work.
func visit(t *testing.T, client *crawlers.PuppeteerClient, url string) {
	t.Helper()
	if err := client.Navigate(url); err != nil {
		t.Fatalf("Navigate(%s) error = %v", url, err)
	}
}

func want(t *testing.T, what, expected string, get func() (string, error)) {
	t.Helper()
	if got, err := get(); err != nil || got != expected {
		t.Errorf("%s = %q, %v, want %q", what, got, err, expected)
	}
}

func TestPuppeteerBrowser_ReadPage(t *testing.T) {
	site := newSite(t)
	client := newPuppeteer(t, time.Minute)
	visit(t, client, site.URL)

	text := func(sel string) func() (string, error) {
		return func() (string, error) { return client.GetText(sel) }
	}
	want(t, "title", "Home", client.GetTitle)
	want(t, "location", site.URL+"/", client.GetLocation)
	want(t, "heading", "Hello crawler", text("#title"))
	want(t, "attribute", "42", func() (string, error) { return client.GetAttribute("#next", "data-id") })
	want(t, "missing attribute", "", func() (string, error) { return client.GetAttribute("#next", "data-none") })
	want(t, "outer HTML", `<h1 id="title">Hello crawler</h1>`, func() (string, error) { return client.GetHTML("#title") })
	want(t, "inner HTML", "Hello crawler", func() (string, error) { return client.GetInnerHTML("#title") })

	// The selector quotes an attribute value, as CSS selectors often do.
	items, err := client.QuerySelectorAll(`li[data-kind='b']`)
	if wantItems := []string{`<li class="item" data-kind="b">two</li>`}; err != nil || !reflect.DeepEqual(items, wantItems) {
		t.Errorf("QuerySelectorAll() = %q, %v, want %q", items, err, wantItems)
	}
	if items, err = client.QuerySelectorAll(".item"); err != nil || len(items) != 2 {
		t.Errorf("QuerySelectorAll(.item) = %q, %v, want 2 elements", items, err)
	}
}

func TestPuppeteerBrowser_Interact(t *testing.T) {
	site := newSite(t)
	client := newPuppeteer(t, time.Minute)
	visit(t, client, site.URL)

	steps := func(ops ...func() error) {
		t.Helper()
		for i, op := range ops {
			if err := op(); err != nil {
				t.Fatalf("step %d error = %v", i, err)
			}
		}
	}
	eval := func(script string) interface{} {
		t.Helper()
		var res interface{}
		if err := client.Evaluate(script, &res); err != nil {
			t.Fatalf("Evaluate(%s) error = %v", script, err)
		}
		return res
	}
	value := `document.getElementById('name').value`

	steps(
		func() error { return client.WaitVisible("#late") },
		func() error { return client.WaitReady("#late") },
		func() error { return client.WaitNotPresent("#gone") },
		func() error { return client.Sleep(10 * time.Millisecond) },
		func() error { return client.Click("#count") },
		func() error { return client.Click("#count") },
	)
	want(t, "click count", "2", func() (string, error) { return client.GetText("#count") })

	steps(func() error { return client.Focus("#name") })
	if eval(`window.focused === true`) != true {
		t.Error("Focus() did not focus the input")
	}
	steps(func() error { return client.SendKeys("#name", "gopher") })
	want(t, "echo of typed text", "gopher", func() (string, error) { return client.GetText("#echo") })
	steps(func() error { return client.Blur("#name") })
	if eval(`window.blurred === true`) != true {
		t.Error("Blur() did not blur the input")
	}
	// A page listening for input has to hear about the field being emptied.
	echo := `document.getElementById('echo').textContent`
	steps(func() error { return client.Clear("#name") })
	if got := eval(echo); got != "" {
		t.Errorf("echo after Clear() = %v", got)
	}
	if got := eval(value); got != "" {
		t.Errorf("after Clear() value = %v", got)
	}
	steps(
		func() error { return client.SendKeys("#notes", "draft") },
		func() error { return client.Clear("#notes") },
	)
	if got := eval(`document.getElementById('notes').value`); got != "" {
		t.Errorf("textarea after Clear() = %v", got)
	}
	steps(
		func() error { return client.SetValue("#name", "temporary") },
		func() error { return client.SetValue("#name", "") },
	)
	if got := eval(value); got != "" {
		t.Errorf(`after SetValue("") value = %v`, got)
	}
	if got := eval(echo); got != "" {
		t.Errorf(`echo after SetValue("") = %v`, got)
	}
	// Some fields cannot be empty and go back to their default.
	steps(func() error { return client.Clear("#volume") })
	if got := eval(`document.getElementById('volume').value`); got != "50" {
		t.Errorf("range after Clear() = %v", got)
	}
	if err := client.Clear("#title"); err == nil {
		t.Error("Clear() of a heading should fail")
	}
	steps(func() error { return client.SetValue("#name", "set directly") })
	if got := eval(value); got != "set directly" {
		t.Errorf("after SetValue() value = %v", got)
	}

	var sum int
	if err := client.EvaluateWithArgs(`6 * 7`, &sum); err != nil || sum != 42 {
		t.Errorf("EvaluateWithArgs() = %d, %v", sum, err)
	}
	if err := client.Run(chromedp.Evaluate(`1 + 1`, &sum)); err != nil || sum != 2 {
		t.Errorf("Run() = %d, %v", sum, err)
	}
	if err := client.Evaluate(`throw new Error('boom')`, &sum); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Evaluate() of a throwing script error = %v", err)
	}

	steps(func() error { return client.ScrollTo("#bottom") })
	if eval(`window.scrollY > 1000`) != true {
		t.Error("ScrollTo() did not scroll")
	}

	steps(
		func() error { return client.Submit("#name") },
		func() error { return client.WaitVisible("#got") },
	)
	want(t, "submitted value", `"set directly"`, func() (string, error) { return client.GetText("#got") })

	steps(
		func() error { return client.Navigate(site.URL) },
		func() error { return client.Click("#next") },
		func() error { return client.WaitVisible(`//h1[text()="Second page"]`) },
	)
	want(t, "title after link", "Second", client.GetTitle)

	eval(`document.title = 'changed'`)
	steps(client.Reload)
	want(t, "title after reload", "Second", client.GetTitle)
}

func TestPuppeteerBrowser_EvaluateWithArgs(t *testing.T) {
	client := newPuppeteer(t, time.Minute)

	// chromedp leaves empty values out of the arguments of its own calls.
	args := []interface{}{
		"", nil, []interface{}{}, map[string]interface{}{}, false, 1.5, "it's \"quoted\"\n",
		map[string]interface{}{"list": []interface{}{"a", nil}},
	}
	script := `(...args) => args.map(arg => arg === undefined ? 'missing' : arg) // all of them`
	var got []interface{}
	if err := client.EvaluateWithArgs(script, &got, args...); err != nil || !reflect.DeepEqual(got, args) {
		t.Errorf("EvaluateWithArgs() = %#v, %v, want %#v", got, err, args)
	}

	var sum int
	if err := client.EvaluateWithArgs(`function add(a, b) { return a + b }`, &sum, 40, 2); err != nil || sum != 42 {
		t.Errorf("EvaluateWithArgs() of a named function = %d, %v", sum, err)
	}
	if err := client.EvaluateWithArgs(`6 * 7`, &sum, 1); err == nil {
		t.Error("EvaluateWithArgs() of a script that cannot take the argument should fail")
	}
	if err := client.EvaluateWithArgs(`a => a`, nil, func() {}); err == nil {
		t.Error("EvaluateWithArgs() with an argument that JSON cannot hold should fail")
	}
}

func TestPuppeteerBrowser_TrackedFields(t *testing.T) {
	site := newSite(t)
	client := newPuppeteer(t, time.Minute)

	for _, tt := range []struct {
		name, want string
		set        func(selector string) error
	}{
		{"Clear()", "", client.Clear},
		{`SetValue("")`, "", func(selector string) error { return client.SetValue(selector, "") }},
		{`SetValue("new")`, "new", func(selector string) error { return client.SetValue(selector, "new") }},
	} {
		for _, field := range []string{"#name", "#notes"} {
			visit(t, client, site.URL+"/tracked")
			if err := tt.set(field); err != nil {
				t.Fatalf("%s of %s error = %v", tt.name, field, err)
			}
			want(t, "state of the page after "+tt.name+" of "+field, tt.want, func() (state string, err error) {
				err = client.Evaluate(`document.querySelector('`+field+`-state').textContent`, &state)
				return state, err
			})
		}
	}
}

func TestPuppeteerBrowser_Cookies(t *testing.T) {
	site := newSite(t)
	client := newPuppeteer(t, time.Minute)

	// Set before the first visit, as a crawler restoring a session would.
	if err := client.AddCookie("sid", `abc123`, "127.0.0.1"); err != nil {
		t.Fatalf("AddCookie() error = %v", err)
	}
	visit(t, client, site.URL+"/request")
	want(t, "cookie received by the server", `abc123`, func() (string, error) { return client.GetText("#sid") })

	if err := client.AddCookie("bad name;", "v", "127.0.0.1"); err == nil {
		t.Error("AddCookie() should report a cookie the browser rejects")
	}
}

func TestPuppeteerBrowser_CookieForCurrentSite(t *testing.T) {
	site := newSite(t)
	client := newPuppeteer(t, time.Minute)

	if err := client.AddCookie("sid", "abc123", ""); err == nil {
		t.Error("AddCookie() without a domain should fail before the first visit")
	}
	visit(t, client, site.URL+"/some/page")
	if err := client.AddCookie("sid", "abc123", ""); err != nil {
		t.Fatalf("AddCookie() without a domain error = %v", err)
	}
	visit(t, client, site.URL+"/request")
	want(t, "cookie received by the server", "abc123", func() (string, error) { return client.GetText("#sid") })
}

func TestPuppeteerBrowser_Screenshots(t *testing.T) {
	site := newSite(t)
	client := newPuppeteer(t, time.Minute)
	if err := client.SetViewport(640, 480); err != nil {
		t.Fatalf("SetViewport() error = %v", err)
	}
	visit(t, client, site.URL)

	shot, err := client.ScreenshotBytes()
	if err != nil {
		t.Fatalf("ScreenshotBytes() error = %v", err)
	}
	if w, h := pngSize(t, shot); w != 640 || h != 480 {
		t.Errorf("ScreenshotBytes() is %dx%d, want the 640x480 viewport", w, h)
	}

	path := filepath.Join(t.TempDir(), "shot.png")
	if err = client.Screenshot(path); err != nil {
		t.Fatalf("Screenshot() error = %v", err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Screenshot() wrote no file: %v", err)
	}
	if w, h := pngSize(t, written); w != 640 || h != 480 {
		t.Errorf("Screenshot() file is %dx%d, want 640x480", w, h)
	}
	if err = client.Screenshot(filepath.Join(t.TempDir(), "missing", "shot.png")); err == nil {
		t.Error("Screenshot() into a missing directory should fail")
	}
	if err = client.Screenshot(""); err != nil {
		t.Errorf("Screenshot(\"\") error = %v", err)
	}

	full, err := client.FullScreenshot()
	if err != nil {
		t.Fatalf("FullScreenshot() error = %v", err)
	}
	if _, h := pngSize(t, full); h <= 3000 {
		t.Errorf("FullScreenshot() height = %d, want the whole page", h)
	}
}

func TestPuppeteerBrowser_FailuresAndTimeout(t *testing.T) {
	site := newSite(t)
	client := newPuppeteer(t, time.Minute)

	if err := client.Navigate(deadURL()); err == nil || !strings.Contains(err.Error(), "ERR_CONNECTION_REFUSED") {
		t.Errorf("Navigate() to a dead server error = %v", err)
	}
	// An HTTP error status is a page like any other.
	visit(t, client, site.URL+"/broken")
	want(t, "error page", "it broke", func() (string, error) { return client.GetText("#title") })

	// The timeout is the client's whole lifetime, so it includes starting Chrome.
	short := newPuppeteer(t, 10*time.Second)
	visit(t, short, site.URL)
	start := time.Now()
	if err := short.Navigate(site.URL + "/slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Navigate() to a hanging page error = %v, want a deadline", err)
	}
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Errorf("gave up after %v", elapsed)
	}

	broken, err := crawlers.NewPuppeteerClient(crawlers.PuppeteerConfig{ExecPath: filepath.Join(t.TempDir(), "no-chrome")})
	if err != nil {
		t.Fatal(err)
	}
	if err = broken.Navigate(site.URL); err == nil || !strings.Contains(err.Error(), "no-chrome") {
		t.Errorf("Navigate() with a missing binary error = %v", err)
	}
	_ = broken.Close()
}

func TestPuppeteerClient_CloseTwice(t *testing.T) {
	// No action runs, so no browser is needed.
	client, err := crawlers.NewPuppeteerClient(crawlers.PuppeteerConfig{Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() {
		_ = client.Close()
		closed <- client.Close()
	}()
	select {
	case err = <-closed:
		if err != nil {
			t.Errorf("second Close() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second Close() hangs")
	}
}
