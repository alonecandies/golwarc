package crawlers_test

import (
	"bytes"
	"fmt"
	"image"
	_ "image/png" // decode screenshots
	"net/http"
	"net/http/httptest"
	"testing"
)

const homePage = `<!doctype html><html><head><title>Home</title></head><body>
<h1 id="title">Hello crawler</h1>
<ul><li class="item" data-kind="a">one</li><li class="item" data-kind="b">two</li></ul>
<a id="next" href="/second" data-id="42">next</a>
<form action="/submit" method="get">
<input id="name" name="name" oninput="document.getElementById('echo').textContent=this.value"
 onkeydown="if(event.key==='Escape')this.value=''" onfocus="window.focused=true" onblur="window.blurred=true">
<button id="send" type="submit">send</button>
</form>
<p id="echo"></p>
<textarea id="notes"></textarea>
<input id="volume" type="range" value="80">
<button id="count" onclick="this.textContent=Number(this.textContent)+1">0</button>
<div id="gone">loading</div>
<div style="height:3000px"></div>
<p id="bottom">bottom</p>
<script>
setTimeout(function () {
  var late = document.createElement('p');
  late.id = 'late';
  late.textContent = 'arrived';
  document.body.appendChild(late);
  document.getElementById('gone').remove();
}, 300);
</script></body></html>`

// trackedPage keeps the state of its fields like React: an assignment to value updates
// the tracked value too, so the input event after it counts as no change.
const trackedPage = `<!doctype html><title>Tracked</title>
<input id="name" value="old"><p id="name-state">old</p>
<textarea id="notes">old</textarea><p id="notes-state">old</p>
<script>
for (const field of document.querySelectorAll('input, textarea')) {
  const native = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), 'value');
  let tracked = field.value;
  Object.defineProperty(field, 'value', {
    get() { return native.get.call(this); },
    set(value) { tracked = '' + value; native.set.call(this, value); },
  });
  field.addEventListener('input', () => {
    if (field.value === tracked) return;
    tracked = field.value;
    document.getElementById(field.id + '-state').textContent = tracked;
  });
}
</script>`

// newSite serves the pages the browser tests crawl.
func newSite(t *testing.T) *httptest.Server {
	t.Helper()
	done := make(chan struct{})
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) { page(w, homePage) })
	mux.HandleFunc("/second", func(w http.ResponseWriter, _ *http.Request) {
		page(w, `<title>Second</title><h1 id="title">Second page</h1>`)
	})
	mux.HandleFunc("/tracked", func(w http.ResponseWriter, _ *http.Request) { page(w, trackedPage) })
	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		page(w, fmt.Sprintf(`<title>Sent</title><p id="got">%q</p>`, r.URL.Query().Get("name")))
	})
	// Echoes what the browser sent.
	mux.HandleFunc("/request", func(w http.ResponseWriter, r *http.Request) {
		sid := ""
		if c, err := r.Cookie("sid"); err == nil {
			sid = c.Value
		}
		page(w, fmt.Sprintf(`<p id="sid">%s</p><p id="header">%s</p>`, sid, r.Header.Get("X-Crawler")))
	})
	mux.HandleFunc("/broken", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<h1 id="title">it broke</h1>`))
	})
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-done:
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		close(done)
		srv.Close()
	})
	return srv
}

// deadURL is an address that refuses connections.
func deadURL() string {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	return srv.URL
}

func pngSize(t *testing.T, data []byte) (width, height int) {
	t.Helper()
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "png" {
		t.Fatalf("not a PNG (%d bytes, format %q): %v", len(data), format, err)
	}
	return cfg.Width, cfg.Height
}
