package storage

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var sqliteMigrations embed.FS

func openSQLiteDatabase(path string, busyTimeout time.Duration) (*sql.DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("SQLite database path is empty")
	}
	if err := ensureSQLiteParent(path); err != nil {
		return nil, err
	}
	uri, err := sqliteConnectionURI(path, busyTimeout, false)
	if err != nil {
		return nil, err
	}
	database, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, fmt.Errorf("open SQLite database: %w", err)
	}
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)

	if busyTimeout <= 0 {
		busyTimeout = 5 * time.Second
	}
	pragmaStatements := []string{
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA foreign_keys = ON",
		fmt.Sprintf("PRAGMA busy_timeout = %d", busyTimeout.Milliseconds()),
	}
	for _, statement := range pragmaStatements {
		if _, err := database.Exec(statement); err != nil {
			_ = database.Close()
			return nil, fmt.Errorf("configure SQLite %q: %w", statement, err)
		}
	}
	if err := database.Ping(); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("ping SQLite database: %w", err)
	}
	return database, nil
}

// DSN pragmas are applied by modernc to EVERY new physical connection, including
// replacements. Executing a PRAGMA once on sql.DB only configures one connection.
func sqliteConnectionURI(name string, busyTimeout time.Duration, readOnly bool) (string, error) {
	absolute, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	name = filepath.ToSlash(absolute)
	if runtime.GOOS == "windows" && !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	if busyTimeout <= 0 {
		busyTimeout = 5 * time.Second
	}
	params := url.Values{}
	params.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()))
	params.Add("_pragma", "foreign_keys(1)")
	if readOnly {
		params.Set("mode", "ro")
		params.Add("_pragma", "query_only(1)")
	} else {
		params.Set("mode", "rwc")
		params.Add("_pragma", "synchronous(NORMAL)")
	}
	return (&url.URL{Scheme: "file", Path: name, RawQuery: params.Encode()}).String(), nil
}

func openSQLiteReaders(path string, busyTimeout time.Duration, connections int) (*sql.DB, error) {
	uri, err := sqliteConnectionURI(path, busyTimeout, true)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, err
	}
	if connections <= 0 {
		connections = 4
	}
	db.SetMaxOpenConns(connections)
	db.SetMaxIdleConns(connections)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open SQLite read pool: %w", err)
	}
	return db, nil
}

func ensureSQLiteParent(path string) error {
	parent := filepath.Dir(filepath.Clean(path))
	if err := ensureDirectory(parent); err != nil {
		return fmt.Errorf("create SQLite database directory: %w", err)
	}
	return nil
}

func ensureDirectory(path string) error {
	if strings.TrimSpace(path) == "" || path == "." {
		return nil
	}
	return os.MkdirAll(path, 0o755)
}

func migrateSQLite(database *sql.DB) error {
	if database == nil {
		return fmt.Errorf("SQLite database is nil")
	}
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
        version INTEGER PRIMARY KEY,
        name TEXT NOT NULL,
        applied_at TEXT NOT NULL
    )`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	entries, err := sqliteMigrations.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("read SQLite migrations: %w", err)
	}
	var currentVersion int
	if err := database.QueryRow("SELECT COALESCE(MAX(version),0) FROM schema_migrations").Scan(&currentVersion); err != nil {
		return err
	}
	if currentVersion > len(entries) {
		return fmt.Errorf("SQLite schema %d is newer than supported schema %d", currentVersion, len(entries))
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version, name, err := parseMigrationName(entry.Name())
		if err != nil {
			return err
		}
		var applied bool
		if err := database.QueryRow("SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = ?)", version).Scan(&applied); err != nil {
			return fmt.Errorf("check SQLite migration %d: %w", version, err)
		}
		if applied {
			continue
		}
		migration, err := sqliteMigrations.ReadFile(path.Join("migrations", entry.Name()))
		if err != nil {
			return fmt.Errorf("read SQLite migration %s: %w", entry.Name(), err)
		}
		transaction, err := database.Begin()
		if err != nil {
			return fmt.Errorf("begin SQLite migration %d: %w", version, err)
		}
		if _, err := transaction.ExecContext(context.Background(), string(migration)); err != nil {
			_ = transaction.Rollback()
			return fmt.Errorf("apply SQLite migration %d: %w", version, err)
		}
		if version == 3 {
			if err := upgradeReadModelContract(transaction); err != nil {
				_ = transaction.Rollback()
				return fmt.Errorf("upgrade SQLite read models: %w", err)
			}
		}
		if version == 4 {
			if err := backfillConversations(transaction); err != nil {
				_ = transaction.Rollback()
				return fmt.Errorf("upgrade SQLite conversations: %w", err)
			}
		}
		if _, err := transaction.Exec("INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)", version, name, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			_ = transaction.Rollback()
			return fmt.Errorf("record SQLite migration %d: %w", version, err)
		}
		if err := transaction.Commit(); err != nil {
			return fmt.Errorf("commit SQLite migration %d: %w", version, err)
		}
	}
	return nil
}

func parseMigrationName(filename string) (int, string, error) {
	parts := strings.SplitN(filename, "_", 2)
	if len(parts) != 2 {
		return 0, "", fmt.Errorf("invalid SQLite migration filename %q", filename)
	}
	version, err := strconv.Atoi(parts[0])
	if err != nil || version <= 0 {
		return 0, "", fmt.Errorf("invalid SQLite migration filename %q", filename)
	}
	name := strings.TrimSuffix(parts[1], ".sql")
	if name == "" {
		return 0, "", fmt.Errorf("invalid SQLite migration filename %q", filename)
	}
	return version, name, nil
}

type SQLiteSnapshotStore struct {
	database *sql.DB
	writer   *Writer
}

func NewSQLiteSnapshotStore(database *sql.DB) *SQLiteSnapshotStore {
	return &SQLiteSnapshotStore{database: database}
}

func (s *SQLiteSnapshotStore) Save(name string, data []byte) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("SQLite snapshot store is not configured")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("snapshot name is empty")
	}
	if s.writer != nil {
		return s.writer.Write(context.Background(), int64(len(data)), func(_ context.Context, db *sql.DB) error {
			return saveSQLiteSnapshot(db, name, data)
		})
	}
	return saveSQLiteSnapshot(s.database, name, data)
}

func saveSQLiteSnapshot(database *sql.DB, name string, data []byte) error {
	tx, err := database.Begin()
	if err != nil {
		return fmt.Errorf("begin SQLite snapshot save %s: %w", name, err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`INSERT INTO snapshots(name, data, backup, updated_at)
        VALUES (?, ?, NULL, ?)
        ON CONFLICT(name) DO UPDATE SET
            backup = snapshots.data,
            data = excluded.data,
            updated_at = excluded.updated_at`, name, data, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("save SQLite snapshot %s: %w", name, err)
	}
	if err := syncSQLiteReadModels(tx, name, data); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit SQLite snapshot %s: %w", name, err)
	}
	return nil
}

func syncSQLiteReadModels(tx *sql.Tx, name string, data []byte) error {
	if name != "memory/conversation_history.json" {
		return nil
	}
	var snapshot struct {
		Sessions  map[string]json.RawMessage `json:"sessions"`
		Intents   map[string]json.RawMessage `json:"intents"`
		OpenLoops map[string]json.RawMessage `json:"open_loops"`
	}
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return fmt.Errorf("parse state snapshot for SQLite read models: %w", err)
	}
	for _, table := range []string{"sessions", "intents", "open_loops"} {
		if _, err := tx.Exec("DELETE FROM " + table); err != nil {
			return fmt.Errorf("reset SQLite %s read model: %w", table, err)
		}
	}
	for id, payload := range snapshot.Sessions {
		var metadata struct {
			UserID    int64     `json:"user_id"`
			UpdatedAt time.Time `json:"last_updated"`
		}
		if err := json.Unmarshal(payload, &metadata); err != nil {
			return fmt.Errorf("parse session %s for SQLite read model: %w", id, err)
		}
		updatedAt := readModelTime(metadata.UpdatedAt)
		summary, err := sessionSummary(payload)
		if err != nil {
			return fmt.Errorf("summarize session %s: %w", id, err)
		}
		if _, err := tx.Exec("INSERT INTO sessions(id, user_id, updated_at, payload_json, summary_json) VALUES (?, ?, ?, ?, ?)", id, metadata.UserID, updatedAt, string(payload), string(summary)); err != nil {
			return fmt.Errorf("write SQLite session %s: %w", id, err)
		}
		if err := syncConversation(tx, id, payload); err != nil {
			return fmt.Errorf("sync conversation %s: %w", id, err)
		}
	}
	for _, table := range []string{"conversation_messages", "conversation_revisions"} {
		if _, err := tx.Exec("DELETE FROM " + table + " WHERE session_id NOT IN (SELECT id FROM sessions)"); err != nil {
			return err
		}
	}
	if err := syncSQLiteStateRows(tx, "intents", snapshot.Intents); err != nil {
		return err
	}
	if err := syncSQLiteStateRows(tx, "open_loops", snapshot.OpenLoops); err != nil {
		return err
	}
	for _, kind := range []string{"sessions", "intents", "open_loops"} {
		if err := touchReadModel(context.Background(), tx, kind); err != nil {
			return err
		}
	}
	return nil
}

func syncSQLiteStateRows(tx *sql.Tx, table string, records map[string]json.RawMessage) error {
	for id, payload := range records {
		var metadata struct {
			UserID    int64     `json:"user_id"`
			SessionID string    `json:"session_id"`
			Status    string    `json:"status"`
			UpdatedAt time.Time `json:"updated_at"`
		}
		if err := json.Unmarshal(payload, &metadata); err != nil {
			return fmt.Errorf("parse %s %s for SQLite read model: %w", table, id, err)
		}
		updatedAt := readModelTime(metadata.UpdatedAt)
		if _, err := tx.Exec("INSERT INTO "+table+"(id, user_id, session_id, status, updated_at, payload_json) VALUES (?, ?, ?, ?, ?, ?)", id, metadata.UserID, metadata.SessionID, metadata.Status, updatedAt, string(payload)); err != nil {
			return fmt.Errorf("write SQLite %s %s: %w", table, id, err)
		}
	}
	return nil
}

func (s *SQLiteSnapshotStore) Load(name string) ([]byte, error) {
	if s == nil || s.database == nil {
		return nil, fmt.Errorf("SQLite snapshot store is not configured")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("snapshot name is empty")
	}
	if s.writer != nil && name == "memory/conversation_history.json" {
		// Loading this snapshot may repair derived tables. Read and repair in
		// one writer job so an older load cannot overwrite a newer saved view.
		var data []byte
		err := s.writer.Write(context.Background(), 0, func(_ context.Context, db *sql.DB) error {
			var err error
			data, err = NewSQLiteSnapshotStore(db).Load(name)
			return err
		})
		return data, err
	}
	var data []byte
	var backup []byte
	err := s.database.QueryRow("SELECT data, backup FROM snapshots WHERE name = ?", name).Scan(&data, &backup)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load SQLite snapshot %s: %w", name, err)
	}
	if snapshotDataValid(name, data) {
		if err := s.syncReadModels(name, data); err != nil {
			return nil, err
		}
		return data, nil
	}
	if len(backup) > 0 && snapshotDataValid(name, backup) {
		if err := s.syncReadModels(name, backup); err != nil {
			return nil, err
		}
		return backup, nil
	}
	return nil, fmt.Errorf("SQLite snapshot %s and its backup contain invalid JSON", name)
}

func (s *SQLiteSnapshotStore) syncReadModels(name string, data []byte) error {
	if name != "memory/conversation_history.json" {
		return nil
	}
	return syncSQLiteReadModelsNow(s.database, name, data)
}

func syncSQLiteReadModelsNow(database *sql.DB, name string, data []byte) error {
	tx, err := database.Begin()
	if err != nil {
		return fmt.Errorf("begin SQLite read model sync: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := syncSQLiteReadModels(tx, name, data); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit SQLite read model sync: %w", err)
	}
	return nil
}
