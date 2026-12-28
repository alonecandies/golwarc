package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/cache"
	"github.com/alonecandies/golwarc/configs"
	"github.com/alonecandies/golwarc/crawlers"
	"github.com/alonecandies/golwarc/database"
	"github.com/alonecandies/golwarc/inject"
	"github.com/alonecandies/golwarc/libs"
	messagequeue "github.com/alonecandies/golwarc/message-queue"
	"github.com/alonecandies/golwarc/models"
	"github.com/alonecandies/golwarc/services"
	"github.com/gocolly/colly/v2"
)

// These tests need Redis, MySQL and RabbitMQ. "make test-e2e" starts all three in
// containers of its own and runs the tests against them. Otherwise a test is
// skipped unless TEST_REDIS_ADDR, TEST_MYSQL_HOST and TEST_RABBITMQ_URL name the
// servers it uses. Once an address is set, a failure to connect is a test failure.
// The other settings default to docker/docker-compose.test.yaml.

// =====================================================
// Helper Functions
// =====================================================

func address(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Skipf("%s not set, use make test-e2e", name)
	}
	return value
}

func setting(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok {
		return value
	}
	return fallback
}

func redisConfig(t *testing.T) cache.RedisConfig {
	t.Helper()
	return cache.RedisConfig{
		Addr:     address(t, "TEST_REDIS_ADDR"),
		Password: setting("TEST_REDIS_PASSWORD", "testpassword"),
	}
}

func mysqlConfig(t *testing.T) database.MySQLConfig {
	t.Helper()
	port, err := strconv.Atoi(setting("TEST_MYSQL_PORT", "3306"))
	if err != nil {
		t.Fatalf("TEST_MYSQL_PORT: %v", err)
	}
	return database.MySQLConfig{
		Host:     address(t, "TEST_MYSQL_HOST"),
		Port:     port,
		User:     setting("TEST_MYSQL_USER", "golwarc"),
		Password: setting("TEST_MYSQL_PASSWORD", "testpassword"),
		Database: setting("TEST_MYSQL_DATABASE", "golwarc_test"),
	}
}

func rabbitMQConfig(t *testing.T) messagequeue.RabbitMQConfig {
	t.Helper()
	return messagequeue.RabbitMQConfig{URL: address(t, "TEST_RABBITMQ_URL")}
}

// Servers that were just started get this long to accept connections.
var connectDeadline = time.Now().Add(2 * time.Minute)

func connect[C interface{ Close() error }](t *testing.T, open func() (C, error)) C {
	t.Helper()
	for {
		client, err := open()
		if err == nil {
			t.Cleanup(func() { _ = client.Close() })
			return client
		}
		if time.Now().After(connectDeadline) {
			t.Fatalf("connect: %v", err)
		}
		time.Sleep(time.Second)
	}
}

func connectRedis(t *testing.T) *cache.RedisClient {
	t.Helper()
	config := redisConfig(t)
	return connect(t, func() (*cache.RedisClient, error) { return cache.NewRedisClient(config) })
}

func connectMySQL(t *testing.T) *database.MySQLClient {
	t.Helper()
	config := mysqlConfig(t)
	return connect(t, func() (*database.MySQLClient, error) { return database.NewMySQLClient(config) })
}

func connectRabbitMQ(t *testing.T) *messagequeue.RabbitMQClient {
	t.Helper()
	config := rabbitMQConfig(t)
	return connect(t, func() (*messagequeue.RabbitMQClient, error) { return messagequeue.NewRabbitMQClient(config) })
}

const pageTitle = "Golwarc E2E"

// servePage serves a page to crawl and returns its URL.
func servePage(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><head><title>"+pageTitle+"</title></head><body></body></html>")
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// removePage deletes a page for good. A soft delete would keep its unique URL taken.
func removePage(t *testing.T, client *database.MySQLClient, id uint) {
	t.Helper()
	if err := client.GetDB().Unscoped().Delete(&models.Page{}, id).Error; err != nil {
		t.Errorf("Failed to remove page: %v", err)
	}
}

// receive waits for the next message in the queue.
func receive(t *testing.T, client *messagequeue.RabbitMQClient, queue string) string {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	var message string
	err := client.Consume(ctx, queue, func(body []byte) error {
		message = string(body)
		stop()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Failed to receive a message: %v", err)
	}
	return message
}

// =====================================================
// E2E Test: Cache + Database Integration
// =====================================================

func TestCacheDatabaseIntegration(t *testing.T) {
	// Initialize Redis
	redisClient := connectRedis(t)

	// Initialize MySQL
	mysqlClient := connectMySQL(t)

	// Migrate test model
	type CacheTestRecord struct {
		ID    uint   `gorm:"primaryKey"`
		Name  string `gorm:"size:100"`
		Value string `gorm:"size:255"`
	}
	if err := mysqlClient.Migrate(&CacheTestRecord{}); err != nil {
		t.Fatalf("Failed to migrate: %v", err)
	}

	// Test flow: Write to DB -> Cache -> Read from Cache
	record := &CacheTestRecord{Name: "cache_test", Value: "initial_value"}
	if err := mysqlClient.Create(record); err != nil {
		t.Fatalf("Failed to create record: %v", err)
	}

	// Cache the record
	cacheKey := fmt.Sprintf("record:%d", record.ID)
	if err := redisClient.SetJSON(cacheKey, record, 5*time.Minute); err != nil {
		t.Fatalf("Failed to cache record: %v", err)
	}

	// Read from cache
	var cached CacheTestRecord
	if err := redisClient.GetJSON(cacheKey, &cached); err != nil {
		t.Fatalf("Failed to read from cache: %v", err)
	}

	if cached.Name != record.Name {
		t.Errorf("Cache mismatch: expected %s, got %s", record.Name, cached.Name)
	}

	// Verify cache invalidation
	if err := redisClient.Delete(cacheKey); err != nil {
		t.Fatalf("Failed to delete from cache: %v", err)
	}
	if exists, err := redisClient.Exists(cacheKey); err != nil || exists {
		t.Errorf("Cache should be invalidated: exists = %v, %v", exists, err)
	}

	// Cleanup
	mysqlClient.Delete(&CacheTestRecord{}, record.ID)
}

// =====================================================
// E2E Test: Crawler + Cache Integration
// =====================================================

func TestCrawlerCacheIntegration(t *testing.T) {
	// Initialize Redis
	redisClient := connectRedis(t)

	// Create crawler
	crawler := crawlers.NewDefaultCollyClient()

	var scrapedTitle string
	crawler.OnHTML("title", func(e *colly.HTMLElement) {
		scrapedTitle = e.Text
	})

	// Crawl and cache
	targetURL := servePage(t)
	cacheKey := fmt.Sprintf("crawl:%s", targetURL)

	if err := crawler.Visit(targetURL); err != nil {
		t.Fatalf("Failed to crawl: %v", err)
	}
	crawler.Wait()

	if scrapedTitle != pageTitle {
		t.Fatalf("Title mismatch: expected %s, got %s", pageTitle, scrapedTitle)
	}

	// Cache the result
	if err := redisClient.Set(cacheKey, scrapedTitle, 10*time.Minute); err != nil {
		t.Fatalf("Failed to write cache: %v", err)
	}
	defer redisClient.Delete(cacheKey)

	// Verify cache
	cachedTitle, err := redisClient.Get(cacheKey)
	if err != nil {
		t.Fatalf("Failed to read cache: %v", err)
	}
	if cachedTitle != scrapedTitle {
		t.Errorf("Cache mismatch: expected %s, got %s", scrapedTitle, cachedTitle)
	}
}

// =====================================================
// E2E Test: Crawler + Database Integration
// =====================================================

func TestCrawlerDatabaseIntegration(t *testing.T) {
	// Initialize MySQL
	mysqlClient := connectMySQL(t)

	// Migrate model
	if err := mysqlClient.Migrate(&models.Page{}); err != nil {
		t.Fatalf("Failed to migrate: %v", err)
	}

	// Create crawler
	crawler := crawlers.NewDefaultCollyClient()

	var pageToSave *models.Page
	crawler.OnHTML("html", func(e *colly.HTMLElement) {
		pageToSave = &models.Page{
			URL:    e.Request.URL.String(),
			Title:  e.ChildText("title"),
			Domain: e.Request.URL.Host,
			Status: 200,
		}
	})

	if err := crawler.Visit(servePage(t)); err != nil {
		t.Fatalf("Failed to crawl: %v", err)
	}
	crawler.Wait()

	if pageToSave == nil {
		t.Fatal("No page crawled")
	}

	// Save to database
	if err := mysqlClient.Create(pageToSave); err != nil {
		t.Fatalf("Failed to save page: %v", err)
	}
	defer removePage(t, mysqlClient, pageToSave.ID)

	// Verify in database
	var found models.Page
	if err := mysqlClient.First(&found, pageToSave.ID); err != nil {
		t.Fatalf("Failed to find page: %v", err)
	}

	if found.URL != pageToSave.URL || found.Title != pageTitle {
		t.Errorf("Page mismatch: expected %s (%s), got %s (%s)", pageToSave.URL, pageTitle, found.URL, found.Title)
	}
}

// =====================================================
// E2E Test: Message Queue + Cache Integration
// =====================================================

func TestMessageQueueCacheIntegration(t *testing.T) {
	// Initialize Redis
	redisClient := connectRedis(t)

	// Initialize RabbitMQ
	rabbitClient := connectRabbitMQ(t)

	// Create queue
	queueName := "cache-sync-test"
	if _, err := rabbitClient.DeclareQueue(queueName, false); err != nil {
		t.Fatalf("Failed to declare queue: %v", err)
	}
	defer rabbitClient.DeleteQueue(queueName)

	// Simulate cache invalidation via message queue
	cacheKey := "sync:test:key"
	if err := redisClient.Set(cacheKey, "cached_value", 5*time.Minute); err != nil {
		t.Fatalf("Failed to write cache: %v", err)
	}

	// Publish invalidation message
	if err := rabbitClient.Publish(context.Background(), queueName, []byte(cacheKey)); err != nil {
		t.Fatalf("Failed to publish: %v", err)
	}

	// The consumer deletes the key named in the message
	if err := redisClient.Delete(receive(t, rabbitClient, queueName)); err != nil {
		t.Fatalf("Failed to delete from cache: %v", err)
	}

	if exists, err := redisClient.Exists(cacheKey); err != nil || exists {
		t.Errorf("Cache should be invalidated after message: exists = %v, %v", exists, err)
	}
}

// =====================================================
// E2E Test: Full Integration (All Dependencies)
// =====================================================

func TestFullIntegration(t *testing.T) {
	// Initialize logger
	if err := libs.InitDefaultLogger(); err != nil {
		t.Fatalf("Failed to initialize logger: %v", err)
	}
	defer libs.Sync()
	logger := libs.GetLogger()

	// Load configuration
	_ = configs.GetDefaultConfig()
	logger.Info("Config loaded")

	// Initialize LRU Cache
	lruCache, err := cache.NewLRUCache(100)
	if err != nil {
		t.Fatalf("Failed to create LRU cache: %v", err)
	}
	logger.Info("LRU cache initialized")

	// Initialize Redis
	redisClient := connectRedis(t)
	logger.Info("Redis connected")

	// Initialize MySQL
	mysqlClient := connectMySQL(t)
	logger.Info("MySQL connected")

	// Create crawler service using DI pattern
	crawlerService := services.NewCrawlerService(logger, redisClient, mysqlClient)
	if initErr := crawlerService.Initialize(); initErr != nil {
		t.Fatalf("Failed to initialize crawler service: %v", initErr)
	}

	// Full workflow test
	testURL := servePage(t)
	cacheKey := fmt.Sprintf("page:%s", testURL)

	// Step 1: Check LRU cache
	_, lruHit := lruCache.Get(testURL)
	if lruHit {
		logger.Info("LRU cache hit")
	}

	// Step 2: Check Redis cache
	redisHit, err := redisClient.Exists(cacheKey)
	if err != nil {
		t.Fatalf("Failed to read cache: %v", err)
	}
	if redisHit {
		logger.Info("Redis cache hit")
	}

	// Step 3: Crawl if not cached
	if !lruHit && !redisHit {
		if crawlErr := crawlerService.CrawlAndStore(testURL); crawlErr != nil {
			t.Fatalf("Failed to crawl and store: %v", crawlErr)
		}
		defer redisClient.Delete(cacheKey)

		// Update LRU cache
		lruCache.Set(testURL, true)
	}

	// Step 4: Verify data in database and cache
	var page models.Page
	if findErr := mysqlClient.First(&page, "url = ?", testURL); findErr != nil {
		t.Fatalf("Failed to find page: %v", findErr)
	}
	defer removePage(t, mysqlClient, page.ID)
	if page.Title != pageTitle {
		t.Errorf("Title mismatch: expected %s, got %s", pageTitle, page.Title)
	}
	if cached, cacheErr := redisClient.Exists(cacheKey); cacheErr != nil || !cached {
		t.Errorf("Page should be cached: exists = %v, %v", cached, cacheErr)
	}

	// Step 5: Get statistics
	stats, err := crawlerService.GetStats()
	if err != nil {
		t.Fatalf("Failed to get stats: %v", err)
	}
	logger.Info(fmt.Sprintf("Stats: %v", stats))

	logger.Info("Full integration test completed successfully")
}

// =====================================================
// E2E Test: DI Container Integration
// =====================================================

func TestDIContainerIntegration(t *testing.T) {
	// The container tries each service only once, so wait until all accept connections
	connectRedis(t)
	connectMySQL(t)
	connectRabbitMQ(t)

	redis, mysql, rabbitMQ := redisConfig(t), mysqlConfig(t), rabbitMQConfig(t)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	config := fmt.Sprintf(`
cache:
  lru:
    size: 100
  redis:
    addr: %q
    password: %q
database:
  mysql:
    host: %q
    port: %d
    user: %q
    password: %q
    database: %q
message_queue:
  rabbitmq:
    url: %q
`, redis.Addr, redis.Password, mysql.Host, mysql.Port, mysql.User, mysql.Password, mysql.Database, rabbitMQ.URL)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	// The container replaces a config it cannot load with defaults that point at localhost
	if _, err := configs.LoadConfig(configPath); err != nil {
		t.Fatalf("Failed to load config: %v", err)
	}

	container, err := inject.NewContainer(configPath)
	if err != nil {
		t.Fatalf("Failed to initialize container: %v", err)
	}
	defer container.Close()

	// Verify logger is initialized
	if container.Logger == nil {
		t.Error("Logger should not be nil")
	}

	// Verify config is loaded
	if container.Config == nil {
		t.Error("Config should not be nil")
	}

	// Verify the container is connected to every configured service
	health := container.Health()
	for _, service := range []string{"lru_cache", "redis", "mysql", "rabbitmq"} {
		if !health[service] {
			t.Errorf("%s should be healthy", service)
		}
	}

	container.Logger.Info("DI Container integration test passed")
}

// =====================================================
// E2E Test: Complete Pipeline (Crawl -> Cache -> DB -> Queue)
// =====================================================

func TestCompletePipeline(t *testing.T) {
	// Initialize all services
	libs.InitDefaultLogger()
	defer libs.Sync()
	logger := libs.GetLogger()

	redisClient := connectRedis(t)
	mysqlClient := connectMySQL(t)
	rabbitClient := connectRabbitMQ(t)

	// Setup
	if err := mysqlClient.Migrate(&models.Page{}); err != nil {
		t.Fatalf("Failed to migrate: %v", err)
	}
	if _, err := rabbitClient.DeclareQueue("crawl-events", false); err != nil {
		t.Fatalf("Failed to declare queue: %v", err)
	}
	defer rabbitClient.DeleteQueue("crawl-events")

	// Crawler
	crawler := crawlers.NewDefaultCollyClient()
	var crawledPage *models.Page

	crawler.OnHTML("html", func(e *colly.HTMLElement) {
		crawledPage = &models.Page{
			URL:    e.Request.URL.String(),
			Title:  e.ChildText("title"),
			Domain: e.Request.URL.Host,
			Status: 200,
		}
	})

	// Execute pipeline
	testURL := servePage(t)

	// 1. Crawl
	logger.Info("Step 1: Crawling...")
	if err := crawler.Visit(testURL); err != nil {
		t.Fatalf("Failed to crawl: %v", err)
	}
	crawler.Wait()

	if crawledPage == nil {
		t.Fatal("No page crawled")
	}

	// 2. Cache
	logger.Info("Step 2: Caching...")
	cacheKey := fmt.Sprintf("page:%s", testURL)
	if err := redisClient.SetJSON(cacheKey, crawledPage, 24*time.Hour); err != nil {
		t.Fatalf("Failed to write cache: %v", err)
	}
	defer redisClient.Delete(cacheKey)

	// 3. Save to DB
	logger.Info("Step 3: Saving to database...")
	if err := mysqlClient.Create(crawledPage); err != nil {
		t.Fatalf("Failed to save page: %v", err)
	}
	defer removePage(t, mysqlClient, crawledPage.ID)

	// 4. Publish event
	logger.Info("Step 4: Publishing event...")
	ctx := context.Background()
	eventMsg := fmt.Sprintf(`{"event":"page_crawled","url":"%s","page_id":%d}`, testURL, crawledPage.ID)
	if err := rabbitClient.Publish(ctx, "crawl-events", []byte(eventMsg)); err != nil {
		t.Fatalf("Failed to publish: %v", err)
	}

	// Verify all steps
	logger.Info("Verifying pipeline...")

	// Verify cache
	var cachedPage models.Page
	if err := redisClient.GetJSON(cacheKey, &cachedPage); err != nil {
		t.Errorf("Cache verification failed: %v", err)
	}

	// Verify DB
	var dbPage models.Page
	if err := mysqlClient.First(&dbPage, crawledPage.ID); err != nil {
		t.Errorf("Database verification failed: %v", err)
	}

	// Verify event
	if got := receive(t, rabbitClient, "crawl-events"); got != eventMsg {
		t.Errorf("Event mismatch: expected %s, got %s", eventMsg, got)
	}

	logger.Info("Complete pipeline test finished")
}
