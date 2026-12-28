package database_test

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/database"
	"github.com/alonecandies/golwarc/libs"
	"github.com/alonecandies/golwarc/models"
	"gorm.io/gorm"
)

// These tests need a real server and are skipped unless its address is set:
// TEST_MYSQL_HOST, TEST_POSTGRES_HOST or TEST_CLICKHOUSE_HOST (plus optional
// _PORT, _USER, _PASSWORD and _DATABASE; the defaults match
// docker/docker-compose.test.yaml). Once the address is set, a failure to
// connect is a test failure.

type testServer struct {
	host, user, password, database string
	port                           int
}

func serverFromEnv(t *testing.T, prefix string, defaults testServer) testServer {
	t.Helper()
	get := func(name, fallback string) string {
		if v := os.Getenv(prefix + name); v != "" {
			return v
		}
		return fallback
	}
	defaults.host = os.Getenv(prefix + "_HOST")
	if defaults.host == "" {
		t.Skipf("%s_HOST not set", prefix)
	}
	port, err := strconv.Atoi(get("_PORT", strconv.Itoa(defaults.port)))
	if err != nil {
		t.Fatalf("%s_PORT: %v", prefix, err)
	}
	defaults.port = port
	defaults.user = get("_USER", defaults.user)
	defaults.password = get("_PASSWORD", defaults.password)
	defaults.database = get("_DATABASE", defaults.database)
	return defaults
}

// connect retries while a freshly started server is still coming up.
func connect[C any](t *testing.T, open func() (C, error)) C {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		client, err := open()
		if err == nil {
			return client
		}
		if time.Now().After(deadline) {
			t.Fatalf("connect: %v", err)
		}
		time.Sleep(time.Second)
	}
}

type sqlClient interface {
	database.DatabaseClient
	Raw(sql string, values ...interface{}) *gorm.DB
	Exec(sql string, values ...interface{}) error
}

type contractRow struct {
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"size:64;uniqueIndex"`
	Age  int
}

func (contractRow) TableName() string { return "golwarc_contract_rows" }

func ages(t *testing.T, client sqlClient) map[string]int {
	t.Helper()
	var rows []contractRow
	if err := client.Find(&rows); err != nil {
		t.Fatalf("Find() error = %v", err)
	}
	out := map[string]int{}
	for _, r := range rows {
		out[r.Name] = r.Age
	}
	return out
}

// runSQLContract checks what callers of DatabaseClient rely on.
func runSQLContract(t *testing.T, client sqlClient) {
	t.Helper()
	drop := func() {
		if err := client.Exec("DROP TABLE IF EXISTS golwarc_contract_rows"); err != nil {
			t.Fatalf("drop table: %v", err)
		}
	}
	drop()
	defer drop()

	if err := client.Ping(); err != nil {
		t.Fatalf("Ping() error = %v", err)
	}
	if err := client.Migrate(&contractRow{}); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}

	ann := contractRow{Name: "ann", Age: 30}
	bob := contractRow{Name: "o'bob", Age: 40}
	for _, row := range []*contractRow{&ann, &bob} {
		if err := client.Create(row); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
	}
	if ann.ID == 0 || bob.ID == ann.ID {
		t.Fatalf("Create() must fill in the generated ID, got %d and %d", ann.ID, bob.ID)
	}
	if err := client.Create(&contractRow{Name: "ann"}); err == nil {
		t.Error("a duplicate unique key must be reported")
	}

	var got contractRow
	if err := client.First(&got, "name = ?", "o'bob"); err != nil || got.ID != bob.ID {
		t.Errorf("First() = %+v, %v", got, err)
	}
	if err := client.First(&contractRow{}, "name = ?", "nobody"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("First(no match) error = %v, want ErrRecordNotFound", err)
	}

	if err := client.Update(&ann, "age", 31); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if err := client.Updates(&bob, map[string]interface{}{"age": 41, "name": "bob"}); err != nil {
		t.Fatalf("Updates() error = %v", err)
	}
	if got := ages(t, client); len(got) != 2 || got["ann"] != 31 || got["bob"] != 41 {
		t.Errorf("after updates = %v", got)
	}

	failure := errors.New("abort")
	err := client.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&contractRow{Name: "rolled-back"}).Error; err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Errorf("Transaction() error = %v, want the callback's error", err)
	}
	if err := client.Transaction(func(tx *gorm.DB) error {
		return tx.Create(&contractRow{Name: "committed", Age: 1}).Error
	}); err != nil {
		t.Fatalf("Transaction() error = %v", err)
	}
	if got := ages(t, client); len(got) != 3 || got["committed"] != 1 {
		t.Errorf("rows after transactions = %v, want the committed one only", got)
	}

	var sum int
	if err := client.Raw("SELECT SUM(age) FROM golwarc_contract_rows WHERE age > ?", 1).Scan(&sum).Error; err != nil || sum != 72 {
		t.Errorf("Raw() = %d, %v, want 72", sum, err)
	}
	if err := client.Exec("UPDATE golwarc_contract_rows SET age = ? WHERE name = ?", 2, "committed"); err != nil {
		t.Fatalf("Exec() error = %v", err)
	}
	if err := client.Exec("UPDATE no_such_table SET a = 1"); err == nil {
		t.Error("Exec() must report a failing statement")
	}

	if err := client.Delete(&contractRow{}, ann.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if got := ages(t, client); len(got) != 2 || got["committed"] != 2 {
		t.Errorf("after delete = %v", got)
	}
}

func maxOpen(t *testing.T, client sqlClient) int {
	t.Helper()
	db, err := client.GetDB().DB()
	if err != nil {
		t.Fatal(err)
	}
	return db.Stats().MaxOpenConnections
}

func queryString(t *testing.T, client sqlClient, query string) string {
	t.Helper()
	var out string
	if err := client.Raw(query).Scan(&out).Error; err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func assertClosed(t *testing.T, client sqlClient) {
	t.Helper()
	if err := client.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := client.Ping(); err == nil {
		t.Error("Ping() after Close() should fail")
	}
}

func TestMySQL_Server(t *testing.T) {
	s := serverFromEnv(t, "TEST_MYSQL", testServer{port: 3306, user: "golwarc", password: "testpassword", database: "golwarc_test"})
	cfg := database.MySQLConfig{Host: s.host, Port: s.port, User: s.user, Password: s.password, Database: s.database}
	client := connect(t, func() (*database.MySQLClient, error) { return database.NewMySQLClient(cfg) })

	runSQLContract(t, client)
	if got := queryString(t, client, "SELECT @@character_set_connection"); got != "utf8mb4" {
		t.Errorf("default charset = %q, want utf8mb4", got)
	}
	if got := maxOpen(t, client); got != 100 {
		t.Errorf("max open connections = %d, want 100", got)
	}
	assertClosed(t, client)

	bad := cfg
	bad.Password = "wrong"
	if _, err := database.NewMySQLClient(bad); err == nil || !strings.Contains(err.Error(), "failed to connect to MySQL") {
		t.Errorf("wrong password error = %v", err)
	}

	// The test server uses a self-signed certificate.
	cfg.TLS = &libs.TLSConfig{Enabled: true, InsecureSkipVerify: true}
	secure, err := database.NewMySQLClient(cfg)
	if err != nil {
		t.Fatalf("NewMySQLClient() with TLS error = %v", err)
	}
	defer secure.Close()
	var status struct{ Value string }
	if err := secure.Raw("SHOW STATUS LIKE 'Ssl_cipher'").Scan(&status).Error; err != nil || status.Value == "" {
		t.Errorf("connection is not encrypted: cipher %q, %v", status.Value, err)
	}
}

// The shipped models under table names of their own, so that real tables stay untouched.
type testPage struct{ models.Page }

func (testPage) TableName() string { return "golwarc_test_pages" }

type testProduct struct{ models.Product }

func (testProduct) TableName() string { return "golwarc_test_products" }

type testArticle struct{ models.Article }

func (testArticle) TableName() string { return "golwarc_test_articles" }

// oldProduct is models.Product of version 1.0.0: its unique index is on the whole URL
// column, which MySQL only accepts in a character set like latin1.
type oldProduct struct {
	ID        uint           `gorm:"primaryKey"`
	Name      string         `gorm:"not null;size:512"`
	SourceURL string         `gorm:"uniqueIndex;not null;size:2048"`
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (oldProduct) TableName() string { return "golwarc_test_products" }

func dropModelTables(t *testing.T, client sqlClient) {
	t.Helper()
	for _, table := range []string{"golwarc_test_pages", "golwarc_test_products", "golwarc_test_articles"} {
		if err := client.Exec("DROP TABLE IF EXISTS " + table); err != nil {
			t.Fatalf("drop table: %v", err)
		}
	}
}

// migrateTwice migrates the models as two starts of a program do.
func migrateTwice(t *testing.T, client sqlClient, tables ...interface{}) {
	t.Helper()
	for _, start := range []string{"first", "second"} {
		if err := client.Migrate(tables...); err != nil {
			t.Fatalf("Migrate() on the %s start error = %v", start, err)
		}
	}
}

// checkURLs checks that a table keeps every URL exactly once. row returns a new row
// of its model.
func checkURLs(t *testing.T, client sqlClient, row func(url string) interface{}) {
	t.Helper()
	// The columns allow 2048 characters, and every one of them counts.
	long := "https://example.com/" + strings.Repeat("a", 2027)
	for _, url := range []string{long + "1", long + "2", "https://example.com/a", "https://example.com/A"} {
		if err := client.Create(row(url)); err != nil {
			t.Errorf("Create(%T) with a new URL of %d characters error = %v", row(url), len(url), err)
		}
	}
	for _, url := range []string{long + "1", "https://example.com/a"} {
		if err := client.Create(row(url)); err == nil {
			t.Errorf("Create(%T): a URL of %d characters that is already stored must be reported", row(url), len(url))
		}
	}
}

// runModelTables checks that the server accepts the tables of the shipped models.
// oldTableOptions make it accept the table of version 1.0.0.
func runModelTables(t *testing.T, client sqlClient, oldTableOptions string) {
	t.Helper()
	newProduct := func(url string) interface{} { return &testProduct{models.Product{Name: "p", SourceURL: url}} }

	t.Run("new tables", func(t *testing.T) {
		dropModelTables(t, client)
		defer dropModelTables(t, client)
		migrateTwice(t, client, &testPage{}, &testProduct{}, &testArticle{})
		checkURLs(t, client, func(url string) interface{} { return &testPage{models.Page{URL: url}} })
		checkURLs(t, client, newProduct)
		checkURLs(t, client, func(url string) interface{} { return &testArticle{models.Article{Title: "a", SourceURL: url}} })
	})

	t.Run("table of version 1.0.0", func(t *testing.T) {
		dropModelTables(t, client)
		defer dropModelTables(t, client)
		if err := client.GetDB().Set("gorm:table_options", oldTableOptions).AutoMigrate(&oldProduct{}); err != nil {
			t.Fatalf("create the old table: %v", err)
		}
		if err := client.Create(&oldProduct{Name: "old", SourceURL: "https://example.com/old"}); err != nil {
			t.Fatalf("Create() in the old table error = %v", err)
		}
		migrateTwice(t, client, &testProduct{})
		checkURLs(t, client, newProduct)
		if err := client.First(&testProduct{}, "source_url = ?", "https://example.com/old"); err != nil {
			t.Errorf("First() of the row stored before Migrate() error = %v", err)
		}
	})
}

func TestMySQL_ModelTables(t *testing.T) {
	s := serverFromEnv(t, "TEST_MYSQL", testServer{port: 3306, user: "golwarc", password: "testpassword", database: "golwarc_test"})
	cfg := database.MySQLConfig{Host: s.host, Port: s.port, User: s.user, Password: s.password, Database: s.database}
	client := connect(t, func() (*database.MySQLClient, error) { return database.NewMySQLClient(cfg) })
	defer client.Close()
	runModelTables(t, client, " DEFAULT CHARSET=latin1")
}

func TestPostgreSQL_ModelTables(t *testing.T) {
	s := serverFromEnv(t, "TEST_POSTGRES", testServer{port: 5432, user: "golwarc", password: "testpassword", database: "golwarc_test"})
	cfg := database.PostgreSQLConfig{Host: s.host, Port: s.port, User: s.user, Password: s.password, Database: s.database}
	client := connect(t, func() (*database.PostgreSQLClient, error) { return database.NewPostgreSQLClient(cfg) })
	defer client.Close()
	runModelTables(t, client, "")
}

func TestPostgreSQL_Server(t *testing.T) {
	s := serverFromEnv(t, "TEST_POSTGRES", testServer{port: 5432, user: "golwarc", password: "testpassword", database: "golwarc_test"})
	// SSLMode and TimeZone are left empty to exercise the defaults.
	cfg := database.PostgreSQLConfig{Host: s.host, Port: s.port, User: s.user, Password: s.password, Database: s.database}
	client := connect(t, func() (*database.PostgreSQLClient, error) { return database.NewPostgreSQLClient(cfg) })

	runSQLContract(t, client)
	if got := queryString(t, client, "SHOW TimeZone"); got != "UTC" {
		t.Errorf("default time zone = %q, want UTC", got)
	}
	if got := maxOpen(t, client); got != 100 {
		t.Errorf("max open connections = %d, want 100", got)
	}
	assertClosed(t, client)

	zoned := cfg
	zoned.TimeZone = "Asia/Tokyo"
	other := connect(t, func() (*database.PostgreSQLClient, error) { return database.NewPostgreSQLClient(zoned) })
	defer other.Close()
	if got := queryString(t, other, "SHOW TimeZone"); got != "Asia/Tokyo" {
		t.Errorf("configured time zone = %q", got)
	}

	bad := cfg
	bad.Password = "wrong"
	if _, err := database.NewPostgreSQLClient(bad); err == nil || !strings.Contains(err.Error(), "failed to connect to PostgreSQL") {
		t.Errorf("wrong password error = %v", err)
	}
}

type clickRow struct {
	ID   uint64 `gorm:"primaryKey"`
	Name string
}

func (clickRow) TableName() string { return "golwarc_click_rows" }

func clickHouseFromEnv(t *testing.T) database.ClickHouseConfig {
	t.Helper()
	s := serverFromEnv(t, "TEST_CLICKHOUSE", testServer{port: 9000, user: "default", password: "testpassword", database: "default"})
	return database.ClickHouseConfig{Host: s.host, Port: s.port, User: s.user, Password: s.password, Database: s.database}
}

func TestClickHouse_Server(t *testing.T) {
	cfg := clickHouseFromEnv(t)
	client := connect(t, func() (*database.ClickHouseClient, error) { return database.NewClickHouseClient(cfg) })

	drop := func() {
		if err := client.Exec("DROP TABLE IF EXISTS golwarc_click_rows"); err != nil {
			t.Fatalf("drop table: %v", err)
		}
	}
	drop()

	if err := client.Ping(); err != nil {
		t.Fatalf("Ping() error = %v", err)
	}
	if err := client.CreateTable(&clickRow{}); err != nil {
		t.Fatalf("CreateTable() error = %v", err)
	}
	if err := client.Create(&clickRow{ID: 1, Name: "a"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := client.CreateInBatches([]clickRow{{ID: 2, Name: "b"}, {ID: 3, Name: "o'c"}, {ID: 4, Name: "d"}}, 2); err != nil {
		t.Fatalf("CreateInBatches() error = %v", err)
	}

	var rows []clickRow
	if err := client.Find(&rows); err != nil || len(rows) != 4 {
		t.Errorf("Find() = %v, %v, want 4 rows", rows, err)
	}
	var one clickRow
	if err := client.First(&one, "name = ?", "o'c"); err != nil || one.ID != 3 {
		t.Errorf("First() = %+v, %v", one, err)
	}
	rows = nil
	if err := client.Where("id > ?", 2).Find(&rows).Error; err != nil || len(rows) != 2 {
		t.Errorf("Where() = %v, %v, want 2 rows", rows, err)
	}
	var n uint64
	if err := client.Raw("SELECT count() FROM golwarc_click_rows WHERE id < ?", 3).Scan(&n).Error; err != nil || n != 2 {
		t.Errorf("Raw() = %d, %v, want 2", n, err)
	}
	var counted int64
	if err := client.Count(&clickRow{}, &counted, "id > ?", 1); err != nil || counted != 3 {
		t.Errorf("Count() = %d, %v, want 3", counted, err)
	}
	if err := client.Exec("SELECT * FROM no_such_table"); err == nil {
		t.Error("Exec() must report a failing statement")
	}
	if got := maxOpenClickHouse(t, client); got != 50 {
		t.Errorf("max open connections = %d, want 50", got)
	}
	drop()

	if err := client.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := client.Ping(); err == nil {
		t.Error("Ping() after Close() should fail")
	}
}

func maxOpenClickHouse(t *testing.T, client *database.ClickHouseClient) int {
	t.Helper()
	db, err := client.GetDB().DB()
	if err != nil {
		t.Fatal(err)
	}
	return db.Stats().MaxOpenConnections
}
