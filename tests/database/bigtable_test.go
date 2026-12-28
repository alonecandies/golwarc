package database_test

import (
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/bigtable"
	"cloud.google.com/go/bigtable/bttest"
	"github.com/alonecandies/golwarc/database"
)

const btTable, btFamily = "pages", "cf"

// newBigTable starts the emulator shipped with the BigTable module.
func newBigTable(t *testing.T) *database.BigTableClient {
	t.Helper()
	srv, err := bttest.NewServer("127.0.0.1:0")
	if err != nil {
		t.Fatalf("start emulator: %v", err)
	}
	t.Cleanup(srv.Close)
	t.Setenv("BIGTABLE_EMULATOR_HOST", srv.Addr)

	client, err := database.NewBigTableClient(database.BigTableConfig{ProjectID: "proj", InstanceID: "inst"})
	if err != nil {
		t.Fatalf("NewBigTableClient() error = %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.CreateTable(btTable, btFamily); err != nil {
		t.Fatalf("CreateTable() error = %v", err)
	}
	return client
}

// cells maps column name, without its family prefix, to the latest value.
func cells(row bigtable.Row) map[string]string {
	out := map[string]string{}
	for _, item := range row[btFamily] {
		column := strings.TrimPrefix(item.Column, btFamily+":")
		if _, seen := out[column]; !seen {
			out[column] = string(item.Value)
		}
	}
	return out
}

func keys(rows []bigtable.Row) []string {
	var out []string
	for _, row := range rows {
		out = append(out, row.Key())
	}
	sort.Strings(out)
	return out
}

func writeRows(t *testing.T, client *database.BigTableClient, rowKeys ...string) {
	t.Helper()
	for _, key := range rowKeys {
		if err := client.WriteRow(btTable, key, btFamily, map[string]string{"title": "t-" + key}); err != nil {
			t.Fatalf("WriteRow(%s) error = %v", key, err)
		}
	}
}

func TestBigTable_Tables(t *testing.T) {
	client := newBigTable(t)

	if ok, err := client.TableExists(btTable); err != nil || !ok {
		t.Errorf("TableExists() = %v, %v, want true", ok, err)
	}
	if ok, err := client.TableExists("page"); err != nil || ok {
		t.Errorf("TableExists(prefix of a name) = %v, %v, want false", ok, err)
	}
	if err := client.CreateTable(btTable, btFamily); err == nil {
		t.Error("creating an existing table should fail")
	}
	if err := client.DeleteTable(btTable); err != nil {
		t.Fatalf("DeleteTable() error = %v", err)
	}
	if ok, err := client.TableExists(btTable); err != nil || ok {
		t.Errorf("TableExists() after delete = %v, %v", ok, err)
	}
	if err := client.WriteRow(btTable, "a", btFamily, map[string]string{"c": "v"}); err == nil {
		t.Error("writing to a deleted table should fail")
	}
}

func TestBigTable_ReadWriteDelete(t *testing.T) {
	client := newBigTable(t)
	want := map[string]string{"title": "Home", "url": "https://example.com"}
	if err := client.WriteRow(btTable, "a", btFamily, want); err != nil {
		t.Fatalf("WriteRow() error = %v", err)
	}

	row, err := client.ReadRow(btTable, "a")
	if err != nil || !reflect.DeepEqual(cells(row), want) {
		t.Errorf("ReadRow() = %v, %v, want %v", cells(row), err, want)
	}
	if err = client.DeleteCellsInColumn(btTable, "a", btFamily, "url"); err != nil {
		t.Fatalf("DeleteCellsInColumn() error = %v", err)
	}
	row, err = client.ReadRow(btTable, "a")
	if err != nil || !reflect.DeepEqual(cells(row), map[string]string{"title": "Home"}) {
		t.Errorf("after column delete = %v, %v", cells(row), err)
	}
	if err = client.DeleteRow(btTable, "a"); err != nil {
		t.Fatalf("DeleteRow() error = %v", err)
	}
	if row, err = client.ReadRow(btTable, "a"); err != nil || row != nil {
		t.Errorf("deleted row = %v, %v, want nil", row, err)
	}
	if err := client.WriteRow(btTable, "a", "no-such-family", want); err == nil {
		t.Error("writing to an unknown column family should fail")
	}
}

func TestBigTable_Timestamp(t *testing.T) {
	client := newBigTable(t)
	at := time.Date(2024, 3, 1, 12, 0, 0, 0, time.UTC)
	if err := client.WriteRowWithTimestamp(btTable, "a", btFamily, map[string]string{"c": "v"}, at); err != nil {
		t.Fatalf("WriteRowWithTimestamp() error = %v", err)
	}
	row, err := client.ReadRow(btTable, "a")
	if err != nil || len(row[btFamily]) != 1 {
		t.Fatalf("ReadRow() = %v, %v", row, err)
	}
	if got := row[btFamily][0].Timestamp.Time(); !got.Equal(at) {
		t.Errorf("timestamp = %v, want %v", got.UTC(), at)
	}
}

func TestBigTable_MultiRowReads(t *testing.T) {
	client := newBigTable(t)
	writeRows(t, client, "a", "b", "c", "d")

	rows, err := client.ReadRows(btTable, []string{"a", "c", "zz"})
	if err != nil || !reflect.DeepEqual(keys(rows), []string{"a", "c"}) {
		t.Errorf("ReadRows() = %v, %v, want [a c]", keys(rows), err)
	}

	rows, err = client.ReadRowsWithFilter(btTable, bigtable.NewRange("b", "d"), bigtable.ValueFilter("t-c"))
	if err != nil || !reflect.DeepEqual(keys(rows), []string{"c"}) {
		t.Errorf("ReadRowsWithFilter() = %v, %v, want [c]", keys(rows), err)
	}

	var seen []string
	err = client.ScanRows(btTable, func(row bigtable.Row) bool {
		seen = append(seen, row.Key())
		return len(seen) < 2
	})
	if err != nil || !reflect.DeepEqual(seen, []string{"a", "b"}) {
		t.Errorf("ScanRows() visited %v, %v; returning false must stop it", seen, err)
	}

	if _, err := client.ReadRows("missing", []string{"a"}); err == nil {
		t.Error("ReadRows() on a missing table should fail")
	}
}

func TestBigTable_BulkWrite(t *testing.T) {
	client := newBigTable(t)
	good := bigtable.NewMutation()
	good.Set(btFamily, "title", bigtable.Now(), []byte("ok"))
	bad := bigtable.NewMutation()
	bad.Set("no-such-family", "title", bigtable.Now(), []byte("x"))

	errs, err := client.BulkWrite(btTable, map[string]*bigtable.Mutation{"good": good, "bad": bad})
	if err != nil {
		t.Fatalf("BulkWrite() error = %v", err)
	}
	// Per-row failures come back in errs, not in err.
	if len(errs) != 2 || (errs[0] == nil) == (errs[1] == nil) {
		t.Errorf("per-row errors = %v, want exactly one failure", errs)
	}
	row, err := client.ReadRow(btTable, "good")
	if err != nil || cells(row)["title"] != "ok" {
		t.Errorf("good row = %v, %v", cells(row), err)
	}
}

func TestBigTable_Close(t *testing.T) {
	client := newBigTable(t)
	if err := client.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if _, err := client.ReadRow(btTable, "a"); err == nil {
		t.Error("ReadRow() after Close() should fail")
	}
}
