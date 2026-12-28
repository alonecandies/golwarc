package crawlers_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/crawlers"
)

func newFerret(t *testing.T) *crawlers.FerretClient {
	t.Helper()
	client, err := crawlers.NewDefaultFerretClient()
	if err != nil {
		t.Fatalf("NewDefaultFerretClient() error = %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func decodeFerret(t *testing.T, raw []byte, err error, dest interface{}) {
	t.Helper()
	if err != nil {
		t.Fatalf("query failed: %v", err)
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		t.Fatalf("result %s is not the expected JSON: %v", raw, err)
	}
}

func TestFerretClient_ExecuteWithParams_BindsValues(t *testing.T) {
	// Quotes and FQL syntax in a parameter must stay data.
	value := `x" RETURN "injected`
	raw, err := newFerret(t).ExecuteWithParams(`RETURN [@s, @n + 1]`, map[string]interface{}{"s": value, "n": 41})

	var got []interface{}
	decodeFerret(t, raw, err, &got)
	if len(got) != 2 || got[0] != value || got[1] != float64(42) {
		t.Errorf("result = %v, want [%q 42]", got, value)
	}
}

func TestFerretClient_Errors(t *testing.T) {
	client := newFerret(t)

	if _, err := client.Execute(`RETURN (`); err == nil || !strings.Contains(err.Error(), "failed to compile query") {
		t.Errorf("Execute(bad syntax) error = %v, want a compile error", err)
	}
	if _, err := client.Execute(`RETURN 1 / 0`); err == nil || !strings.Contains(err.Error(), "failed to execute query") {
		t.Errorf("Execute(divide by zero) error = %v, want a runtime error", err)
	}
	if _, err := client.ExecuteWithParams(`RETURN @missing`, nil); err == nil {
		t.Error("ExecuteWithParams without the required parameter should fail")
	}
}

const ferretPage = `<html><body>
<h1 data-id="42">Fruit</h1>
<a href="/a">A</a> <a href="/b">B</a>
<table id="prices"><tr><th>Name</th><th>Price</th></tr><tr><td>Tea</td><td>3</td></tr></table>
<article><h2>News</h2><a href="/news">more</a><p>Short</p></article>
<div class="product">
	<b class="product-name">Cup</b><i class="product-price">$5</i>
	<span class="product-image"><img src="/cup.png"></span>
</div>
</body></html>`

// ferretSite serves ferretPage on every path but /missing. It returns its URL
// and a function that tells which path was requested last.
func ferretSite(t *testing.T) (url string, lastPath func() string) {
	t.Helper()
	var path atomic.Value
	path.Store("")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, ferretPage)
	}))
	t.Cleanup(server.Close)
	return server.URL, func() string { return path.Load().(string) }
}

func TestFerretClient_HTMLHelpers(t *testing.T) {
	url, _ := ferretSite(t)
	client := newFerret(t)

	for name, tt := range map[string]struct {
		run  func() ([]byte, error)
		want string
	}{
		"links": {
			func() ([]byte, error) { return client.ExtractLinks(url) },
			`["/a", "/b", "/news"]`,
		},
		"text": {
			func() ([]byte, error) { return client.ExtractText(url, "td") },
			`["Tea", "3"]`,
		},
		"text, quotes in the selector": {
			func() ([]byte, error) { return client.ExtractText(url, `a[href="/b"]`) },
			`["B"]`,
		},
		"attributes": {
			func() ([]byte, error) { return client.ExtractAttributes(url, "a", "href") },
			`["/a", "/b", "/news"]`,
		},
		"attributes, dash in the name": {
			func() ([]byte, error) { return client.ExtractAttributes(url, "h1", "data-id") },
			`["42"]`,
		},
		"table": {
			func() ([]byte, error) { return client.ScrapeTable(url, "#prices") },
			`[["Name", "Price"], ["Tea", "3"]]`,
		},
		"articles": {
			func() ([]byte, error) { return client.ExampleExtractArticles(url) },
			`[{"title": "News", "url": "/news", "summary": "Short"}]`,
		},
		"products": {
			func() ([]byte, error) { return client.ExampleExtractProducts(url) },
			`[{"name": "Cup", "price": "$5", "imageUrl": "/cup.png"}]`,
		},
		"parsed HTML": {
			func() ([]byte, error) {
				return client.ParseHTML("<p class=\"x\">it's \"quoted\"</p>\n<p>b</p>", `RETURN ELEMENT(doc, "p.x").innerText`)
			},
			`"it's \"quoted\""`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := tt.run()
			var got, want interface{}
			decodeFerret(t, raw, err, &got)
			decodeFerret(t, []byte(tt.want), nil, &want)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("result = %s, want %s", raw, tt.want)
			}
		})
	}
}

func TestFerretClient_LoadDocument(t *testing.T) {
	url, _ := ferretSite(t)
	client := newFerret(t)

	raw, err := client.LoadDocument(url)
	var html string
	decodeFerret(t, raw, err, &html)
	if !strings.Contains(html, `<h1 data-id="42">Fruit</h1>`) {
		t.Errorf("document = %q, want the page", html)
	}
	if _, err := client.LoadDocument(url + "/missing"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("LoadDocument(missing page) error = %v, want the 404", err)
	}
}

func TestFerretClient_DecodesCharset(t *testing.T) {
	client := newFerret(t)
	for name, page := range charsetPages {
		t.Run(name, func(t *testing.T) {
			raw, err := client.ExtractText(serveCharsetPage(t, name), "p")
			var got []string
			decodeFerret(t, raw, err, &got)
			if len(got) != 1 || got[0] != page.text {
				t.Errorf("ExtractText() = %q, want %q", got, page.text)
			}
		})
	}
}

// With this option the driver converts the page itself, so it must get the original.
func TestFerretClient_CharsetOption(t *testing.T) {
	const page = "named in the page"
	raw, err := newFerret(t).ExecuteWithParams(
		`RETURN ELEMENT(DOCUMENT(@url, {charset: "windows-1251"}), "p").innerText`,
		map[string]interface{}{"url": serveCharsetPage(t, page)})
	var got string
	decodeFerret(t, raw, err, &got)
	if got != charsetPages[page].text {
		t.Errorf("text = %q, want %q", got, charsetPages[page].text)
	}
}

func TestFerretClient_FailingSite(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	for retries, want := range map[int]int32{0: 1, 1: 2} {
		client, err := crawlers.NewFerretClient(crawlers.FerretConfig{MaxRetries: retries})
		if err != nil {
			t.Fatalf("NewFerretClient() error = %v", err)
		}
		requests.Store(0)
		if _, err := client.ExtractLinks(server.URL); err == nil || !strings.Contains(err.Error(), "503") {
			t.Errorf("ExtractLinks() error = %v, want the 503", err)
		}
		if got := requests.Load(); got != want {
			t.Errorf("requests with MaxRetries %d = %d, want %d", retries, got, want)
		}
	}
}

func TestFerretClient_Timeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer server.Close()

	client, err := crawlers.NewFerretClient(crawlers.FerretConfig{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewFerretClient() error = %v", err)
	}
	if _, err := client.ExtractLinks(server.URL); err == nil {
		t.Error("ExtractLinks() error = nil, want the configured timeout")
	}
}

// A crawler passes on URLs it found in pages, so they must never run as FQL.
func TestFerretClient_URLStaysData(t *testing.T) {
	url, lastPath := ferretSite(t)
	path := `/" + "x`
	if _, err := newFerret(t).LoadDocument(url + path); err != nil {
		t.Fatalf("LoadDocument() error = %v", err)
	}
	if got := lastPath(); got != path {
		t.Errorf("requested path = %q, want %q", got, path)
	}
}

func TestFerretClient_UseCDP(t *testing.T) {
	url, lastPath := ferretSite(t)
	client, err := crawlers.NewFerretClient(crawlers.FerretConfig{UseCDP: true})
	if err != nil {
		t.Fatalf("NewFerretClient() error = %v", err)
	}
	defer client.Close()

	// The timeout of 0 stops the driver before it connects to its fixed port 9222,
	// where the developer's own browser may listen.
	_, err = client.Execute(`RETURN DOCUMENT("` + url + `", {timeout: 0})`)
	if err == nil || !strings.Contains(err.Error(), "initialize driver") || lastPath() != "" {
		t.Errorf("error = %v, requested path = %q, want the browser driver to be used", err, lastPath())
	}
}
