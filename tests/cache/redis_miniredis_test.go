package cache_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alonecandies/golwarc/cache"
	"github.com/alonecandies/golwarc/libs"
	"github.com/alonecandies/golwarc/tests/testcert"
)

// These tests run against an in-process server, so they need no Redis.
func newMiniRedis(t *testing.T) (*miniredis.Miniredis, *cache.RedisClient) {
	t.Helper()
	mr := miniredis.RunT(t)
	client, err := cache.NewRedisClient(cache.RedisConfig{Addr: mr.Addr()})
	if err != nil {
		t.Fatalf("NewRedisClient() error = %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return mr, client
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRedis_SetGetAndExpiry(t *testing.T) {
	mr, client := newMiniRedis(t)

	must(t, client.Set("k", "v", time.Minute))
	if got, err := client.Get("k"); err != nil || got != "v" {
		t.Errorf("Get() = %q, %v", got, err)
	}
	if ttl := mr.TTL("k"); ttl != time.Minute {
		t.Errorf("server TTL = %v, want 1m", ttl)
	}
	if val, ttl, err := client.GetWithTTL("k"); err != nil || val != "v" || ttl != time.Minute {
		t.Errorf("GetWithTTL() = %q, %v, %v", val, ttl, err)
	}

	mr.FastForward(time.Minute + time.Second)
	if _, err := client.Get("k"); err == nil || err.Error() != "key does not exist" {
		t.Errorf("Get(expired) error = %v", err)
	}
	if _, _, err := client.GetWithTTL("k"); err == nil {
		t.Error("GetWithTTL(expired) should fail")
	}

	must(t, client.Set("forever", "v", 0))
	mr.FastForward(24 * time.Hour)
	if ok, err := client.Exists("forever"); err != nil || !ok {
		t.Errorf("zero TTL must mean no expiry: exists=%v err=%v", ok, err)
	}
	must(t, client.Expire("forever", time.Hour))
	if ttl, err := client.TTL("forever"); err != nil || ttl != time.Hour {
		t.Errorf("TTL() = %v, %v, want 1h", ttl, err)
	}
}

func TestRedis_JSON(t *testing.T) {
	mr, client := newMiniRedis(t)
	type page struct {
		URL  string
		Code int
	}

	must(t, client.SetJSON("p", page{"https://example.com", 200}, time.Hour))
	var got page
	must(t, client.GetJSON("p", &got))
	if got != (page{"https://example.com", 200}) || mr.TTL("p") != time.Hour {
		t.Errorf("GetJSON() = %+v, TTL %v", got, mr.TTL("p"))
	}

	if err := client.SetJSON("bad", make(chan int), 0); err == nil || mr.Exists("bad") {
		t.Errorf("an unmarshalable value must fail and store nothing, err = %v", err)
	}
	must(t, mr.Set("garbage", "not json"))
	if err := client.GetJSON("garbage", &got); err == nil {
		t.Error("GetJSON() of invalid JSON should fail")
	}
	if err := client.GetJSON("absent", &got); err == nil {
		t.Error("GetJSON() of a missing key should fail")
	}
}

func TestRedis_CountersAndSetNX(t *testing.T) {
	mr, client := newMiniRedis(t)

	for _, step := range []struct {
		name string
		op   func() (int64, error)
		want int64
	}{
		{"incr", func() (int64, error) { return client.Increment("n") }, 1},
		{"incrby", func() (int64, error) { return client.IncrementBy("n", 10) }, 11},
		{"decr", func() (int64, error) { return client.Decrement("n") }, 10},
	} {
		if got, err := step.op(); err != nil || got != step.want {
			t.Errorf("%s = %d, %v, want %d", step.name, got, err, step.want)
		}
	}
	must(t, client.Set("text", "abc", 0))
	if _, err := client.Increment("text"); err == nil {
		t.Error("Increment() on a non-integer should fail")
	}

	first, err := client.SetNX("lock", "owner-1", time.Minute)
	must(t, err)
	second, err := client.SetNX("lock", "owner-2", time.Hour)
	must(t, err)
	if !first || second {
		t.Errorf("SetNX() = %v then %v, want true then false", first, second)
	}
	if got, _ := mr.Get("lock"); got != "owner-1" || mr.TTL("lock") != time.Minute {
		t.Errorf("a refused SetNX changed the lock: %q TTL %v", got, mr.TTL("lock"))
	}
}

func TestRedis_ManyKeys(t *testing.T) {
	mr, client := newMiniRedis(t)

	must(t, client.MSet(map[string]interface{}{"a": "1", "b": "2", "c": "3"}))
	got, err := client.MGet("a", "missing", "c")
	must(t, err)
	if !reflect.DeepEqual(got, []interface{}{"1", nil, "3"}) {
		t.Errorf("MGet() = %#v", got)
	}

	must(t, client.DeleteMany("a", "b"))
	if keys := mr.Keys(); !reflect.DeepEqual(keys, []string{"c"}) {
		t.Errorf("keys after DeleteMany() = %v", keys)
	}
	must(t, client.Delete("c"))
	if mr.Exists("c") {
		t.Error("Delete() left the key")
	}
}

func TestRedis_SelectedDatabaseAndFlush(t *testing.T) {
	mr := miniredis.RunT(t)
	must(t, mr.DB(0).Set("keep", "v"))

	client, err := cache.NewRedisClient(cache.RedisConfig{Addr: mr.Addr(), DB: 3})
	must(t, err)
	defer client.Close()
	must(t, client.Set("scoped", "v", 0))
	if !mr.DB(3).Exists("scoped") {
		t.Fatal("write did not go to the configured database")
	}
	must(t, client.FlushDB())
	if mr.DB(3).Exists("scoped") || !mr.DB(0).Exists("keep") {
		t.Error("FlushDB() must clear only the configured database")
	}
}

func TestRedis_ServerErrorsAreReturned(t *testing.T) {
	mr, client := newMiniRedis(t)
	mr.SetError("LOADING server is loading")

	for name, op := range map[string]func() error{
		"Get":    func() error { _, err := client.Get("k"); return err },
		"Set":    func() error { return client.Set("k", "v", 0) },
		"Delete": func() error { return client.Delete("k") },
		"Exists": func() error { _, err := client.Exists("k"); return err },
		"MSet":   func() error { return client.MSet(map[string]interface{}{"k": "v"}) },
		"SetNX":  func() error { _, err := client.SetNX("k", "v", 0); return err },
		"Ping":   client.Ping,
	} {
		if err := op(); err == nil || !strings.Contains(err.Error(), "LOADING") {
			t.Errorf("%s error = %v, want the server's error", name, err)
		}
	}
}

func TestRedis_Auth(t *testing.T) {
	mr := miniredis.RunT(t)
	mr.RequireAuth("secret")

	if _, err := cache.NewRedisClient(cache.RedisConfig{Addr: mr.Addr(), Password: "wrong"}); err == nil {
		t.Error("a wrong password must fail at construction")
	}
	client, err := cache.NewRedisClient(cache.RedisConfig{Addr: mr.Addr(), Password: "secret"})
	must(t, err)
	defer client.Close()
	must(t, client.Ping())
}

func TestRedis_TLS(t *testing.T) {
	files := testcert.New(t)
	mr := miniredis.NewMiniRedis()
	must(t, mr.StartTLS(files.ServerConfig(t)))
	defer mr.Close()

	client, err := cache.NewRedisClient(cache.RedisConfig{Addr: mr.Addr(), TLS: &libs.TLSConfig{
		Enabled: true, CACert: files.CACert, ClientCert: files.ClientCert, ClientKey: files.ClientKey,
	}})
	if err != nil {
		t.Fatalf("NewRedisClient() over TLS error = %v", err)
	}
	defer client.Close()
	must(t, client.Set("k", "v", 0))

	_, err = cache.NewRedisClient(cache.RedisConfig{Addr: mr.Addr()})
	if err == nil {
		t.Error("a plaintext client reached a TLS-only server")
	}
}

func TestRedis_CloseReleasesConnections(t *testing.T) {
	mr, client := newMiniRedis(t)
	must(t, client.Ping())
	must(t, client.Close())
	if err := client.Ping(); err == nil {
		t.Error("Ping() after Close() should fail")
	}
	deadline := time.Now().Add(5 * time.Second)
	for mr.CurrentConnectionCount() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d connections still open after Close()", mr.CurrentConnectionCount())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
