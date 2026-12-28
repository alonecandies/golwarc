package database

import (
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"gorm.io/driver/clickhouse"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// ClickHouseClient wraps GORM ClickHouse database operations
type ClickHouseClient struct {
	db *gorm.DB
}

// ClickHouseConfig holds ClickHouse connection configuration
type ClickHouseConfig struct {
	Host     string
	Port     int
	User     string
	Password string
	Database string
}

// NewClickHouseClient creates a new ClickHouse client using GORM
func NewClickHouseClient(config ClickHouseConfig) (*ClickHouseClient, error) {
	params := url.Values{
		"database": {config.Database},
		"username": {config.User},
		"password": {config.Password},
	}
	dsn := fmt.Sprintf("tcp://%s:%d?%s", config.Host, config.Port, params.Encode())

	db, err := gorm.Open(clickHouseDialector{clickhouse.Open(dsn).(*clickhouse.Dialector)}, &gorm.Config{
		Logger: logger.Default.LogMode(logger.Info),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to connect to ClickHouse: %w", err)
	}

	// Configure connection pool
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("failed to get database instance: %w", err)
	}

	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetMaxOpenConns(50)
	sqlDB.SetConnMaxLifetime(time.Hour)

	return &ClickHouseClient{db: db}, nil
}

// clickHouseDialector makes soft delete work. GORM shows the rows whose deleted_at
// is NULL, but the driver declares no column Nullable, and ClickHouse then stores
// 1970-01-01 for an empty value.
type clickHouseDialector struct {
	*clickhouse.Dialector
}

// DataTypeOf returns the column type of a field
func (d clickHouseDialector) DataTypeOf(field *schema.Field) string {
	dataType := d.Dialector.DataTypeOf(field)
	// With a zeroValue tag GORM looks for that value instead of NULL
	_, hasZeroValue := field.TagSettings["ZEROVALUE"]
	if field.IndirectFieldType != reflect.TypeOf(gorm.DeletedAt{}) || hasZeroValue || strings.HasPrefix(dataType, "Nullable(") {
		return dataType
	}
	return "Nullable(" + dataType + ")"
}

// Migrator returns the driver's migrator, set up to use the column types above
func (d clickHouseDialector) Migrator(db *gorm.DB) gorm.Migrator {
	migrator := d.Dialector.Migrator(db).(clickhouse.Migrator)
	migrator.Migrator.Dialector = d
	return clickHouseMigrator{migrator}
}

// clickHouseMigrator makes deleted_at Nullable in tables that were created without it
type clickHouseMigrator struct {
	clickhouse.Migrator
}

// MigrateColumn changes a column to the type of its field. ClickHouse refuses that for
// a column with an index, so the index goes first; AutoMigrate creates it again.
func (m clickHouseMigrator) MigrateColumn(value interface{}, field *schema.Field, columnType gorm.ColumnType) error {
	wanted := m.Migrator.Migrator.DataTypeOf(field)
	if strings.HasPrefix(wanted, "Nullable(") && !strings.HasPrefix(columnType.DatabaseTypeName(), "Nullable(") {
		for _, index := range field.Schema.ParseIndexes() {
			uses := slices.ContainsFunc(index.Fields, func(option schema.IndexOption) bool { return option.DBName == field.DBName })
			if !uses || !m.HasIndex(value, index.Name) {
				continue
			}
			if err := m.DropIndex(value, index.Name); err != nil {
				return err
			}
		}
	}
	return m.Migrator.MigrateColumn(value, field, columnType)
}

// GetDB returns the underlying GORM database instance
func (c *ClickHouseClient) GetDB() *gorm.DB {
	return c.db
}

// Close closes the database connection
func (c *ClickHouseClient) Close() error {
	sqlDB, err := c.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// CreateTable creates a table for the given model
func (c *ClickHouseClient) CreateTable(model interface{}) error {
	return c.db.AutoMigrate(model)
}

// Ping checks the database connection
func (c *ClickHouseClient) Ping() error {
	sqlDB, err := c.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Ping()
}

// Create inserts a new record
func (c *ClickHouseClient) Create(value interface{}) error {
	return c.db.Create(value).Error
}

// CreateInBatches inserts records in batches (efficient for ClickHouse).
// The batches are sent one by one, so an error leaves the earlier ones in place.
func (c *ClickHouseClient) CreateInBatches(value interface{}, batchSize int) error {
	rows := reflect.Indirect(reflect.ValueOf(value))
	if rows.Kind() != reflect.Slice || batchSize <= 0 {
		return c.db.CreateInBatches(value, batchSize).Error
	}
	// GORM's own CreateInBatches puts every batch into one transaction, but the
	// ClickHouse driver sends one batch per transaction.
	for start := 0; start < rows.Len(); start += batchSize {
		end := min(start+batchSize, rows.Len())
		if err := c.db.Create(rows.Slice(start, end).Interface()).Error; err != nil {
			return err
		}
	}
	return nil
}

// Find retrieves records based on conditions
func (c *ClickHouseClient) Find(dest interface{}, conds ...interface{}) error {
	return c.db.Find(dest, conds...).Error
}

// First finds the first record
func (c *ClickHouseClient) First(dest interface{}, conds ...interface{}) error {
	return c.db.First(dest, conds...).Error
}

// Where adds a WHERE clause
func (c *ClickHouseClient) Where(query interface{}, args ...interface{}) *gorm.DB {
	return c.db.Where(query, args...)
}

// Raw executes raw SQL query
func (c *ClickHouseClient) Raw(sql string, values ...interface{}) *gorm.DB {
	return c.db.Raw(sql, values...)
}

// Exec executes raw SQL
func (c *ClickHouseClient) Exec(sql string, values ...interface{}) error {
	return c.db.Exec(sql, values...).Error
}

// Delete deletes records (Note: ClickHouse has limited DELETE support)
func (c *ClickHouseClient) Delete(value interface{}, conds ...interface{}) error {
	return c.db.Delete(value, conds...).Error
}

// Count counts records
func (c *ClickHouseClient) Count(model interface{}, count *int64, conds ...interface{}) error {
	query := c.db.Model(model)
	if len(conds) > 0 {
		query = query.Where(conds[0], conds[1:]...)
	}
	return query.Count(count).Error
}

// Update updates a single column (Note: ClickHouse has limited UPDATE support)
func (c *ClickHouseClient) Update(model interface{}, column string, value interface{}) error {
	return c.db.Model(model).Update(column, value).Error
}

// Updates updates multiple columns (Note: ClickHouse has limited UPDATE support)
func (c *ClickHouseClient) Updates(model interface{}, values interface{}) error {
	return c.db.Model(model).Updates(values).Error
}

// Migrate automatically migrates the schema for the given models
func (c *ClickHouseClient) Migrate(models ...interface{}) error {
	return c.db.AutoMigrate(models...)
}

// Transaction executes a function within a transaction
// Note: ClickHouse has limited transaction support
func (c *ClickHouseClient) Transaction(fn func(*gorm.DB) error) error {
	return c.db.Transaction(fn)
}
