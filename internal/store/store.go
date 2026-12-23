// Package store manages SQLite database persistence for moneytracker.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mattn/go-sqlite3"

	"github.com/neoautomata/moneytracker/internal/allowance"
	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/money"
)

var (
	// ErrUserNotFound indicates that the requested user account does not exist.
	ErrUserNotFound = errors.New("the user account does not exist")
	// ErrChildNotFound indicates that a referenced child account does not exist.
	ErrChildNotFound = errors.New("the child account does not exist")
	// ErrNoChanges indicates an update request with no notes and no adjustments.
	ErrNoChanges = errors.New("the request contains no changes")
	// ErrLastAdmin indicates that an operation deletes or demotes the last administrator.
	ErrLastAdmin = errors.New("the server cannot delete or demote the last administrator")
)

// Store provides data access methods on SQLite.
type Store struct {
	db *sql.DB
}

type dbQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func rollbackTx(tx *sql.Tx) {
	_ = tx.Rollback()
}

func closeRows(rows *sql.Rows) {
	_ = rows.Close()
}

// HomeData bundles all information that the home view requires.
type HomeData struct {
	Settings           model.Settings
	Kids               []model.Kid
	Notes              []model.Note
	EffectiveNoteCount int
	NeedsAdminSetup    bool
	AllowanceError     error
}

func rejectSymlinkPath(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect the database path: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("the database path cannot use a symlink")
	}
	return nil
}

// Open initializes the database connection and schema.
func Open(ctx context.Context, dbPath string, defaults model.Settings) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("the store rejects an empty database path")
	}
	if err := model.ValidateSettings(defaults); err != nil {
		return nil, fmt.Errorf("check default settings: %w", err)
	}

	isURI := strings.HasPrefix(dbPath, "file:")
	cleanPath := filepath.Clean(dbPath)
	isRegularFile := !isURI && cleanPath != ":memory:"
	createdNewFile := false

	if isRegularFile {
		if err := os.MkdirAll(filepath.Dir(cleanPath), 0750); err != nil {
			return nil, fmt.Errorf("create the database directory: %w", err)
		}
		for _, p := range []string{cleanPath, cleanPath + "-wal", cleanPath + "-shm"} {
			if err := rejectSymlinkPath(p); err != nil {
				return nil, err
			}
		}

		f, err := os.OpenFile(cleanPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err == nil {
			createdNewFile = true
			if chmodErr := f.Chmod(0600); chmodErr != nil {
				_ = f.Close()
				_ = os.Remove(cleanPath)
				return nil, fmt.Errorf("set permissions on the new database file: %w", chmodErr)
			}
			if closeErr := f.Close(); closeErr != nil {
				_ = os.Remove(cleanPath)
				return nil, fmt.Errorf("close the new database file: %w", closeErr)
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("create the database file: %w", err)
		} else {
			if err := rejectSymlinkPath(cleanPath); err != nil {
				return nil, err
			}
		}
		for _, p := range []string{cleanPath + "-wal", cleanPath + "-shm"} {
			if err := rejectSymlinkPath(p); err != nil {
				if createdNewFile {
					_ = os.Remove(cleanPath)
				}
				return nil, err
			}
		}
	}

	cleanupNewFile := func() {
		if createdNewFile {
			_ = os.Remove(cleanPath)
			_ = os.Remove(cleanPath + "-wal")
			_ = os.Remove(cleanPath + "-shm")
		}
	}

	dsn := dbPath
	if !isURI {
		slashPath := filepath.ToSlash(cleanPath)
		dsn = (&url.URL{
			Scheme:   "file",
			Path:     slashPath,
			OmitHost: !strings.HasPrefix(slashPath, "/"),
			RawQuery: "_busy_timeout=5000&_foreign_keys=on&_txlock=immediate",
		}).String()
	}

	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		cleanupNewFile()
		return nil, fmt.Errorf("open the database: %w", err)
	}

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		cleanupNewFile()
		return nil, fmt.Errorf("ping the database: %w", err)
	}

	var journalMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL;").Scan(&journalMode); err != nil {
		_ = db.Close()
		cleanupNewFile()
		return nil, fmt.Errorf("set journal mode: %w", err)
	}
	if isRegularFile && !strings.EqualFold(journalMode, "wal") {
		_ = db.Close()
		cleanupNewFile()
		return nil, fmt.Errorf("the store requires WAL journal mode, got %q", journalMode)
	}

	pragmas := []string{
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
	}
	for _, pragma := range pragmas {
		if _, err := db.ExecContext(ctx, pragma); err != nil {
			_ = db.Close()
			cleanupNewFile()
			return nil, fmt.Errorf("execute pragma: %w", err)
		}
	}

	s := &Store{db: db}
	if err := s.initSchema(ctx, defaults); err != nil {
		_ = db.Close()
		cleanupNewFile()
		return nil, fmt.Errorf("initialize the schema: %w", err)
	}

	return s, nil
}

// Close closes the underlying database pool.
func (s *Store) Close() error {
	return s.db.Close()
}

// Ping checks whether the database connection is alive.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *Store) initSchema(ctx context.Context, def model.Settings) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the schema transaction: %w", err)
	}
	defer rollbackTx(tx)

	schema := `
	CREATE TABLE IF NOT EXISTS users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		pass BLOB NOT NULL DEFAULT X'',
		is_admin INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE IF NOT EXISTS kids (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		balance INTEGER NOT NULL,
		allowance INTEGER NOT NULL,
		lastAllowance DATETIME NOT NULL,
		allowance_day INTEGER NOT NULL DEFAULT 0,
		birthday_month INTEGER NOT NULL DEFAULT 0,
		birthday_day INTEGER NOT NULL DEFAULT 0,
		last_birthday_year INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE IF NOT EXISTS notes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		value TEXT,
		ledger BLOB,
		created DATETIME DEFAULT CURRENT_TIMESTAMP NOT NULL,
		author TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);`

	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("create tables: %w", err)
	}

	// Check columns of the users table. Add the is_admin column when it does not exist.
	userRows, err := tx.QueryContext(ctx, `PRAGMA table_info(users);`)
	if err != nil {
		return fmt.Errorf("check table info for users: %w", err)
	}
	var hasIsAdmin bool
	for userRows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dfltVal sql.NullString
		if err := userRows.Scan(&cid, &name, &colType, &notNull, &dfltVal, &pk); err != nil {
			closeRows(userRows)
			return fmt.Errorf("scan table info for users: %w", err)
		}
		if name == "is_admin" {
			hasIsAdmin = true
		}
	}
	closeRows(userRows)
	if err := userRows.Err(); err != nil {
		return fmt.Errorf("read table info rows for users: %w", err)
	}

	if !hasIsAdmin {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE users ADD COLUMN is_admin INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return fmt.Errorf("add is_admin column: %w", err)
		}
	}

	// Check columns of the child accounts table. Add missing scheduling columns.
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(kids);`)
	if err != nil {
		return fmt.Errorf("check table info for child accounts: %w", err)
	}
	var hasAllowanceDay, hasMonth, hasDay, hasYear bool
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dfltVal sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltVal, &pk); err != nil {
			closeRows(rows)
			return fmt.Errorf("scan table info for child accounts: %w", err)
		}
		switch name {
		case "allowance_day":
			hasAllowanceDay = true
		case "birthday_month":
			hasMonth = true
		case "birthday_day":
			hasDay = true
		case "last_birthday_year":
			hasYear = true
		}
	}
	closeRows(rows)
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read table info rows for child accounts: %w", err)
	}

	if !hasAllowanceDay {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE kids ADD COLUMN allowance_day INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return fmt.Errorf("add allowance_day column: %w", err)
		}
	}
	if !hasMonth {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE kids ADD COLUMN birthday_month INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return fmt.Errorf("add birthday_month column: %w", err)
		}
	}
	if !hasDay {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE kids ADD COLUMN birthday_day INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return fmt.Errorf("add birthday_day column: %w", err)
		}
	}
	if !hasYear {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE kids ADD COLUMN last_birthday_year INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return fmt.Errorf("add last_birthday_year column: %w", err)
		}
	}

	// Check that no duplicate usernames exist in the users table.
	var dupUser string
	err = tx.QueryRowContext(ctx, `SELECT username FROM users GROUP BY username HAVING COUNT(*) > 1 LIMIT 1;`).Scan(&dupUser)
	if err == nil {
		return fmt.Errorf("the database contains a duplicate username: %s", dupUser)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check duplicate usernames: %w", err)
	}

	// Check that no duplicate child account names exist in the child accounts table.
	var dupKid string
	err = tx.QueryRowContext(ctx, `SELECT name FROM kids GROUP BY name HAVING COUNT(*) > 1 LIMIT 1;`).Scan(&dupKid)
	if err == nil {
		return fmt.Errorf("the database contains a duplicate child account name: %s", dupKid)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check duplicate child account names: %w", err)
	}

	// Ensure required indexes exist.
	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_users_username ON users(username);`); err != nil {
		return fmt.Errorf("create unique index for users: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_kids_name ON kids(name);`); err != nil {
		return fmt.Errorf("create unique index for child accounts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_notes_created_id ON notes(julianday(created) DESC, id DESC);`); err != nil {
		return fmt.Errorf("create index for notes: %w", err)
	}

	// Disable source currency seeding when an existing database stores a non-ISO currency symbol.
	sourceCurrenciesSeed := def.SourceCurrencies
	var storedCurrency string
	err = tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'currency';`).Scan(&storedCurrency)
	if err == nil {
		if model.ValidateCurrencyCode(storedCurrency) != nil {
			sourceCurrenciesSeed = ""
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("query stored currency: %w", err)
	}

	defaultSettings := [][2]string{
		{"page_title", def.PageTitle},
		{"currency", def.Currency},
		{"source_currencies", sourceCurrenciesSeed},
		{"timezone", def.Timezone},
		{"default_note_count", strconv.Itoa(def.DefaultNoteCount)},
		{"max_note_count", strconv.Itoa(def.MaxNoteCount)},
		{"allowance_author", def.AllowanceAuthor},
		{"birthday_allowance_increment", strconv.FormatInt(def.BirthdayAllowanceIncrement, 10)},
	}

	for _, kv := range defaultSettings {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO settings (key, value) VALUES (?, ?);`, kv[0], kv[1]); err != nil {
			return fmt.Errorf("seed setting %s: %w", kv[0], err)
		}
	}

	if _, err := loadSettings(ctx, tx); err != nil {
		return err
	}

	return tx.Commit()
}

// Settings loads system settings from the database.
func (s *Store) Settings(ctx context.Context) (model.Settings, error) {
	return loadSettings(ctx, s.db)
}

func loadSettings(ctx context.Context, q dbQuerier) (model.Settings, error) {
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM settings;`)
	if err != nil {
		return model.Settings{}, fmt.Errorf("query settings: %w", err)
	}
	defer closeRows(rows)

	vals := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return model.Settings{}, fmt.Errorf("scan settings: %w", err)
		}
		vals[k] = v
	}
	if err := rows.Err(); err != nil {
		return model.Settings{}, fmt.Errorf("read settings rows: %w", err)
	}

	defNotes, err := parseSettingValue(vals, "default_note_count", "default note count", strconv.Atoi)
	if err != nil {
		return model.Settings{}, err
	}
	maxNotes, err := parseSettingValue(vals, "max_note_count", "maximum note count", strconv.Atoi)
	if err != nil {
		return model.Settings{}, err
	}
	bdayInc, err := parseSettingValue(vals, "birthday_allowance_increment", "birthday allowance increment", func(raw string) (int64, error) {
		return strconv.ParseInt(raw, 10, 64)
	})
	if err != nil {
		return model.Settings{}, err
	}

	set := model.Settings{
		PageTitle:                  vals["page_title"],
		Currency:                   vals["currency"],
		SourceCurrencies:           vals["source_currencies"],
		Timezone:                   vals["timezone"],
		DefaultNoteCount:           defNotes,
		MaxNoteCount:               maxNotes,
		AllowanceAuthor:            vals["allowance_author"],
		BirthdayAllowanceIncrement: bdayInc,
	}

	if err := model.ValidateSettings(set); err != nil {
		return model.Settings{}, fmt.Errorf("the stored settings are invalid: %w", err)
	}
	return set, nil
}

// parseSettingValue reads a numeric setting by key and parses its value.
func parseSettingValue[T ~int | ~int64](vals map[string]string, key, label string, parse func(string) (T, error)) (T, error) {
	raw, ok := vals[key]
	if !ok {
		return 0, fmt.Errorf("the store cannot find the setting for %s: %w", label, sql.ErrNoRows)
	}
	v, err := parse(raw)
	if err != nil {
		return 0, fmt.Errorf("the store cannot parse the setting for %s: %w", label, err)
	}
	return v, nil
}

// UpdateSettings writes updated settings to the database.
func (s *Store) UpdateSettings(ctx context.Context, set model.Settings) error {
	if err := model.ValidateSettings(set); err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the settings update transaction: %w", err)
	}
	defer rollbackTx(tx)

	kvs := [][2]string{
		{"page_title", set.PageTitle},
		{"currency", set.Currency},
		{"source_currencies", set.SourceCurrencies},
		{"timezone", set.Timezone},
		{"default_note_count", strconv.Itoa(set.DefaultNoteCount)},
		{"max_note_count", strconv.Itoa(set.MaxNoteCount)},
		{"allowance_author", set.AllowanceAuthor},
		{"birthday_allowance_increment", strconv.FormatInt(set.BirthdayAllowanceIncrement, 10)},
	}

	for _, kv := range kvs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value;`, kv[0], kv[1]); err != nil {
			return fmt.Errorf("update setting %s: %w", kv[0], err)
		}
	}

	return tx.Commit()
}

// ListKids loads child accounts ordered by name.
func (s *Store) ListKids(ctx context.Context, loc *time.Location) ([]model.Kid, error) {
	return listKids(ctx, s.db, loc)
}

func listKids(ctx context.Context, q dbQuerier, loc *time.Location) ([]model.Kid, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name, balance, allowance, lastAllowance, allowance_day, birthday_month, birthday_day, last_birthday_year FROM kids ORDER BY name ASC;`)
	if err != nil {
		return nil, fmt.Errorf("query child accounts: %w", err)
	}
	defer closeRows(rows)

	return scanKids(rows, loc)
}

// listNotes gets recent audit notes.
func (s *Store) listNotes(ctx context.Context, count int, loc *time.Location) ([]model.Note, error) {
	return listNotesQuery(ctx, s.db, count, loc)
}

func listNotesQuery(ctx context.Context, q dbQuerier, count int, loc *time.Location) ([]model.Note, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, IFNULL(value, ''), ledger, created, author FROM notes ORDER BY julianday(created) DESC, id DESC LIMIT ?;`, count)
	if err != nil {
		return nil, fmt.Errorf("query notes: %w", err)
	}
	defer closeRows(rows)

	return scanNotes(rows, loc)
}

// CreateKid adds a child account.
func (s *Store) CreateKid(ctx context.Context, name string, initialBalance int64, allowanceAmount int64, lastAllowance time.Time, author string, birthdayMonth int, birthdayDay int, now time.Time) (model.Kid, error) {
	if err := validateKidInput(name, allowanceAmount, lastAllowance, birthdayMonth, birthdayDay); err != nil {
		return model.Kid{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.Kid{}, fmt.Errorf("start the transaction to create a child account: %w", err)
	}
	defer rollbackTx(tx)

	loc, err := loadLocationTx(ctx, tx)
	if err != nil {
		return model.Kid{}, err
	}

	y, m, d := lastAllowance.In(loc).Date()
	normalized := model.StartOfDay(y, m, d, loc)
	if err := model.ValidateLastAllowance(normalized); err != nil {
		return model.Kid{}, err
	}
	allowanceDay := normalized.Day()

	var lastBirthdayYear int
	if birthdayMonth > 0 && birthdayDay > 0 {
		lastBirthdayYear = allowance.InitialLastBirthdayYear(now, birthdayMonth, birthdayDay, loc)
	}

	formattedDate := normalized.Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `INSERT INTO kids (name, balance, allowance, lastAllowance, allowance_day, birthday_month, birthday_day, last_birthday_year) VALUES (?, ?, ?, ?, ?, ?, ?, ?);`, name, initialBalance, allowanceAmount, formattedDate, allowanceDay, birthdayMonth, birthdayDay, lastBirthdayYear)
	if err != nil {
		if isUniqueConstraint(err) {
			return model.Kid{}, model.ErrDuplicateKidName
		}
		return model.Kid{}, fmt.Errorf("insert child account: %w", err)
	}

	kidID, err := res.LastInsertId()
	if err != nil {
		return model.Kid{}, fmt.Errorf("get the last insert identifier: %w", err)
	}

	if initialBalance != 0 {
		ledger := []model.LedgerEntry{
			{
				KidID:   kidID,
				KidName: name,
				Start:   0,
				Diff:    initialBalance,
				End:     initialBalance,
			},
		}
		ledgerJSON, err := json.Marshal(ledger)
		if err != nil {
			return model.Kid{}, fmt.Errorf("marshal initial balance ledger: %w", err)
		}
		formattedCreated := now.UTC().Format(time.RFC3339)
		if _, err := tx.ExecContext(ctx, `INSERT INTO notes (value, ledger, created, author) VALUES (?, ?, ?, ?);`, "Initial balance", ledgerJSON, formattedCreated, author); err != nil {
			return model.Kid{}, fmt.Errorf("insert initial balance note: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return model.Kid{}, fmt.Errorf("commit the transaction to create a child account: %w", err)
	}

	return model.Kid{
		ID:               kidID,
		Name:             name,
		Balance:          initialBalance,
		Allowance:        allowanceAmount,
		LastAllowance:    normalized,
		AllowanceDay:     allowanceDay,
		BirthdayMonth:    birthdayMonth,
		BirthdayDay:      birthdayDay,
		LastBirthdayYear: lastBirthdayYear,
	}, nil
}

// UpdateKid updates properties of an existing child account.
func (s *Store) UpdateKid(ctx context.Context, id int64, name string, allowanceAmount int64, lastAllowance time.Time, birthdayMonth int, birthdayDay int, now time.Time) error {
	if id <= 0 {
		return fmt.Errorf("%w: the identifier is invalid", model.ErrInvalidKid)
	}
	if err := validateKidInput(name, allowanceAmount, lastAllowance, birthdayMonth, birthdayDay); err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the transaction to update a child account: %w", err)
	}
	defer rollbackTx(tx)

	var existingID int64
	var existingDateStr string
	var existingAllowanceDay int
	var existingMonth, existingDay, existingLastYear int
	err = tx.QueryRowContext(ctx, `SELECT id, lastAllowance, allowance_day, birthday_month, birthday_day, last_birthday_year FROM kids WHERE id = ?;`, id).Scan(&existingID, &existingDateStr, &existingAllowanceDay, &existingMonth, &existingDay, &existingLastYear)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrChildNotFound
		}
		return fmt.Errorf("query child account: %w", err)
	}

	loc, err := loadLocationTx(ctx, tx)
	if err != nil {
		return err
	}

	existingTime, err := parseSQLiteTime(existingDateStr, time.UTC)
	if err != nil {
		return fmt.Errorf("parse lastAllowance %q: %w", existingDateStr, err)
	}
	ey, em, ed := existingTime.Date()

	y, m, d := lastAllowance.In(loc).Date()
	normalized := model.StartOfDay(y, m, d, loc)
	if err := model.ValidateLastAllowance(normalized); err != nil {
		return err
	}
	allowanceDay := normalized.Day()
	if existingAllowanceDay > 0 && ey == y && em == m && ed == d {
		allowanceDay = existingAllowanceDay
	}

	var targetLastYear int
	if birthdayMonth == 0 && birthdayDay == 0 {
		targetLastYear = 0
	} else {
		initYear := allowance.InitialLastBirthdayYear(now, birthdayMonth, birthdayDay, loc)
		if existingLastYear <= 0 {
			targetLastYear = initYear
		} else if birthdayMonth == existingMonth && birthdayDay == existingDay {
			targetLastYear = existingLastYear
		} else if existingLastYear >= now.In(loc).Year() {
			// Preserve the current year when an increment already ran this year to prevent duplicate increments.
			targetLastYear = max(existingLastYear, initYear)
		} else {
			targetLastYear = initYear
		}
	}

	formattedDate := normalized.Format(time.RFC3339)
	_, err = tx.ExecContext(ctx, `UPDATE kids SET name = ?, allowance = ?, lastAllowance = ?, allowance_day = ?, birthday_month = ?, birthday_day = ?, last_birthday_year = ? WHERE id = ?;`, name, allowanceAmount, formattedDate, allowanceDay, birthdayMonth, birthdayDay, targetLastYear, id)
	if err != nil {
		if isUniqueConstraint(err) {
			return model.ErrDuplicateKidName
		}
		return fmt.Errorf("update child account: %w", err)
	}

	return tx.Commit()
}

// validateKidInput checks input fields for a child account before database writes.
func validateKidInput(name string, allowanceAmount int64, lastAllowance time.Time, bdayMonth, bdayDay int) error {
	if err := model.ValidateKid(model.Kid{
		Name:          name,
		Allowance:     allowanceAmount,
		BirthdayMonth: bdayMonth,
		BirthdayDay:   bdayDay,
	}); err != nil {
		return err
	}
	return model.ValidateLastAllowance(lastAllowance)
}

// loadLocationTx loads the configured timezone location inside a database transaction.
func loadLocationTx(ctx context.Context, tx *sql.Tx) (*time.Location, error) {
	var timezone string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'timezone';`).Scan(&timezone); err != nil {
		return nil, fmt.Errorf("query timezone: %w", err)
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("load timezone %q: %w", timezone, err)
	}
	return loc, nil
}

// DeleteKid deletes a child account.
func (s *Store) DeleteKid(ctx context.Context, id int64) error {
	if id <= 0 {
		return fmt.Errorf("%w: the identifier is invalid", model.ErrInvalidKid)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the transaction to delete a child account: %w", err)
	}
	defer rollbackTx(tx)

	res, err := tx.ExecContext(ctx, `DELETE FROM kids WHERE id = ?;`, id)
	if err != nil {
		return fmt.Errorf("delete child account: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("get affected row count: %w", err)
	}
	if rows == 0 {
		return ErrChildNotFound
	}

	return tx.Commit()
}

// ListUsers returns all user accounts ordered by username.
func (s *Store) ListUsers(ctx context.Context) ([]model.User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, username, is_admin FROM users ORDER BY username ASC;`)
	if err != nil {
		return nil, fmt.Errorf("query users: %w", err)
	}
	defer closeRows(rows)

	var users []model.User
	for rows.Next() {
		var u model.User
		var adminInt int
		if err := rows.Scan(&u.ID, &u.Username, &adminInt); err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		u.IsAdmin = adminInt == 1
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read user rows: %w", err)
	}
	return users, nil
}

// CreateUser inserts a new user account.
func (s *Store) CreateUser(ctx context.Context, username string, isAdmin bool) (model.User, error) {
	if err := model.ValidateUsername(username); err != nil {
		return model.User{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.User{}, fmt.Errorf("start the create user transaction: %w", err)
	}
	defer rollbackTx(tx)

	adminInt := 0
	if isAdmin {
		adminInt = 1
	}

	res, err := tx.ExecContext(ctx, `INSERT INTO users (username, pass, is_admin) VALUES (?, X'', ?);`, username, adminInt)
	if err != nil {
		if isUniqueConstraint(err) {
			return model.User{}, model.ErrDuplicateUsername
		}
		return model.User{}, fmt.Errorf("insert user: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return model.User{}, fmt.Errorf("get the last insert identifier: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return model.User{}, fmt.Errorf("commit the create user transaction: %w", err)
	}

	return model.User{
		ID:       id,
		Username: username,
		IsAdmin:  isAdmin,
	}, nil
}

// PromoteOrEnsureAdmin creates an administrator account or grants administrator rights to an existing user.
func (s *Store) PromoteOrEnsureAdmin(ctx context.Context, username string) error {
	if err := model.ValidateUsername(username); err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the ensure administrator transaction: %w", err)
	}
	defer rollbackTx(tx)

	_, err = tx.ExecContext(ctx, `INSERT INTO users (username, pass, is_admin) VALUES (?, X'', 1) ON CONFLICT(username) DO UPDATE SET is_admin = 1;`, username)
	if err != nil {
		return fmt.Errorf("insert or update administrator account: %w", err)
	}

	return tx.Commit()
}

// CountAdmins returns the number of administrator accounts.
func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	return countAdmins(ctx, s.db)
}

func countAdmins(ctx context.Context, q dbQuerier) (int, error) {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE is_admin = 1;`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count administrators: %w", err)
	}
	return count, nil
}

// BootstrapFirstAdmin creates or promotes the first administrator account.
// The operation fails when an administrator account already exists.
func (s *Store) BootstrapFirstAdmin(ctx context.Context, username string) (bool, error) {
	if err := model.ValidateUsername(username); err != nil {
		return false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("start the bootstrap administrator transaction: %w", err)
	}
	defer rollbackTx(tx)

	var adminCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE is_admin = 1;`).Scan(&adminCount); err != nil {
		return false, fmt.Errorf("count administrators in transaction: %w", err)
	}
	if adminCount > 0 {
		return false, model.ErrAdminAlreadyExists
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO users (username, pass, is_admin) VALUES (?, X'', 1) ON CONFLICT(username) DO UPDATE SET is_admin = 1;`, username)
	if err != nil {
		return false, fmt.Errorf("insert first administrator: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit the bootstrap administrator transaction: %w", err)
	}

	return true, nil
}

// SetUserAdmin updates the administrator status of a user.
func (s *Store) SetUserAdmin(ctx context.Context, id int64, isAdmin bool) error {
	if id <= 0 {
		return ErrUserNotFound
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the transaction to update user administrator state: %w", err)
	}
	defer rollbackTx(tx)

	if !isAdmin {
		if err := ensureNotLastAdminTx(ctx, tx, id); err != nil {
			return err
		}
	}

	targetAdminInt := 0
	if isAdmin {
		targetAdminInt = 1
	}

	res, err := tx.ExecContext(ctx, `UPDATE users SET is_admin = ? WHERE id = ?;`, targetAdminInt, id)
	if err != nil {
		return fmt.Errorf("update user administrator state: %w", err)
	}
	if isAdmin {
		rows, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("get affected row count: %w", err)
		}
		if rows == 0 {
			return ErrUserNotFound
		}
	}

	return tx.Commit()
}

// DeleteUser deletes a user account by identifier.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	if id <= 0 {
		return ErrUserNotFound
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the delete user transaction: %w", err)
	}
	defer rollbackTx(tx)

	if err := ensureNotLastAdminTx(ctx, tx, id); err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?;`, id)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}

	return tx.Commit()
}

// ensureNotLastAdminTx rejects changes that leave the database without an administrator.
func ensureNotLastAdminTx(ctx context.Context, tx *sql.Tx, id int64) error {
	var currentAdminInt int
	err := tx.QueryRowContext(ctx, `SELECT is_admin FROM users WHERE id = ?;`, id).Scan(&currentAdminInt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("query user administrator state: %w", err)
	}

	if currentAdminInt == 1 {
		var adminCount int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE is_admin = 1;`).Scan(&adminCount)
		if err != nil {
			return fmt.Errorf("count administrators: %w", err)
		}
		if adminCount <= 1 {
			return ErrLastAdmin
		}
	}

	return nil
}

// GetUserByUsername gets a user by username.
func (s *Store) GetUserByUsername(ctx context.Context, username string) (model.User, error) {
	var u model.User
	var adminInt int
	err := s.db.QueryRowContext(ctx, `SELECT id, username, is_admin FROM users WHERE username = ?;`, username).Scan(&u.ID, &u.Username, &adminInt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.User{}, ErrUserNotFound
		}
		return model.User{}, fmt.Errorf("query user: %w", err)
	}
	u.IsAdmin = adminInt == 1
	return u, nil
}

// ApplyAllowance checks and applies scheduled allowances in a single transaction.
func (s *Store) ApplyAllowance(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the allowance transaction: %w", err)
	}
	defer rollbackTx(tx)

	_, _, allowanceErr, err := s.processAllowanceTx(ctx, tx, now)
	if err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit the allowance transaction: %w", err)
	}
	return allowanceErr
}

// LoadHomeData loads settings, checks allowances, and returns child accounts and notes.
func (s *Store) LoadHomeData(ctx context.Context, noteCount int, now time.Time) (HomeData, error) {
	homeData, needsUpdate, err := s.loadHomeReadTx(ctx, noteCount, now)
	if err != nil || !needsUpdate {
		return homeData, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return HomeData{}, fmt.Errorf("start the home transaction: %w", err)
	}
	defer rollbackTx(tx)

	settings, loc, allowanceErr, err := s.processAllowanceTx(ctx, tx, now)
	if err != nil {
		return HomeData{}, err
	}

	effectiveNoteCount := resolveNoteCount(noteCount, settings)

	kids, err := listKids(ctx, tx, loc)
	if err != nil {
		return HomeData{}, err
	}

	notes, err := listNotesQuery(ctx, tx, effectiveNoteCount, loc)
	if err != nil {
		return HomeData{}, err
	}
	populateNoteKidNames(notes, kids)

	adminCount, err := countAdmins(ctx, tx)
	if err != nil {
		return HomeData{}, err
	}

	if err := tx.Commit(); err != nil {
		return HomeData{}, fmt.Errorf("commit the home allowance transaction: %w", err)
	}

	return HomeData{
		Settings:           settings,
		Kids:               kids,
		Notes:              notes,
		EffectiveNoteCount: effectiveNoteCount,
		NeedsAdminSetup:    adminCount == 0,
		AllowanceError:     allowanceErr,
	}, nil
}

func (s *Store) loadHomeReadTx(ctx context.Context, noteCount int, now time.Time) (HomeData, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return HomeData{}, false, fmt.Errorf("start the home read transaction: %w", err)
	}
	defer rollbackTx(tx)

	settings, err := loadSettings(ctx, tx)
	if err != nil {
		return HomeData{}, false, err
	}
	loc, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		return HomeData{}, false, err
	}

	effectiveNoteCount := resolveNoteCount(noteCount, settings)

	kids, err := listKids(ctx, tx, loc)
	if err != nil {
		return HomeData{}, false, err
	}

	kidPointers := make([]*model.Kid, len(kids))
	for i := range kids {
		kidPointers[i] = &kids[i]
	}

	if allowance.HasDueUpdates(kidPointers, now, loc) {
		return HomeData{}, true, nil
	}

	notes, err := listNotesQuery(ctx, tx, effectiveNoteCount, loc)
	if err != nil {
		return HomeData{}, false, err
	}
	populateNoteKidNames(notes, kids)

	adminCount, err := countAdmins(ctx, tx)
	if err != nil {
		return HomeData{}, false, err
	}

	return HomeData{
		Settings:           settings,
		Kids:               kids,
		Notes:              notes,
		EffectiveNoteCount: effectiveNoteCount,
		NeedsAdminSetup:    adminCount == 0,
	}, false, nil
}

func resolveNoteCount(requested int, settings model.Settings) int {
	effective, err := model.ValidateNoteCount(requested, settings.MaxNoteCount)
	if err != nil {
		return settings.DefaultNoteCount
	}
	return effective
}

func populateNoteKidNames(notes []model.Note, kids []model.Kid) {
	kidMap := make(map[int64]string, len(kids))
	for _, k := range kids {
		kidMap[k.ID] = k.Name
	}
	for i := range notes {
		for j := range notes[i].Ledger {
			if name, ok := kidMap[notes[i].Ledger[j].KidID]; ok {
				notes[i].Ledger[j].KidName = name
			} else if notes[i].Ledger[j].KidName == "" {
				notes[i].Ledger[j].KidName = "Deleted child"
			}
		}
	}
}

// RecordAdjustment applies balance updates and records an audit note.
func (s *Store) RecordAdjustment(ctx context.Context, author string, noteText string, adjustments map[int64]int64, now time.Time) error {
	if err := model.ValidateUsername(author); err != nil {
		return fmt.Errorf("the adjustment author is invalid: %w", err)
	}
	if now.IsZero() {
		return errors.New("the adjustment requires a timestamp")
	}

	noteText = strings.TrimSpace(noteText)
	kidIDs := make([]int64, 0, len(adjustments))
	for kidID, diff := range adjustments {
		if diff == 0 {
			continue
		}
		kidIDs = append(kidIDs, kidID)
	}
	if len(kidIDs) == 0 && noteText == "" {
		return ErrNoChanges
	}
	sort.Slice(kidIDs, func(i, j int) bool {
		return kidIDs[i] < kidIDs[j]
	})

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the adjustment transaction: %w", err)
	}
	defer rollbackTx(tx)

	var ledger []model.LedgerEntry

	for _, kidID := range kidIDs {
		diff := adjustments[kidID]
		var start int64
		var kidName string
		err := tx.QueryRowContext(ctx, `SELECT balance, name FROM kids WHERE id = ?;`, kidID).Scan(&start, &kidName)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: identifier %d", ErrChildNotFound, kidID)
			}
			return fmt.Errorf("query child account balance: %w", err)
		}

		end, err := money.AddChecked(start, diff)
		if err != nil {
			return fmt.Errorf("add balance amounts: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `UPDATE kids SET balance = ? WHERE id = ?;`, end, kidID); err != nil {
			return fmt.Errorf("update child account balance: %w", err)
		}

		ledger = append(ledger, model.LedgerEntry{
			KidID:   kidID,
			KidName: kidName,
			Start:   start,
			Diff:    diff,
			End:     end,
		})
	}

	var ledgerJSON []byte
	if len(ledger) > 0 {
		var err error
		ledgerJSON, err = json.Marshal(ledger)
		if err != nil {
			return fmt.Errorf("marshal ledger: %w", err)
		}
	}

	formattedCreated := now.UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx, `INSERT INTO notes (value, ledger, created, author) VALUES (?, ?, ?, ?);`, noteText, ledgerJSON, formattedCreated, author); err != nil {
		return fmt.Errorf("insert note: %w", err)
	}

	return tx.Commit()
}

func (s *Store) processAllowanceTx(ctx context.Context, tx *sql.Tx, now time.Time) (model.Settings, *time.Location, error, error) {
	settings, err := loadSettings(ctx, tx)
	if err != nil {
		return model.Settings{}, nil, nil, err
	}
	loc, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		return model.Settings{}, nil, nil, err
	}

	kids, err := listKids(ctx, tx, loc)
	if err != nil {
		return model.Settings{}, nil, nil, err
	}

	kidPointers := make([]*model.Kid, len(kids))
	for i := range kids {
		kidPointers[i] = &kids[i]
	}

	if !allowance.HasDueUpdates(kidPointers, now, loc) {
		return settings, loc, nil, nil
	}

	notes, updated, allowanceErr := allowance.ProcessScheduledUpdates(kidPointers, now, loc, settings.BirthdayAllowanceIncrement, settings.AllowanceAuthor)

	for _, k := range updated {
		formattedDate := k.LastAllowance.In(loc).Format(time.RFC3339)
		if _, err := tx.ExecContext(ctx, `UPDATE kids SET balance = ?, allowance = ?, lastAllowance = ?, allowance_day = ?, last_birthday_year = ? WHERE id = ?;`, k.Balance, k.Allowance, formattedDate, k.AllowanceDay, k.LastBirthdayYear, k.ID); err != nil {
			return model.Settings{}, nil, nil, fmt.Errorf("update child account state: %w", err)
		}
	}

	for _, n := range notes {
		var ledgerJSON []byte
		if len(n.Ledger) > 0 {
			var err error
			ledgerJSON, err = json.Marshal(n.Ledger)
			if err != nil {
				return model.Settings{}, nil, nil, fmt.Errorf("marshal allowance ledger: %w", err)
			}
		}
		formattedCreated := n.Created.UTC().Format(time.RFC3339)
		if _, err := tx.ExecContext(ctx, `INSERT INTO notes (value, ledger, created, author) VALUES (?, ?, ?, ?);`, n.Value, ledgerJSON, formattedCreated, n.Author); err != nil {
			return model.Settings{}, nil, nil, fmt.Errorf("insert allowance note: %w", err)
		}
	}

	return settings, loc, allowanceErr, nil
}

func scanKids(rows *sql.Rows, loc *time.Location) ([]model.Kid, error) {
	var kids []model.Kid
	for rows.Next() {
		var k model.Kid
		var dateStr string
		if err := rows.Scan(&k.ID, &k.Name, &k.Balance, &k.Allowance, &dateStr, &k.AllowanceDay, &k.BirthdayMonth, &k.BirthdayDay, &k.LastBirthdayYear); err != nil {
			return nil, fmt.Errorf("scan child account: %w", err)
		}

		// Interpret naive TEXT-column timestamps as UTC to avoid DST backward shifts before StartOfDay.
		parsedTime, err := parseSQLiteTime(dateStr, time.UTC)
		if err != nil {
			return nil, fmt.Errorf("parse lastAllowance %q: %w", dateStr, err)
		}
		year, month, day := parsedTime.Date()
		k.LastAllowance = model.StartOfDay(year, month, day, loc)
		kids = append(kids, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read child account rows: %w", err)
	}
	return kids, nil
}

func scanNotes(rows *sql.Rows, loc *time.Location) ([]model.Note, error) {
	var notes []model.Note
	for rows.Next() {
		var n model.Note
		var rawLedger []byte
		var dateStr string
		if err := rows.Scan(&n.ID, &n.Value, &rawLedger, &dateStr, &n.Author); err != nil {
			return nil, fmt.Errorf("scan note: %w", err)
		}

		// Interpret naive TEXT-column timestamps as UTC to match ORDER BY julianday(created).
		parsedTime, err := parseSQLiteTime(dateStr, time.UTC)
		if err != nil {
			return nil, fmt.Errorf("parse created %q: %w", dateStr, err)
		}
		n.Created = parsedTime.In(loc)

		if len(rawLedger) > 0 {
			if err := json.Unmarshal(rawLedger, &n.Ledger); err != nil {
				return nil, fmt.Errorf("unmarshal ledger: %w", err)
			}
		}

		notes = append(notes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read note rows: %w", err)
	}
	return notes, nil
}

func parseSQLiteTime(s string, loc *time.Location) (time.Time, error) {
	formats := []string{
		time.RFC3339,
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	}
	for _, f := range formats {
		if t, err := time.ParseInLocation(f, s, loc); err == nil {
			return t, nil
		}
	}
	if t, err := model.ParseCalendarDate(s, loc); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("the date format %q is unknown", s)
}

func isUniqueConstraint(err error) bool {
	if err == nil {
		return false
	}
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) {
		if sqliteErr.ExtendedCode == sqlite3.ErrConstraintUnique {
			return true
		}
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}
