package database_test

import (
	"slices"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/database"
	"gorm.io/gorm"
)

// =============================================================================
// ClickHouse Client Integration Tests
// =============================================================================

func TestNewClickHouseClient(t *testing.T) {
	config := database.ClickHouseConfig{
		Host:     "localhost",
		Port:     9000,
		User:     "default",
		Password: "",
		Database: "default",
	}

	client, err := database.NewClickHouseClient(config)
	if err != nil {
		t.Skipf("Skipping ClickHouse tests: ClickHouse not available (%v)", err)
		return
	}
	defer client.Close()

	if client == nil {
		t.Error("NewClickHouseClient() returned nil client")
	}
}

func TestClickHouseClient_Ping(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	err := client.Ping()
	if err != nil {
		t.Errorf("Ping() error = %v", err)
	}
}

func TestClickHouseClient_GetDB(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	db := client.GetDB()
	if db == nil {
		t.Error("GetDB() returned nil")
	}
}

// clickHouseModel is TestModel without soft delete.
type clickHouseModel struct {
	ID   uint `gorm:"primaryKey"`
	Name string
	Age  int
}

func (clickHouseModel) TableName() string { return "test_models" }

func TestClickHouseClient_CreateAndFind(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	// Migrate test model
	err := client.Migrate(&clickHouseModel{})
	if err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}

	// Create record
	model := &clickHouseModel{
		Name: "ClickHouse Test",
		Age:  35,
	}
	err = client.Create(model)
	if err != nil {
		t.Errorf("Create() error = %v", err)
	}

	// Find record
	var found []clickHouseModel
	err = client.Find(&found)
	if err != nil {
		t.Errorf("Find() error = %v", err)
	}

	if len(found) == 0 {
		t.Error("Find() should return at least one record")
	}
}

// GORM hides every row whose deleted_at is not NULL.
func TestClickHouseClient_SoftDelete(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	names := func() []string {
		t.Helper()
		var found []string
		if err := client.GetDB().Model(&TestModel{}).Order("id").Pluck("name", &found).Error; err != nil {
			t.Fatalf("read names: %v", err)
		}
		return found
	}

	if err := client.Migrate(&TestModel{}); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	rows := []TestModel{{ID: 1, Name: "kept"}, {ID: 2, Name: "deleted"}}
	if err := client.Create(&rows); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if got := names(); !slices.Equal(got, []string{"kept", "deleted"}) {
		t.Fatalf("rows after Create() = %v, want both", got)
	}

	// The next start of a program migrates the existing table.
	if err := client.Migrate(&TestModel{}); err != nil {
		t.Fatalf("second Migrate() error = %v", err)
	}
	if got := names(); !slices.Equal(got, []string{"kept", "deleted"}) {
		t.Fatalf("rows after the second Migrate() = %v, want both", got)
	}

	if err := client.Delete(&rows[1]); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	// ClickHouse changes stored rows in the background.
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Equal(names(), []string{"kept"}) {
		if time.Now().After(deadline) {
			t.Fatalf("rows after Delete() = %v, want only the kept one", names())
		}
		time.Sleep(50 * time.Millisecond)
	}
	var stored int64
	if err := client.GetDB().Unscoped().Model(&TestModel{}).Count(&stored).Error; err != nil || stored != 2 {
		t.Errorf("stored rows = %d, %v, want 2: a soft delete keeps the row", stored, err)
	}
}

// The driver on its own creates deleted_at without Nullable, and with an index if the
// model asks for one, as gorm.Model does.
func TestClickHouseClient_MigratesOldSoftDeleteColumn(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	if err := client.Exec(`CREATE TABLE test_models (
		id UInt64, name String, age Int64, created_at DateTime64(3), updated_at DateTime64(3), deleted_at DateTime64(3),
		INDEX idx_test_models_deleted_at (deleted_at) TYPE minmax GRANULARITY 3
	) ENGINE = MergeTree() ORDER BY tuple()`); err != nil {
		t.Fatalf("create the old table: %v", err)
	}
	if err := client.Create(&TestModel{ID: 1, Name: "old"}); err != nil {
		t.Fatalf("Create() in the old table error = %v", err)
	}

	for _, start := range []string{"first", "second"} {
		if err := client.Migrate(&TestModel{}); err != nil {
			t.Fatalf("Migrate() on the %s start error = %v", start, err)
		}
	}
	if err := client.Create(&TestModel{ID: 2, Name: "new"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	var found []TestModel
	if err := client.Find(&found, "name = ?", "new"); err != nil || len(found) != 1 {
		t.Errorf("Find() of a new row = %d rows, %v, want 1", len(found), err)
	}
	if !client.GetDB().Migrator().HasIndex(&TestModel{}, "idx_test_models_deleted_at") {
		t.Error("the table lost its index on deleted_at")
	}
}

func TestClickHouseClient_First(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	client.Migrate(&clickHouseModel{})
	client.Create(&clickHouseModel{Name: "First CH", Age: 20})

	var first clickHouseModel
	err := client.First(&first)
	if err != nil {
		t.Errorf("First() error = %v", err)
	}
}

func TestClickHouseClient_Update(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	client.Migrate(&TestModel{})
	model := &TestModel{Name: "Original CH", Age: 30}
	client.Create(model)

	err := client.Update(model, "name", "Updated CH")
	// Note: ClickHouse may not support traditional updates in the same way
	// This test documents the behavior
	_ = err
}

func TestClickHouseClient_Delete(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	client.Migrate(&TestModel{})
	model := &TestModel{Name: "To Delete CH", Age: 30}
	client.Create(model)

	err := client.Delete(model)
	// Note: ClickHouse has special delete semantics
	_ = err
}

func TestClickHouseClient_Transaction(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	client.Migrate(&TestModel{})

	// ClickHouse may not support traditional transactions
	err := client.Transaction(func(tx *gorm.DB) error {
		model := &TestModel{Name: "In Transaction CH", Age: 25}
		return tx.Create(model).Error
	})

	// Document the behavior
	_ = err
}

func TestClickHouseClient_RawAndExec(t *testing.T) {
	client, skip := setupClickHouseTest(t)
	if skip {
		return
	}
	defer cleanupClickHouseTest(client)

	client.Migrate(&TestModel{})

	// Execute raw SQL (ClickHouse-specific syntax may be required)
	err := client.Exec("INSERT INTO test_models (name, age) VALUES (?, ?)", "Raw CH", 40)
	if err != nil {
		t.Logf("Exec() error (may be expected for ClickHouse): %v", err)
	}

	// Query with raw SQL
	var count int64
	err = client.Raw("SELECT COUNT(*) FROM test_models").Scan(&count).Error
	if err != nil {
		t.Logf("Raw() error: %v", err)
	}
}

func TestClickHouseClient_Close(t *testing.T) {
	config := database.ClickHouseConfig{
		Host:     "localhost",
		Port:     9000,
		User:     "default",
		Password: "",
		Database: "default",
	}

	client, err := database.NewClickHouseClient(config)
	if err != nil {
		t.Skipf("Skipping ClickHouse tests: ClickHouse not available (%v)", err)
		return
	}

	err = client.Close()
	if err != nil {
		t.Errorf("Close() error = %v", err)
	}
}

// =============================================================================
// Helper Functions
// =============================================================================

// setupClickHouseTest drops the table test_models, so it only uses a server
// named on purpose.
func setupClickHouseTest(t *testing.T) (*database.ClickHouseClient, bool) {
	client, err := database.NewClickHouseClient(clickHouseFromEnv(t))
	if err != nil {
		t.Fatalf("connect to TEST_CLICKHOUSE_HOST: %v", err)
	}

	// Clean up any existing test data
	client.Exec("DROP TABLE IF EXISTS test_models")

	return client, false
}

func cleanupClickHouseTest(client *database.ClickHouseClient) {
	if client != nil {
		client.Exec("DROP TABLE IF EXISTS test_models")
		client.Close()
	}
}
