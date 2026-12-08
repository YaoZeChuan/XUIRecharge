package database

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOpenEnablesSQLiteSafetyOptions(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "data", "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var mode string
	if err := db.QueryRowContext(context.Background(), `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	var foreignKeys int
	if err := db.QueryRowContext(context.Background(), `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	if foreignKeys != 1 {
		t.Fatal("foreign key enforcement is disabled")
	}
	var count int
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM schema_migrations WHERE version=1`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("schema migration version 1 count = %d, error = %v", count, err)
	}
}

func TestTrafficMigrationPreservesOldSnapshots(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE traffic_snapshots (
 source TEXT NOT NULL, entity_id TEXT NOT NULL, owner_id TEXT NOT NULL, name TEXT NOT NULL,
 upload_bytes INTEGER NOT NULL, download_bytes INTEGER NOT NULL, reset_marker INTEGER NOT NULL DEFAULT 0,
 sampled_at INTEGER NOT NULL, PRIMARY KEY(source, entity_id));
 INSERT INTO traffic_snapshots VALUES('client','alice','alice','alice',100,200,0,123);`)
	if err != nil {
		t.Fatal(err)
	}
	if err = Migrate(db); err != nil {
		t.Fatal(err)
	}
	var up, down, known int64
	if err = db.QueryRow(`SELECT upload_bytes,download_bytes,client_details_known FROM traffic_snapshots WHERE entity_id='alice'`).Scan(&up, &down, &known); err != nil {
		t.Fatal(err)
	}
	if up != 100 || down != 200 || known != 0 {
		t.Fatalf("migration changed existing snapshot: %d %d %d", up, down, known)
	}
	if err = Migrate(db); err != nil {
		t.Fatalf("migration should be repeatable: %v", err)
	}
}

func TestPlanDefaultsAreSeededOnlyOnce(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "plans.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE client_reset_plans SET enabled=0 WHERE code='100g'; DELETE FROM client_reset_plans WHERE code='200g'`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	var enabled, deleted int
	if err := db.QueryRow(`SELECT enabled FROM client_reset_plans WHERE code='100g'`).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM client_reset_plans WHERE code='200g'`).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || deleted != 0 {
		t.Fatalf("migration reset configured plans: enabled=%d recreated=%d", enabled, deleted)
	}
}
