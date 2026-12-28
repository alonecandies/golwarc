package crawlers_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/crawlers"
	"github.com/tebeka/selenium"
)

// fakeWebDriver speaks enough of the W3C WebDriver protocol to test the client
// without a browser.
type fakeWebDriver struct {
	mu    sync.Mutex
	calls []string          // "METHOD path"
	body  map[string]string // last request body per call
	// reply maps a call to the JSON of its "value"; a missing entry means null.
	reply map[string]string
	// notFound makes the next n element lookups fail.
	notFound int
}

func (f *fakeWebDriver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := r.Method + " " + r.URL.Path
	body, _ := io.ReadAll(r.Body)
	f.calls = append(f.calls, call)
	f.body[call] = string(body)

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if call == "POST /session/s1/element" && f.notFound > 0 {
		f.notFound--
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"value":{"error":"no such element","message":"not there"}}`))
		return
	}
	value, ok := f.reply[call]
	if !ok {
		value = "null"
	}
	_, _ = w.Write([]byte(`{"value":` + value + `}`))
}

// sent decodes the last request body of a call.
func (f *fakeWebDriver) sent(t *testing.T, call string) map[string]interface{} {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.body[call]
	if !ok {
		t.Fatalf("%s was never called; got %v", call, f.calls)
	}
	out := map[string]interface{}{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("body of %s: %v", call, err)
		}
	}
	return out
}

const elementJSON = `{"element-6066-11e4-a52e-4f735466cecf":"e1"}`

func newSelenium(t *testing.T, cfg crawlers.SeleniumConfig) (*fakeWebDriver, *crawlers.SeleniumClient) {
	t.Helper()
	fake := &fakeWebDriver{body: map[string]string{}, reply: map[string]string{
		"POST /session": `{"sessionId":"s1","capabilities":{}}`,
	}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg.RemoteURL = srv.URL
	client, err := crawlers.NewSeleniumClient(cfg)
	if err != nil {
		t.Fatalf("NewSeleniumClient() error = %v", err)
	}
	return fake, client
}

func TestSeleniumClient_Capabilities(t *testing.T) {
	chromeOptions := func(t *testing.T, cfg crawlers.SeleniumConfig) interface{} {
		fake, _ := newSelenium(t, cfg)
		caps, _ := fake.sent(t, "POST /session")["desiredCapabilities"].(map[string]interface{})
		if caps["browserName"] != cfg.BrowserName {
			t.Errorf("browserName = %v", caps["browserName"])
		}
		return caps["goog:chromeOptions"]
	}

	got := chromeOptions(t, crawlers.SeleniumConfig{BrowserName: "chrome", Headless: true})
	want := map[string]interface{}{"args": []interface{}{"--headless", "--no-sandbox", "--disable-dev-shm-usage"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("headless chrome options = %v", got)
	}
	for _, cfg := range []crawlers.SeleniumConfig{
		{BrowserName: "chrome"},
		{BrowserName: "firefox", Headless: true},
	} {
		if got := chromeOptions(t, cfg); got != nil {
			t.Errorf("%+v sent chrome options %v", cfg, got)
		}
	}
}

func TestSeleniumClient_PageAndElements(t *testing.T) {
	fake, client := newSelenium(t, crawlers.SeleniumConfig{BrowserName: "chrome"})
	fake.reply["GET /session/s1/title"] = `"Home"`
	fake.reply["GET /session/s1/source"] = `"<html></html>"`
	fake.reply["GET /session/s1/url"] = `"https://example.com/a"`
	fake.reply["GET /session/s1/screenshot"] = `"cG5n"` // "png"
	fake.reply["POST /session/s1/element"] = elementJSON
	fake.reply["POST /session/s1/elements"] = "[" + elementJSON + "," + elementJSON + "]"
	fake.reply["GET /session/s1/element/e1/text"] = `"hello"`
	fake.reply["POST /session/s1/execute/sync"] = `3`

	if err := client.Navigate("https://example.com/a"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	if got := fake.sent(t, "POST /session/s1/url")["url"]; got != "https://example.com/a" {
		t.Errorf("navigated to %v", got)
	}
	for want, get := range map[string]func() (string, error){
		"Home": client.GetTitle, "<html></html>": client.GetPageSource, "https://example.com/a": client.GetCurrentURL,
	} {
		if got, err := get(); err != nil || got != want {
			t.Errorf("got %q, %v, want %q", got, err, want)
		}
	}
	if png, err := client.Screenshot(); err != nil || string(png) != "png" {
		t.Errorf("Screenshot() = %q, %v", png, err)
	}

	el, err := client.FindElement(selenium.ByCSSSelector, "#q")
	if err != nil {
		t.Fatalf("FindElement() error = %v", err)
	}
	lookup := fake.sent(t, "POST /session/s1/element")
	if lookup["using"] != "css selector" || lookup["value"] != "#q" {
		t.Errorf("lookup = %v", lookup)
	}
	if els, findErr := client.FindElements(selenium.ByCSSSelector, "a"); findErr != nil || len(els) != 2 {
		t.Errorf("FindElements() = %d elements, %v", len(els), findErr)
	}
	if text, textErr := client.GetText(el); textErr != nil || text != "hello" {
		t.Errorf("GetText() = %q, %v", text, textErr)
	}
	for _, op := range []func() error{
		func() error { return client.Click(el) },
		func() error { return client.SendKeys(el, "go") },
		func() error { return client.Clear(el) },
	} {
		if opErr := op(); opErr != nil {
			t.Fatal(opErr)
		}
	}
	fake.sent(t, "POST /session/s1/element/e1/click")
	fake.sent(t, "POST /session/s1/element/e1/clear")
	if got := fake.sent(t, "POST /session/s1/element/e1/value")["text"]; got != "go" {
		t.Errorf("typed %v", got)
	}

	res, err := client.ExecuteScript("return arguments[0]", []interface{}{"x"})
	if err != nil || res != float64(3) {
		t.Errorf("ExecuteScript() = %v, %v", res, err)
	}
	script := fake.sent(t, "POST /session/s1/execute/sync")
	if script["script"] != "return arguments[0]" || !reflect.DeepEqual(script["args"], []interface{}{"x"}) {
		t.Errorf("script request = %v", script)
	}
}

func TestSeleniumClient_WindowFrameAndCookies(t *testing.T) {
	fake, client := newSelenium(t, crawlers.SeleniumConfig{BrowserName: "chrome"})
	fake.reply["GET /session/s1/cookie"] = `[{"name":"sid","value":"1"}]`
	fake.reply["POST /session/s1/element"] = elementJSON // frames are looked up by id

	for _, op := range []func() error{
		client.Back, client.Forward, client.Refresh, client.MaximizeWindow,
		client.SwitchToDefaultContent, client.DeleteAllCookies,
		func() error { return client.SwitchToFrame("f") },
		func() error { return client.SetWindowSize(800, 600) },
		func() error { return client.AddCookie(&selenium.Cookie{Name: "n", Value: "v"}) },
	} {
		if err := op(); err != nil {
			t.Fatal(err)
		}
	}
	for _, call := range []string{"back", "forward", "refresh", "window/maximize"} {
		fake.sent(t, "POST /session/s1/"+call)
	}
	fake.sent(t, "DELETE /session/s1/cookie")
	fake.sent(t, "POST /session/s1/frame")
	size := fake.sent(t, "POST /session/s1/window/rect")
	if size["width"] != float64(800) || size["height"] != float64(600) {
		t.Errorf("window size = %v", size)
	}
	cookie, _ := fake.sent(t, "POST /session/s1/cookie")["cookie"].(map[string]interface{})
	if cookie["name"] != "n" || cookie["value"] != "v" {
		t.Errorf("cookie = %v", cookie)
	}
	cookies, err := client.GetCookies()
	if err != nil || len(cookies) != 1 || cookies[0].Name != "sid" {
		t.Errorf("GetCookies() = %v, %v", cookies, err)
	}
}

func TestSeleniumClient_WaitForElement(t *testing.T) {
	fake, client := newSelenium(t, crawlers.SeleniumConfig{BrowserName: "chrome"})
	fake.reply["POST /session/s1/element"] = elementJSON
	setNotFound := func(n int) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.notFound = n
	}

	setNotFound(2)
	if _, err := client.WaitForElement(selenium.ByCSSSelector, "#late", 10*time.Second); err != nil {
		t.Fatalf("WaitForElement() should retry until the element appears: %v", err)
	}

	setNotFound(1 << 20)
	start := time.Now()
	_, err := client.WaitForElement(selenium.ByCSSSelector, "#never", 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timeout waiting for element") {
		t.Errorf("error = %v, want a timeout", err)
	}
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond || elapsed > 5*time.Second {
		t.Errorf("gave up after %v, want about 300ms", elapsed)
	}
}

func TestSeleniumClient_ErrorsAndClose(t *testing.T) {
	fake, client := newSelenium(t, crawlers.SeleniumConfig{BrowserName: "chrome"})
	fake.notFound = 1
	if _, err := client.FindElement(selenium.ByID, "nope"); err == nil || !strings.Contains(err.Error(), "no such element") {
		t.Errorf("FindElement() error = %v, want the driver's error", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	fake.sent(t, "DELETE /session/s1") // the remote session must be released
}

func TestNewSeleniumClient_RemoteFailure(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	_, err := crawlers.NewSeleniumClient(crawlers.SeleniumConfig{BrowserName: "chrome", RemoteURL: srv.URL})
	if err == nil || !strings.Contains(err.Error(), "failed to create remote driver") {
		t.Errorf("remote error = %v", err)
	}
}

// The chromedp client starts Chrome lazily, on the first action. These tests
// never let an action run on a live context, so no browser is launched.
func TestPuppeteerClient_TimeoutAndClose(t *testing.T) {
	client, err := crawlers.NewPuppeteerClient(crawlers.PuppeteerConfig{Headless: true, Timeout: time.Minute})
	if err != nil {
		t.Fatalf("NewPuppeteerClient() error = %v", err)
	}
	deadline, ok := client.GetContext().Deadline()
	if left := time.Until(deadline); !ok || left > time.Minute || left < 50*time.Second {
		t.Errorf("deadline = %v (set %v), want about 1m from now", left, ok)
	}
	if err = client.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if client.GetContext().Err() == nil {
		t.Fatal("Close() must cancel the browser context")
	}
	if err = client.Navigate("about:blank"); err == nil {
		t.Error("Navigate() after Close() should fail")
	}

	def, err := crawlers.NewDefaultPuppeteerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer def.Close()
	deadline, ok = def.GetContext().Deadline()
	if left := time.Until(deadline); !ok || left > 30*time.Second || left < 20*time.Second {
		t.Errorf("default deadline = %v (set %v), want about 30s", left, ok)
	}

	expired, err := crawlers.NewPuppeteerClient(crawlers.PuppeteerConfig{Timeout: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	defer expired.Close()
	<-expired.GetContext().Done()
	if err := expired.Navigate("about:blank"); err == nil {
		t.Error("Navigate() past the timeout should fail")
	}
}

func TestNewPlaywrightClient_DriverMissing(t *testing.T) {
	t.Setenv("PLAYWRIGHT_DRIVER_PATH", t.TempDir())
	client, err := crawlers.NewPlaywrightClient(crawlers.PlaywrightConfig{})
	if client != nil || err == nil || !strings.Contains(err.Error(), "failed to start Playwright") {
		t.Errorf("NewPlaywrightClient() = %v, %v, want a start error", client, err)
	}
}
