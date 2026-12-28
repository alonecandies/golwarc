package crawlers_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/alonecandies/golwarc/crawlers"
)

// =============================================================================
// Soup Client Tests
// =============================================================================

func TestNewSoupClient(t *testing.T) {
	tests := []struct {
		name   string
		config crawlers.SoupConfig
	}{
		{
			name: "with custom config",
			config: crawlers.SoupConfig{
				UserAgent: "CustomBot/1.0",
				Timeout:   10 * time.Second,
			},
		},
		{
			name: "with empty user agent (uses default)",
			config: crawlers.SoupConfig{
				Timeout: 15 * time.Second,
			},
		},
		{
			name: "with zero timeout (uses default)",
			config: crawlers.SoupConfig{
				UserAgent: "TestBot/1.0",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := crawlers.NewSoupClient(tt.config)
			if client == nil {
				t.Fatal("NewSoupClient() returned nil")
			}
		})
	}
}

func TestNewDefaultSoupClient(t *testing.T) {
	client := crawlers.NewDefaultSoupClient()
	if client == nil {
		t.Fatal("NewDefaultSoupClient() returned nil")
	}
}

func TestSoupClient_Get_Integration(t *testing.T) {
	client := crawlers.NewDefaultSoupClient()

	_, err := client.Get("https://example.com")
	if err != nil {
		t.Skip("Network not available:", err)
	}
}

func TestSoupClient_GetWithHeaders_Integration(t *testing.T) {
	client := crawlers.NewDefaultSoupClient()

	headers := map[string]string{
		"X-Custom-Header": "test-value",
	}

	_, err := client.GetWithHeaders("https://example.com", headers)
	if err != nil {
		t.Skip("Network not available:", err)
	}
}

func TestSoupClient_Post_Integration(t *testing.T) {
	client := crawlers.NewDefaultSoupClient()

	data := map[string]string{
		"key": "value",
	}

	_, err := client.Post("https://httpbin.org/post", data)
	if err != nil {
		t.Skip("Network not available:", err)
	}
}

// headerEcho serves a page that shows the value a request has for one header
func headerEcho(t *testing.T, header string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "<p>%s</p>", r.Header.Get(header))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestSoupClient_HeadersAreSentOnce(t *testing.T) {
	url := headerEcho(t, "Authorization")
	client := crawlers.NewDefaultSoupClient()

	doc, err := client.GetWithHeaders(url, map[string]string{"Authorization": "Bearer secret"})
	if err != nil {
		t.Fatalf("GetWithHeaders() error = %v", err)
	}
	if got := doc.Find("p").Text(); got != "Bearer secret" {
		t.Errorf("GetWithHeaders() sent Authorization %q, want %q", got, "Bearer secret")
	}

	for name, next := range map[string]*crawlers.SoupClient{
		"same client":    client,
		"another client": crawlers.NewDefaultSoupClient(),
	} {
		doc, err := next.Get(url)
		if err != nil {
			t.Fatalf("Get() error = %v", err)
		}
		if got := doc.Find("p").Text(); got != "" {
			t.Errorf("%s: a later Get() sent Authorization %q", name, got)
		}
	}
}

func TestSoupClient_UserAgentPerClient(t *testing.T) {
	url := headerEcho(t, "User-Agent")
	first := crawlers.NewSoupClient(crawlers.SoupConfig{UserAgent: "First/1.0"})
	second := crawlers.NewSoupClient(crawlers.SoupConfig{UserAgent: "Second/1.0"})

	for want, client := range map[string]*crawlers.SoupClient{"First/1.0": first, "Second/1.0": second} {
		doc, err := client.Get(url)
		if err != nil {
			t.Fatalf("Get() error = %v", err)
		}
		if got := doc.Find("p").Text(); got != want {
			t.Errorf("Get() sent User-Agent %q, want %q", got, want)
		}
	}
}

func TestSoupClient_GetWithHeaders_Concurrent(t *testing.T) {
	url := headerEcho(t, "X-Request")
	client := crawlers.NewDefaultSoupClient()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(want string) {
			defer wg.Done()
			doc, err := client.GetWithHeaders(url, map[string]string{"X-Request": want})
			if err != nil {
				t.Errorf("GetWithHeaders() error = %v", err)
				return
			}
			if got := doc.Find("p").Text(); got != want {
				t.Errorf("request %s was sent with X-Request %q", want, got)
			}
		}(strconv.Itoa(i))
	}
	wg.Wait()
}

// charsetPages hold text in several encodings, with and without a word about it.
var charsetPages = map[string]struct{ contentType, body, text string }{
	"named in the header":       {"text/html; charset=iso-8859-1", "<p>caf\xe9</p>", "café"},
	"named in the page":         {"text/html", "<meta charset=windows-1251><p>\xcf\xf0\xe8\xe2\xe5\xf2</p>", "Привет"},
	"named in the page, 7 bits": {"text/html", "<meta charset=iso-2022-jp><p>\x1b$BF|K\\\x1b(B</p>", "日本"},
	"UTF-8":                     {"text/html; charset=utf-8", "<p>café</p>", "café"},
	"UTF-8, not named and late": {"text/html", "<!--" + strings.Repeat("x", 1024) + "--><p>café</p>", "café"},
	"UTF-8, one character cut":  {"text/html", "<!--" + strings.Repeat("x", 1024) + "--><p>café 5 \xe2\x82</p>", "café 5 \uFFFD"},
	"not named, not UTF-8":      {"text/html", "<!--" + strings.Repeat("x", 1024) + "--><p>caf\xe9</p>", "café"},
}

// serveCharsetPage serves one of the charsetPages and returns its URL.
func serveCharsetPage(t *testing.T, name string) string {
	t.Helper()
	page := charsetPages[name]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", page.contentType)
		_, _ = io.WriteString(w, page.body)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestSoupClient_Get_DecodesCharset(t *testing.T) {
	for name, page := range charsetPages {
		t.Run(name, func(t *testing.T) {
			doc, err := crawlers.NewDefaultSoupClient().Get(serveCharsetPage(t, name))
			if err != nil {
				t.Fatalf("Get() error = %v", err)
			}
			if got := doc.Find("p").Text(); got != page.text {
				t.Errorf("Get() text = %q, want %q", got, page.text)
			}
		})
	}
}

func TestSoupClient_Post(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/empty" {
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
		fmt.Fprintf(w, "<i>%s %s</i><b>%s</b><p>%s</p><u>%s</u><a>caf\xe9</a>",
			r.Method, r.Header.Get("Content-Type"), r.URL.RawQuery, body, r.UserAgent())
	}))
	defer server.Close()
	client := crawlers.NewSoupClient(crawlers.SoupConfig{UserAgent: "PostBot/1.0"})

	doc, err := client.Post(server.URL+"/login?next=home", map[string]string{"user": "ann", "password": "a&b=c"})
	if err != nil {
		t.Fatalf("Post() error = %v", err)
	}
	for tag, want := range map[string]string{
		"i": "POST application/x-www-form-urlencoded",
		"b": "next=home", // the form data would end up in the server's access log
		"p": "password=a%26b%3Dc&user=ann",
		"u": "PostBot/1.0",
		"a": "café",
	} {
		if got := doc.Find(tag).Text(); got != want {
			t.Errorf("Post() response <%s> = %q, want %q", tag, got, want)
		}
	}

	if _, err := client.Post(server.URL+"/empty", nil); err != nil {
		t.Errorf("Post() with an empty response error = %v", err)
	}
}

func TestSoupClient_Get_Timeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
			w.Write([]byte("<p>late</p>"))
		}
	}))
	defer server.Close()

	client := crawlers.NewSoupClient(crawlers.SoupConfig{Timeout: 50 * time.Millisecond})
	if _, err := client.Get(server.URL); err == nil {
		t.Error("Get() error = nil, want the configured timeout")
	}
}

// =============================================================================
// Spider Tests
// =============================================================================

func TestNewSpider(t *testing.T) {
	tests := []struct {
		name   string
		config crawlers.SpiderConfig
	}{
		{
			name: "with custom config",
			config: crawlers.SpiderConfig{
				MaxDepth:    5,
				Concurrency: 10,
				UserAgent:   "TestSpider/1.0",
				Delay:       2 * time.Second,
				Timeout:     60 * time.Second,
			},
		},
		{
			name:   "with defaults",
			config: crawlers.SpiderConfig{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spider := crawlers.NewSpider(tt.config)
			if spider == nil {
				t.Fatal("NewSpider() returned nil")
			}
		})
	}
}

func TestNewDefaultSpider(t *testing.T) {
	spider := crawlers.NewDefaultSpider()
	if spider == nil {
		t.Fatal("NewDefaultSpider() returned nil")
	}
}

func TestSpider_SetMaxDepth(t *testing.T) {
	spider := crawlers.NewDefaultSpider()
	spider.SetMaxDepth(10)
	// No way to verify directly, but ensures no panic
}

func TestSpider_SetConcurrency(t *testing.T) {
	spider := crawlers.NewDefaultSpider()
	spider.SetConcurrency(20)
	// No way to verify directly, but ensures no panic
}

func TestSpider_AddStartURL(t *testing.T) {
	spider := crawlers.NewDefaultSpider()

	spider.AddStartURL("https://example.com")
	spider.AddStartURL("https://example.com/page1")
	spider.AddStartURL("https://example.com/page2")

	// URLs should be added to queue (no direct way to verify, but ensures no panic)
}

func TestSpider_OnDocument(t *testing.T) {
	spider := crawlers.NewDefaultSpider()

	called := false
	spider.OnDocument(func(doc *goquery.Document, url string) error {
		called = true
		return nil
	})

	// Handler should be set (verified when Run() is called)
	_ = called
}

func TestSpider_IsRunning(t *testing.T) {
	spider := crawlers.NewDefaultSpider()

	if spider.IsRunning() {
		t.Error("Spider should not be running initially")
	}
}

func TestSpider_ClearVisited(t *testing.T) {
	spider := crawlers.NewDefaultSpider()

	spider.ClearVisited()

	count := spider.GetVisitedCount()
	if count != 0 {
		t.Errorf("GetVisitedCount() = %d, want 0", count)
	}
}

func TestSpider_GetVisitedCount(t *testing.T) {
	spider := crawlers.NewDefaultSpider()

	count := spider.GetVisitedCount()
	if count != 0 {
		t.Errorf("Initial GetVisitedCount() = %d, want 0", count)
	}
}

func TestSpider_Stop(t *testing.T) {
	spider := crawlers.NewDefaultSpider()

	spider.Stop()

	// Should not panic
}

func TestSpider_Run_WithMockServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body><h1>Test</h1></body></html>`))
	}))
	defer server.Close()

	spider := crawlers.NewDefaultSpider()
	spider.AddStartURL(server.URL)

	documentCalled := false
	spider.OnDocument(func(doc *goquery.Document, url string) error {
		documentCalled = true
		return nil
	})

	err := spider.Run()
	if err != nil {
		t.Errorf("Run() error = %v", err)
	}

	if !documentCalled {
		t.Error("OnDocument callback was not called")
	}

	count := spider.GetVisitedCount()
	if count != 1 {
		t.Errorf("GetVisitedCount() = %d, want 1", count)
	}
}

func TestSpider_Run_AlreadyRunning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.Write([]byte(`<html><body>Test</body></html>`))
	}))
	defer server.Close()

	spider := crawlers.NewDefaultSpider()
	spider.AddStartURL(server.URL)

	// Start first run in goroutine
	go func() {
		spider.Run()
	}()

	time.Sleep(10 * time.Millisecond) // Give it time to start

	// Try to run again while already running
	err := spider.Run()
	if err == nil {
		t.Error("Run() should return error when spider is already running")
	}
}

// A callback adds links while Run looks at the queue (checked by go test -race)
func TestSpider_AddStartURL_FromCallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`<html><body>Test</body></html>`))
	}))
	defer server.Close()

	spider := crawlers.NewSpider(crawlers.SpiderConfig{})
	spider.OnDocument(func(_ *goquery.Document, _ string) error {
		spider.AddStartURL(server.URL + "/next")
		return nil
	})
	spider.AddStartURL(server.URL)

	if err := spider.Run(); err != nil {
		t.Errorf("Run() error = %v", err)
	}
}

func TestSpider_ExtractLinks(t *testing.T) {
	htmlContent := `<html>
		<body>
			<a href="/page1">Link 1</a>
			<a href="/page2">Link 2</a>
			<a id="special" href="/special">Special Link</a>
		</body>
	</html>`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlContent))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}

	spider := crawlers.NewDefaultSpider()
	links := spider.ExtractLinks(doc, "a")

	if len(links) != 3 {
		t.Errorf("ExtractLinks() found %d links, want 3", len(links))
	}
}

func TestSpider_ExtractLinksWithCascadia(t *testing.T) {
	htmlContent := `<html>
		<body>
			<div class="content">
				<a href="/page1">Link 1</a>
				<a href="/page2">Link 2</a>
			</div>
			<a href="/outside">Outside Link</a>
		</body>
	</html>`

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlContent))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}

	spider := crawlers.NewDefaultSpider()
	links := spider.ExtractLinksWithCascadia(doc, ".content a")

	// Should extract links from .content div
	t.Logf("Found %d links", len(links))
}

func TestSpider_ResolveURL(t *testing.T) {
	tests := []struct {
		name        string
		baseURL     string
		relativeURL string
		want        string
		wantErr     bool
	}{
		{
			name:        "relative path",
			baseURL:     "https://example.com/base/",
			relativeURL: "page.html",
			want:        "https://example.com/base/page.html",
			wantErr:     false,
		},
		{
			name:        "absolute path",
			relativeURL: "/absolute/path",
			baseURL:     "https://example.com/base/",
			want:        "https://example.com/absolute/path",
			wantErr:     false,
		},
		{
			name:        "full URL",
			baseURL:     "https://example.com/",
			relativeURL: "https://other.com/page",
			want:        "https://other.com/page",
			wantErr:     false,
		},
		{
			name:        "invalid base URL",
			baseURL:     "://invalid",
			relativeURL: "/page",
			wantErr:     true,
		},
	}

	spider := crawlers.NewDefaultSpider()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := spider.ResolveURL(tt.baseURL, tt.relativeURL)
			if (err != nil) != tt.wantErr {
				t.Errorf("ResolveURL() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("ResolveURL() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSpider_MultipleURLs_Sequential(t *testing.T) {
	visitedURLs := []string{}
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		visitedURLs = append(visitedURLs, r.URL.Path)
		mu.Unlock()
		w.Write([]byte(`<html><body>Page content</body></html>`))
	}))
	defer server.Close()

	spider := crawlers.NewDefaultSpider()
	spider.AddStartURL(server.URL + "/page1")
	spider.AddStartURL(server.URL + "/page2")
	spider.AddStartURL(server.URL + "/page3")

	err := spider.Run()
	if err != nil {
		t.Errorf("Run() error = %v", err)
	}

	count := spider.GetVisitedCount()
	if count != 3 {
		t.Errorf("GetVisitedCount() = %d, want 3", count)
	}
}

// =============================================================================
// Spider Configuration Tests
// =============================================================================

func TestSpiderConfig_Defaults(t *testing.T) {
	config := crawlers.SpiderConfig{}
	spider := crawlers.NewSpider(config)

	// Default values should be set
	if spider == nil {
		t.Fatal("Spider with default config should not be nil")
	}
}

func TestSpiderConfig_CustomValues(t *testing.T) {
	config := crawlers.SpiderConfig{
		MaxDepth:    10,
		Concurrency: 20,
		UserAgent:   "MyCustomBot/2.0",
		Delay:       5 * time.Second,
		Timeout:     120 * time.Second,
	}

	spider := crawlers.NewSpider(config)
	if spider == nil {
		t.Fatal("Spider with custom config should not be nil")
	}
}

// =============================================================================
// Soup Client Method Tests (Unit)
// =============================================================================

func TestSoupConfig_Defaults(t *testing.T) {
	config := crawlers.SoupConfig{}
	client := crawlers.NewSoupClient(config)

	// Should apply defaults
	if client == nil {
		t.Fatal("Client with default config should not be nil")
	}
}

// =============================================================================
// Benchmarks
// =============================================================================

func BenchmarkNewSpider(b *testing.B) {
	config := crawlers.SpiderConfig{
		MaxDepth:    5,
		Concurrency: 10,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		crawlers.NewSpider(config)
	}
}

func BenchmarkNewSoupClient(b *testing.B) {
	config := crawlers.SoupConfig{
		UserAgent: "BenchBot/1.0",
		Timeout:   30 * time.Second,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		crawlers.NewSoupClient(config)
	}
}
