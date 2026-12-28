package libs_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/libs"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func newMetricsServer(t *testing.T) (*libs.MetricsServer, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return libs.NewMetricsServer(port), port
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	client := http.Client{Timeout: 5 * time.Second}
	var resp *http.Response
	var err error
	for i := 0; i < 100; i++ {
		if resp, err = client.Get(url); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(body)
}

// sample returns the value of one exposed series, or 0 if it does not exist yet.
func sample(t *testing.T, body, series string) float64 {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(series) + ` (\S+)$`).FindStringSubmatch(body)
	if m == nil {
		return 0
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		t.Fatalf("parse %s: %v", series, err)
	}
	return v
}

func TestMetrics_Recording(t *testing.T) {
	server, _ := newMetricsServer(t)
	scrape := httptest.NewServer(promhttp.Handler())
	defer scrape.Close()
	base := scrape.URL

	m := server.Metrics
	_, before := get(t, base+"/metrics")

	m.RecordCrawlerRequest("colly", "success")
	m.RecordCrawlerRequest("colly", "success")
	m.RecordCrawlerDuration("colly", 1500*time.Millisecond)
	m.RecordCrawlerError("colly", "timeout")
	m.RecordCacheOperation("redis", "get", "hit")
	m.RecordCacheDuration("redis", "get", 250*time.Millisecond)
	m.RecordDatabaseQuery("mysql", "select")
	m.RecordDatabaseDuration("mysql", "select", 2*time.Second)
	m.RecordDatabaseError("mysql", "deadlock")
	m.SetHealthStatus("up", true)
	m.SetHealthStatus("down", false)
	m.SetActiveConnections(7)

	_, after := get(t, base+"/metrics")

	// Counters and histogram sums grow by exactly what was recorded. Durations
	// must be exported in seconds.
	for series, want := range map[string]float64{
		`golwarc_crawler_requests_total{crawler_type="colly",status="success"}`:                 2,
		`golwarc_crawler_duration_seconds_sum{crawler_type="colly"}`:                            1.5,
		`golwarc_crawler_errors_total{crawler_type="colly",error_type="timeout"}`:               1,
		`golwarc_cache_operations_total{cache_type="redis",operation="get",status="hit"}`:       1,
		`golwarc_cache_duration_seconds_sum{cache_type="redis",operation="get"}`:                0.25,
		`golwarc_database_queries_total{database_type="mysql",operation="select"}`:              1,
		`golwarc_database_query_duration_seconds_sum{database_type="mysql",operation="select"}`: 2,
		`golwarc_database_errors_total{database_type="mysql",error_type="deadlock"}`:            1,
	} {
		if got := sample(t, after, series) - sample(t, before, series); got != want {
			t.Errorf("%s grew by %v, want %v", series, got, want)
		}
	}
	for series, want := range map[string]float64{
		`golwarc_health_status{service="up"}`:   1,
		`golwarc_health_status{service="down"}`: 0,
		`golwarc_active_connections`:            7,
	} {
		if got := sample(t, after, series); got != want {
			t.Errorf("%s = %v, want %v", series, got, want)
		}
	}
}

func TestNewMetrics_Twice(t *testing.T) {
	first, second := libs.NewMetrics(), libs.NewMetrics()
	scrape := httptest.NewServer(promhttp.Handler())
	defer scrape.Close()

	series := `golwarc_crawler_requests_total{crawler_type="twice",status="success"}`
	_, before := get(t, scrape.URL)
	first.RecordCrawlerRequest("twice", "success")
	second.RecordCrawlerRequest("twice", "success")
	_, after := get(t, scrape.URL)
	if got := sample(t, after, series) - sample(t, before, series); got != 2 {
		t.Errorf("%s grew by %v, want 2: both must feed the exposed series", series, got)
	}
}

func TestMetricsServer_Serves(t *testing.T) {
	server, port := newMetricsServer(t)
	done := make(chan error, 1)
	go func() { done <- server.Start() }()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	select {
	case err := <-done:
		t.Fatalf("Start() error = %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	if code, body := get(t, base+"/health"); code != http.StatusOK || body != "OK" {
		t.Errorf("/health = %d %q, want 200 OK", code, body)
	}
	server.Metrics.SetActiveConnections(3)
	if _, body := get(t, base+"/metrics"); sample(t, body, "golwarc_active_connections") != 3 {
		t.Error("/metrics does not expose the application metrics")
	}

	if err := server.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Start() returned %v, want http.ErrServerClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start() did not return after Stop()")
	}
	if _, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
		t.Error("port still accepts connections after Stop()")
	}
}
