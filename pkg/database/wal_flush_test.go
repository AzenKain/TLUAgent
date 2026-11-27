package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func setupFlushableDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "flush.db")
	t.Setenv("DATA_DIR", filepath.Dir(dbPath))
	t.Setenv("SQLITE_DB_PATH", dbPath)

	db, err := NewSQLiteDB()
	if err != nil {
		t.Fatalf("failed to open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.ExecContext(context.Background(), `CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`); err != nil {
		t.Fatalf("failed to create table: %v", err)
	}
	for i := 0; i < 50; i++ {
		if _, err := db.ExecContext(context.Background(), `INSERT INTO items (name) VALUES (?)`, "row"); err != nil {
			t.Fatalf("failed to insert row: %v", err)
		}
	}
	return db, dbPath
}

func TestCheckpointWALAndCloseLeavesNoSidecarFiles(t *testing.T) {
	db, dbPath := setupFlushableDB(t)

	if _, err := os.Stat(dbPath + "-wal"); err != nil {
		t.Fatalf("expected a write-ahead log to exist while the database is open: %v", err)
	}

	if err := CheckpointWALAndClose(db); err != nil {
		t.Fatalf("checkpoint and close failed: %v", err)
	}

	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(dbPath + suffix); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed after shutdown, stat error: %v", suffix, err)
		}
	}

	reopened, err := NewSQLiteDB()
	if err != nil {
		t.Fatalf("failed to reopen database: %v", err)
	}
	defer reopened.Close()

	var count int
	if err := reopened.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM items`).Scan(&count); err != nil {
		t.Fatalf("failed to read flushed rows: %v", err)
	}
	if count != 50 {
		t.Fatalf("expected 50 flushed rows, got %d", count)
	}

	var journalMode string
	if err := reopened.QueryRowContext(context.Background(), `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("failed to read journal mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("expected the next run to use WAL again, got %q", journalMode)
	}
}

func TestNewSQLiteDBDropsStaleSharedMemoryFile(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "stale.db")
	t.Setenv("DATA_DIR", filepath.Dir(dbPath))
	t.Setenv("SQLITE_DB_PATH", dbPath)

	shmPath := dbPath + "-shm"
	if err := os.WriteFile(shmPath, []byte("incompatible-shared-memory"), 0o600); err != nil {
		t.Fatalf("failed to seed stale shm file: %v", err)
	}

	db, err := NewSQLiteDB()
	if err != nil {
		t.Fatalf("failed to open database with a stale shm file: %v", err)
	}
	defer db.Close()

	if _, err := os.Stat(shmPath); !os.IsNotExist(err) {
		t.Fatalf("expected the stale shared-memory file to be dropped")
	}
	if _, err := db.ExecContext(context.Background(), `CREATE TABLE t (id INTEGER)`); err != nil {
		t.Fatalf("database is not usable after dropping stale shm: %v", err)
	}
}

func TestCheckpointWALAndCloseWithConcurrentPoolConnections(t *testing.T) {
	t.Setenv("SQLITE_MAX_OPEN_CONNS", "8")
	db, dbPath := setupFlushableDB(t)

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		workerID := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if _, err := db.ExecContext(context.Background(), `INSERT INTO items (name) VALUES (?)`, fmt.Sprintf("w-%d-%d", workerID, i)); err != nil {
					t.Errorf("concurrent insert failed: %v", err)
					return
				}
				var n int
				if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM items`).Scan(&n); err != nil {
					t.Errorf("concurrent read failed: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	if err := CheckpointWALAndClose(db); err != nil {
		t.Fatalf("checkpoint and close failed: %v", err)
	}

	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(dbPath + suffix); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed after shutdown, stat error: %v", suffix, err)
		}
	}

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("failed to open raw sqlite handle: %v", err)
	}
	defer rawDB.Close()

	var mode string
	if err := rawDB.QueryRowContext(context.Background(), `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("failed to read journal_mode: %v", err)
	}
	if !strings.EqualFold(mode, "delete") {
		t.Fatalf("expected journal_mode delete on disk after shutdown, got %q", mode)
	}

	var count int
	if err := rawDB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM items`).Scan(&count); err != nil {
		t.Fatalf("failed to count rows on raw handle: %v", err)
	}
	if count != 140 {
		t.Fatalf("expected 140 flushed rows, got %d", count)
	}
}

func TestCheckpointWALAndCloseRetriesWhileReaderReleases(t *testing.T) {
	db, dbPath := setupFlushableDB(t)

	readerDB, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(1000)")
	if err != nil {
		t.Fatalf("failed to open reader handle: %v", err)
	}
	defer readerDB.Close()

	tx, err := readerDB.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("failed to start read transaction: %v", err)
	}
	var count int
	if err := tx.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM items`).Scan(&count); err != nil {
		_ = tx.Rollback()
		t.Fatalf("failed to read inside transaction: %v", err)
	}

	releaseDone := make(chan struct{})
	go func() {
		defer close(releaseDone)
		time.Sleep(150 * time.Millisecond)
		_ = tx.Rollback()
		_ = readerDB.Close()
	}()

	if err := CheckpointWALAndClose(db); err != nil {
		t.Fatalf("checkpoint and close failed while reader released: %v", err)
	}
	<-releaseDone

	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(dbPath + suffix); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed after reader released, stat error: %v", suffix, err)
		}
	}

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("failed to open raw sqlite handle: %v", err)
	}
	defer rawDB.Close()

	var mode string
	if err := rawDB.QueryRowContext(context.Background(), `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("failed to read journal_mode: %v", err)
	}
	if !strings.EqualFold(mode, "delete") {
		t.Fatalf("expected journal_mode delete after reader released, got %q", mode)
	}
}
