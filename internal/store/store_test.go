package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/money"
)

func defaultTestSettings() model.Settings {
	return model.Settings{
		PageTitle:                  "Money Tracker",
		Currency:                   "CHF",
		Timezone:                   "Europe/Zurich",
		DefaultNoteCount:           20,
		MaxNoteCount:               500,
		AllowanceAuthor:            "system",
		BirthdayAllowanceIncrement: 0,
	}
}

func newTestStore(t *testing.T) (*Store, *time.Location) {
	t.Helper()
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "test.db")
	ctx := context.Background()

	s, err := Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatalf("LoadLocation failed: %v", err)
	}

	return s, loc
}

func TestStoreUserManagement(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	if _, err := s.CreateUser(ctx, "alice", true); err != nil {
		t.Fatalf("CreateUser(alice) error: %v", err)
	}

	u, err := s.GetUserByUsername(ctx, "alice")
	if err != nil {
		t.Fatalf("GetUserByUsername(alice) error: %v", err)
	}
	if u.Username != "alice" || !u.IsAdmin {
		t.Fatalf("unexpected user: %+v", u)
	}

	if _, err := s.CreateUser(ctx, "alice", false); err == nil {
		t.Fatal("CreateUser duplicate username expected error, got nil")
	}

	_, err = s.GetUserByUsername(ctx, "unknown")
	if !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("expected ErrUserNotFound, got %v", err)
	}
}

func TestStoreRecordAdjustment(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	// Insert initial child accounts.
	lastDate := time.Date(2026, time.January, 1, 0, 0, 0, 0, loc).Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `INSERT INTO kids (name, balance, allowance, lastAllowance) VALUES ('Alice', 1000, 500, ?), ('Bob', 2000, 600, ?);`, lastDate, lastDate)
	if err != nil {
		t.Fatalf("insert kids error: %v", err)
	}

	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids error: %v", err)
	}
	if len(kids) != 2 {
		t.Fatalf("expected 2 kids, got %d", len(kids))
	}
	aliceID := kids[0].ID
	bobID := kids[1].ID

	// Apply a valid balance adjustment with an explicit timestamp.
	adjustTime := time.Date(2026, time.February, 10, 14, 30, 0, 0, loc)
	adjustments := map[int64]int64{
		aliceID: 250,
		bobID:   -100,
	}
	err = s.RecordAdjustment(ctx, "admin", "Chores done", adjustments, adjustTime)
	if err != nil {
		t.Fatalf("RecordAdjustment error: %v", err)
	}

	// Check updated balances.
	kids, err = s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids error: %v", err)
	}
	if kids[0].Balance != 1250 {
		t.Errorf("Alice balance = %d, want 1250", kids[0].Balance)
	}
	if kids[1].Balance != 1900 {
		t.Errorf("Bob balance = %d, want 1900", kids[1].Balance)
	}

	// Check the created note.
	notes, err := s.listNotes(ctx, 10, loc)
	if err != nil {
		t.Fatalf("listNotes error: %v", err)
	}
	if len(notes) != 1 {
		t.Fatalf("expected 1 note, got %d", len(notes))
	}
	if notes[0].Value != "Chores done" || notes[0].Author != "admin" {
		t.Errorf("unexpected note content: %+v", notes[0])
	}
	if !notes[0].Created.Equal(adjustTime) {
		t.Errorf("note Created = %v, want %v", notes[0].Created, adjustTime)
	}
	if len(notes[0].Ledger) != 2 {
		t.Fatalf("expected 2 ledger entries, got %d", len(notes[0].Ledger))
	}

	// Reject an adjustment for an unknown child account.
	err = s.RecordAdjustment(ctx, "admin", "Bad kid", map[int64]int64{99999: 100}, adjustTime)
	if !errors.Is(err, ErrChildNotFound) {
		t.Fatalf("expected ErrChildNotFound, got %v", err)
	}
	if ErrChildNotFound.Error() != "the child account does not exist" {
		t.Fatalf("ErrChildNotFound.Error() = %q, want the child account does not exist", ErrChildNotFound.Error())
	}

	// Reject requests with no changes.
	err = s.RecordAdjustment(ctx, "admin", "", nil, adjustTime)
	if !errors.Is(err, ErrNoChanges) {
		t.Fatalf("expected ErrNoChanges, got %v", err)
	}
	if ErrNoChanges.Error() != "the request contains no changes" {
		t.Fatalf("ErrNoChanges.Error() = %q, want the request contains no changes", ErrNoChanges.Error())
	}
	if ErrUserNotFound.Error() != "the user account does not exist" {
		t.Fatalf("ErrUserNotFound.Error() = %q, want the user account does not exist", ErrUserNotFound.Error())
	}
}

func TestStoreLoadHomeDataWithAllowance(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	// Insert a child account with last allowance on January 1, 2026.
	lastDate := time.Date(2026, time.January, 1, 0, 0, 0, 0, loc).Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `INSERT INTO kids (name, balance, allowance, lastAllowance) VALUES ('Alice', 1000, 500, ?);`, lastDate)
	if err != nil {
		t.Fatalf("insert kid error: %v", err)
	}

	// Advance time to March 15, 2026.
	now := time.Date(2026, time.March, 15, 0, 0, 0, 0, loc)

	homeData, err := s.LoadHomeData(ctx, 20, now)
	if err != nil {
		t.Fatalf("LoadHomeData error: %v", err)
	}

	if len(homeData.Kids) != 1 {
		t.Fatalf("expected 1 kid, got %d", len(homeData.Kids))
	}
	if homeData.Kids[0].Balance != 2000 {
		t.Errorf("Alice balance = %d, want 2000 (after Feb and March allowances)", homeData.Kids[0].Balance)
	}
	if len(homeData.Notes) != 2 {
		t.Fatalf("expected 2 allowance notes, got %d", len(homeData.Notes))
	}

	// Check the mapping of child account names in the ledger.
	for _, note := range homeData.Notes {
		for _, entry := range note.Ledger {
			if entry.KidName != "Alice" {
				t.Errorf("expected KidName Alice, got %q", entry.KidName)
			}
		}
	}
}

func TestStoreConcurrentAccess(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	lastDate := time.Date(2026, time.January, 1, 0, 0, 0, 0, loc).Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `INSERT INTO kids (name, balance, allowance, lastAllowance) VALUES ('Alice', 10000, 0, ?);`, lastDate)
	if err != nil {
		t.Fatalf("insert kid error: %v", err)
	}

	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	kidID := kids[0].ID

	const goroutines = 10
	const iterations = 5
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				if workerID%2 == 0 {
					// Execute writer tasks.
					err := s.RecordAdjustment(ctx, "worker", fmt.Sprintf("Worker %d iter %d", workerID, j), map[int64]int64{
						kidID: 10,
					}, time.Now())
					if err != nil {
						t.Errorf("RecordAdjustment error: %v", err)
					}
				} else {
					// Execute reader tasks.
					_, err := s.LoadHomeData(ctx, 20, time.Now())
					if err != nil {
						t.Errorf("LoadHomeData error: %v", err)
					}
				}
			}
		}(i)
	}

	wg.Wait()
}

func TestStoreConcurrentReadThenWrite(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	lastDate := time.Date(2026, time.January, 1, 0, 0, 0, 0, loc).Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `INSERT INTO kids (name, balance, allowance, lastAllowance) VALUES ('Alice', 1000, 0, ?);`, lastDate)
	if err != nil {
		t.Fatalf("insert kid error: %v", err)
	}

	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	kidID := kids[0].ID

	const goroutines = 8
	const iterations = 5
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				// Execute read step.
				data, err := s.LoadHomeData(ctx, 10, time.Now())
				if err != nil {
					t.Errorf("LoadHomeData failed: %v", err)
					return
				}
				if len(data.Kids) == 0 {
					t.Errorf("no kids returned")
					return
				}

				// Execute immediate write step.
				err = s.RecordAdjustment(ctx, "admin", fmt.Sprintf("Worker %d cycle %d", workerID, j), map[int64]int64{
					kidID: 1,
				}, time.Now())
				if err != nil {
					if strings.Contains(err.Error(), "busy") || strings.Contains(err.Error(), "locked") {
						t.Errorf("SQLITE_BUSY encountered: %v", err)
					} else {
						t.Errorf("RecordAdjustment failed: %v", err)
					}
					return
				}
			}
		}(i)
	}

	wg.Wait()
}

func TestStoreSchemaCompatibility(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "compat.db")
	ctx := context.Background()

	// Create the users table without the is_admin column for compatibility checks.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL, pass BLOB NOT NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	// Open the store to check column addition and settings initialization.
	s, err := Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open compatibility db failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	if _, err := s.CreateUser(ctx, "compat_user", true); err != nil {
		t.Fatalf("CreateUser on updated table failed: %v", err)
	}
	u, err := s.GetUserByUsername(ctx, "compat_user")
	if err != nil {
		t.Fatalf("GetUserByUsername failed: %v", err)
	}
	if !u.IsAdmin {
		t.Errorf("expected IsAdmin true, got false")
	}
}

func TestStoreSettingsManagement(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	initial, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings failed: %v", err)
	}
	if initial.PageTitle != "Money Tracker" {
		t.Errorf("PageTitle = %q, want Money Tracker", initial.PageTitle)
	}

	updated := model.Settings{
		PageTitle:                  "Custom Bank",
		Currency:                   "EUR",
		Timezone:                   "UTC",
		DefaultNoteCount:           15,
		MaxNoteCount:               150,
		AllowanceAuthor:            "banker",
		BirthdayAllowanceIncrement: 300,
	}
	if err := s.UpdateSettings(ctx, updated); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}

	loaded, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings re-read failed: %v", err)
	}
	if loaded != updated {
		t.Errorf("loaded settings %+v != updated settings %+v", loaded, updated)
	}

	// Reject invalid settings.
	invalid := updated
	invalid.BirthdayAllowanceIncrement = -50
	if err := s.UpdateSettings(ctx, invalid); err == nil {
		t.Fatal("expected error on negative birthday allowance increment, got nil")
	}

	invalid = updated
	invalid.PageTitle = ""
	if err := s.UpdateSettings(ctx, invalid); err == nil {
		t.Fatal("expected error on invalid settings, got nil")
	}
}

func TestStoreKidManagement(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()
	date := time.Date(2026, time.February, 1, 0, 0, 0, 0, loc)
	now := time.Date(2026, time.February, 15, 0, 0, 0, 0, loc)

	// Create a child account with an initial balance and a birthday on March 10.
	// Because March 10 is after February 15, InitialLastBirthdayYear is 2025.
	kid, err := s.CreateKid(ctx, "Charlie", 5000, 1000, date, "admin", 3, 10, now)
	if err != nil {
		t.Fatalf("CreateKid failed: %v", err)
	}
	if kid.Name != "Charlie" || kid.Balance != 5000 || kid.Allowance != 1000 {
		t.Errorf("unexpected kid: %+v", kid)
	}
	if kid.BirthdayMonth != 3 || kid.BirthdayDay != 10 || kid.LastBirthdayYear != 2025 {
		t.Errorf("unexpected kid birthday fields: month=%d, day=%d, year=%d", kid.BirthdayMonth, kid.BirthdayDay, kid.LastBirthdayYear)
	}

	// Check that the store created the initial note.
	notes, err := s.listNotes(ctx, 10, loc)
	if err != nil {
		t.Fatalf("listNotes failed: %v", err)
	}
	if len(notes) != 1 {
		t.Fatalf("expected 1 note, got %d", len(notes))
	}
	if len(notes[0].Ledger) != 1 || notes[0].Ledger[0].Diff != 5000 {
		t.Errorf("unexpected initial ledger: %+v", notes[0].Ledger)
	}

	// Creating a child account with an invalid birthday fails.
	_, err = s.CreateKid(ctx, "Invalid", 0, 500, date, "admin", 2, 30, now)
	if err == nil {
		t.Fatal("expected error on invalid birthday date, got nil")
	}

	// Creating a child account without a last allowance date fails.
	_, err = s.CreateKid(ctx, "NoDate", 0, 500, time.Time{}, "admin", 0, 0, now)
	if err == nil || !strings.Contains(err.Error(), "child account requires a last allowance date") {
		t.Fatalf("expected child account requires a last allowance date error, got %v", err)
	}

	// Creating a duplicate child account name fails.
	_, err = s.CreateKid(ctx, "Charlie", 0, 500, date, "admin", 0, 0, now)
	if !errors.Is(err, model.ErrDuplicateKidName) {
		t.Fatalf("expected model.ErrDuplicateKidName, got %v", err)
	}

	// Updating a child account with the same birthday preserves the last birthday year.
	newDate := time.Date(2026, time.March, 1, 0, 0, 0, 0, loc)
	if err := s.UpdateKid(ctx, kid.ID, "Charlie New", 1200, newDate, 3, 10, now); err != nil {
		t.Fatalf("UpdateKid failed: %v", err)
	}

	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	if kids[0].LastBirthdayYear != 2025 {
		t.Errorf("expected LastBirthdayYear preserved as 2025, got %d", kids[0].LastBirthdayYear)
	}

	// Updating a child account with an earlier birthday recomputes the last birthday year.
	if err := s.UpdateKid(ctx, kid.ID, "Charlie New", 1200, newDate, 1, 10, now); err != nil {
		t.Fatalf("UpdateKid changed birthday failed: %v", err)
	}
	kids, err = s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	if kids[0].BirthdayMonth != 1 || kids[0].BirthdayDay != 10 || kids[0].LastBirthdayYear != 2026 {
		t.Errorf("expected updated birthday month=1, day=10, year=2026, got %+v", kids[0])
	}

	// Clearing the birthday on a child account resets the last birthday year to zero.
	if err := s.UpdateKid(ctx, kid.ID, "Charlie New", 1200, newDate, 0, 0, now); err != nil {
		t.Fatalf("UpdateKid clear birthday failed: %v", err)
	}
	kids, err = s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	if kids[0].BirthdayMonth != 0 || kids[0].BirthdayDay != 0 || kids[0].LastBirthdayYear != 0 {
		t.Errorf("expected cleared birthday fields, got %+v", kids[0])
	}

	// Updating a missing child account fails.
	if err := s.UpdateKid(ctx, 99999, "Ghost", 500, newDate, 0, 0, now); !errors.Is(err, ErrChildNotFound) {
		t.Fatalf("expected ErrChildNotFound, got %v", err)
	}

	// Updating a child account without a last allowance date fails.
	if err := s.UpdateKid(ctx, kid.ID, "Charlie New", 500, time.Time{}, 0, 0, now); err == nil || !strings.Contains(err.Error(), "child account requires a last allowance date") {
		t.Fatalf("expected child account requires a last allowance date error, got %v", err)
	}

	// Create a second child account to test duplicate update conflicts.
	kid2, err := s.CreateKid(ctx, "David", 0, 500, date, "admin", 0, 0, now)
	if err != nil {
		t.Fatalf("CreateKid 2 failed: %v", err)
	}
	if err := s.UpdateKid(ctx, kid2.ID, "Charlie New", 500, date, 0, 0, now); !errors.Is(err, model.ErrDuplicateKidName) {
		t.Fatalf("expected model.ErrDuplicateKidName on update, got %v", err)
	}

	if err := s.DeleteKid(ctx, kid.ID); err != nil {
		t.Fatalf("DeleteKid failed: %v", err)
	}
	if err := s.DeleteKid(ctx, 99999); !errors.Is(err, ErrChildNotFound) {
		t.Fatalf("expected ErrChildNotFound on missing child account deletion, got %v", err)
	}
}

func TestStoreKidDeletedLedger(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()
	date := time.Date(2026, time.February, 1, 0, 0, 0, 0, loc)
	now := time.Date(2026, time.February, 1, 0, 0, 0, 0, loc)

	kid, err := s.CreateKid(ctx, "Eve", 2000, 500, date, "admin", 0, 0, now)
	if err != nil {
		t.Fatalf("CreateKid failed: %v", err)
	}

	homeData, err := s.LoadHomeData(ctx, 10, date)
	if err != nil {
		t.Fatalf("LoadHomeData failed: %v", err)
	}
	if len(homeData.Notes) != 1 || homeData.Notes[0].Ledger[0].KidName != "Eve" {
		t.Errorf("expected KidName Eve, got %+v", homeData.Notes)
	}

	if err := s.DeleteKid(ctx, kid.ID); err != nil {
		t.Fatalf("DeleteKid failed: %v", err)
	}

	// Reload home data to check the rendered ledger entry.
	homeDataAfter, err := s.LoadHomeData(ctx, 10, date)
	if err != nil {
		t.Fatalf("LoadHomeData after delete failed: %v", err)
	}
	if len(homeDataAfter.Notes) != 1 {
		t.Fatalf("expected 1 note, got %d", len(homeDataAfter.Notes))
	}
	entryName := homeDataAfter.Notes[0].Ledger[0].KidName
	if entryName != "Eve" && entryName != "Deleted child" {
		t.Errorf("expected Eve or Deleted child, got %q", entryName)
	}
}

func TestStoreUserManagementAdmin(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	u1, err := s.CreateUser(ctx, "admin1", true)
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}
	if !u1.IsAdmin {
		t.Errorf("expected admin1 to be administrator")
	}

	// Creating a duplicate user fails.
	_, err = s.CreateUser(ctx, "admin1", false)
	if !errors.Is(err, model.ErrDuplicateUsername) {
		t.Fatalf("expected model.ErrDuplicateUsername, got %v", err)
	}

	// PromoteOrEnsureAdmin creates a new user when missing.
	if err := s.PromoteOrEnsureAdmin(ctx, "admin2"); err != nil {
		t.Fatalf("PromoteOrEnsureAdmin failed: %v", err)
	}

	// Create a standard user. Promote the user.
	u3, err := s.CreateUser(ctx, "user3", false)
	if err != nil {
		t.Fatalf("CreateUser standard user failed: %v", err)
	}
	if u3.IsAdmin {
		t.Errorf("expected user3 not to be administrator")
	}
	if err := s.PromoteOrEnsureAdmin(ctx, "user3"); err != nil {
		t.Fatalf("PromoteOrEnsureAdmin on existing user failed: %v", err)
	}
	u3Updated, err := s.GetUserByUsername(ctx, "user3")
	if err != nil {
		t.Fatalf("GetUserByUsername failed: %v", err)
	}
	if !u3Updated.IsAdmin {
		t.Errorf("expected administrator status for user3")
	}

	// ListUsers returns all users ordered by username.
	users, err := s.ListUsers(ctx)
	if err != nil {
		t.Fatalf("ListUsers failed: %v", err)
	}
	if len(users) != 3 {
		t.Fatalf("expected 3 users, got %d", len(users))
	}
	if users[0].Username != "admin1" || users[1].Username != "admin2" || users[2].Username != "user3" {
		t.Errorf("unexpected user order: %+v", users)
	}
}

func TestStoreLastAdminProtection(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	admin1, err := s.CreateUser(ctx, "admin1", true)
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}
	regUser, err := s.CreateUser(ctx, "regular", false)
	if err != nil {
		t.Fatalf("CreateUser regular failed: %v", err)
	}

	// Reject demoting the last administrator.
	if err := s.SetUserAdmin(ctx, admin1.ID, false); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin on demote last administrator, got %v", err)
	}

	// Reject deleting the last administrator.
	if err := s.DeleteUser(ctx, admin1.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin on delete last administrator, got %v", err)
	}
	if ErrLastAdmin.Error() != "the server cannot delete or demote the last administrator" {
		t.Fatalf("ErrLastAdmin.Error() = %q, want the server cannot delete or demote the last administrator", ErrLastAdmin.Error())
	}

	// The store permits deleting a non-administrator user.
	if err := s.DeleteUser(ctx, regUser.ID); err != nil {
		t.Fatalf("delete standard user failed: %v", err)
	}

	// When two administrators exist, demote and delete succeed.
	admin2, err := s.CreateUser(ctx, "admin2", true)
	if err != nil {
		t.Fatalf("CreateUser admin2 failed: %v", err)
	}

	// Demoting the second administrator succeeds.
	if err := s.SetUserAdmin(ctx, admin2.ID, false); err != nil {
		t.Fatalf("demote admin2 with 2 administrators failed: %v", err)
	}

	// Promote the second administrator again.
	if err := s.SetUserAdmin(ctx, admin2.ID, true); err != nil {
		t.Fatalf("promote admin2 failed: %v", err)
	}

	// Deleting the second administrator succeeds.
	if err := s.DeleteUser(ctx, admin2.ID); err != nil {
		t.Fatalf("delete admin2 with 2 administrators failed: %v", err)
	}

	// Deleting the last remaining administrator fails.
	if err := s.DeleteUser(ctx, admin1.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin on delete sole administrator, got %v", err)
	}

	// Keeping the last administrator as an administrator succeeds.
	if err := s.SetUserAdmin(ctx, admin1.ID, true); err != nil {
		t.Fatalf("expected no error when keeping sole administrator as administrator, got %v", err)
	}

	// Operating on a non-existent user returns ErrUserNotFound.
	if err := s.DeleteUser(ctx, 99999); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("expected ErrUserNotFound on delete missing user, got %v", err)
	}
	if err := s.SetUserAdmin(ctx, 99999, false); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("expected ErrUserNotFound on set missing user false, got %v", err)
	}
	if err := s.SetUserAdmin(ctx, 99999, true); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("expected ErrUserNotFound on set missing user true, got %v", err)
	}
}

func TestStoreLastAdminConcurrent(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	admin, err := s.CreateUser(ctx, "soleadmin", true)
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}

	const goroutines = 10
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines*2)

	for i := 0; i < goroutines; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			errCh <- s.SetUserAdmin(ctx, admin.ID, false)
		}()
		go func() {
			defer wg.Done()
			errCh <- s.DeleteUser(ctx, admin.ID)
		}()
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		if !errors.Is(err, ErrLastAdmin) {
			t.Errorf("expected ErrLastAdmin, got %v", err)
		}
	}

	// The administrator account must still exist.
	u, err := s.GetUserByUsername(ctx, "soleadmin")
	if err != nil {
		t.Fatalf("soleadmin disappeared: %v", err)
	}
	if !u.IsAdmin {
		t.Errorf("soleadmin lost administrator status")
	}
}

func TestStoreSchemaUpgrade(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "upgrade_test.db")
	ctx := context.Background()

	// Initialize a database without birthday columns to test table checks.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	initialSchema := `
	CREATE TABLE users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL UNIQUE,
		pass BLOB NOT NULL DEFAULT X''
	);
	CREATE TABLE kids (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE,
		balance INTEGER NOT NULL,
		allowance INTEGER NOT NULL,
		lastAllowance DATETIME NOT NULL
	);
	CREATE TABLE notes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		value TEXT,
		ledger BLOB,
		created DATETIME DEFAULT CURRENT_TIMESTAMP NOT NULL,
		author TEXT NOT NULL
	);
	CREATE TABLE settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);
	INSERT INTO settings (key, value) VALUES
		('page_title', 'Initial Tracker'),
		('currency', 'CHF'),
		('timezone', 'Europe/Zurich'),
		('default_note_count', '20'),
		('max_note_count', '500'),
		('allowance_author', 'system');
	INSERT INTO kids (name, balance, allowance, lastAllowance) VALUES
		('Frank', 1000, 500, '2026-01-01T00:00:00Z');
	`
	if _, err := rawDB.ExecContext(ctx, initialSchema); err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed initial db: %v", err)
	}
	_ = rawDB.Close()

	// Open with store.Open to check automatic column addition and pragmas.
	defaults := defaultTestSettings()
	s, err := Open(ctx, dbPath, defaults)
	if err != nil {
		t.Fatalf("Open existing db failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	loc, _ := time.LoadLocation("Europe/Zurich")
	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	if len(kids) != 1 {
		t.Fatalf("expected 1 kid, got %d", len(kids))
	}
	if kids[0].BirthdayMonth != 0 || kids[0].BirthdayDay != 0 || kids[0].LastBirthdayYear != 0 {
		t.Errorf("expected 0 for added birthday columns, got %+v", kids[0])
	}

	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings failed: %v", err)
	}
	if settings.BirthdayAllowanceIncrement != 0 {
		t.Errorf("expected default 0 birthday increment, got %d", settings.BirthdayAllowanceIncrement)
	}
}

func TestStoreBirthdayAllowanceIncrementIntegration(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	// Set the birthday allowance increment to 250 minor units.
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings failed: %v", err)
	}
	settings.BirthdayAllowanceIncrement = 250
	if err := s.UpdateSettings(ctx, settings); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}

	// Create a child account with allowance 500, last allowance March 1 2026, and birthday March 15.
	// Because March 15 occurs later in the year, the initial birthday year is 2025.
	march1 := time.Date(2026, time.March, 1, 0, 0, 0, 0, loc)
	kid, err := s.CreateKid(ctx, "Hannah", 1000, 500, march1, "admin", 3, 15, march1)
	if err != nil {
		t.Fatalf("CreateKid failed: %v", err)
	}
	if kid.LastBirthdayYear != 2025 {
		t.Fatalf("expected LastBirthdayYear 2025, got %d", kid.LastBirthdayYear)
	}

	// Advance the clock to March 20.
	// ApplyAllowance triggers the birthday allowance increment.
	march20 := time.Date(2026, time.March, 20, 0, 0, 0, 0, loc)
	if err := s.ApplyAllowance(ctx, march20); err != nil {
		t.Fatalf("ApplyAllowance on March 20 failed: %v", err)
	}

	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	if kids[0].Allowance != 750 {
		t.Errorf("Allowance = %d, want 750 (500 + 250)", kids[0].Allowance)
	}
	if kids[0].LastBirthdayYear != 2026 {
		t.Errorf("LastBirthdayYear = %d, want 2026", kids[0].LastBirthdayYear)
	}

	notes, err := s.listNotes(ctx, 5, loc)
	if err != nil {
		t.Fatalf("listNotes failed: %v", err)
	}
	if len(notes) != 2 {
		t.Fatalf("expected 2 notes (initial balance + birthday increase), got %d", len(notes))
	}
	if notes[0].Value != "Birthday allowance increase for Hannah: 5.00 to 7.50" {
		t.Errorf("note 0 Value = %q", notes[0].Value)
	}

	// Advance the clock to April 1.
	// The monthly allowance payout uses the updated rate.
	april1 := time.Date(2026, time.April, 1, 0, 0, 0, 0, loc)
	homeData, err := s.LoadHomeData(ctx, 10, april1)
	if err != nil {
		t.Fatalf("LoadHomeData on April 1 failed: %v", err)
	}
	if homeData.Kids[0].Balance != 1750 {
		t.Errorf("Balance = %d, want 1750 (1000 + 750)", homeData.Kids[0].Balance)
	}
}

func TestDatabaseFilePermissions(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "fresh.db")
	ctx := context.Background()

	s, err := Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("Stat database file failed: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0600 {
		t.Errorf("database file perm = %o, want 0600", perm)
	}

	// Check that the store preserves existing file permissions.
	existingPath := filepath.Join(tempDir, "existing.db")
	if err := os.WriteFile(existingPath, []byte{}, 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if err := os.Chmod(existingPath, 0644); err != nil {
		t.Fatalf("Chmod failed: %v", err)
	}

	s2, err := Open(ctx, existingPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open existing file failed: %v", err)
	}
	defer func() { _ = s2.Close() }()

	fi2, err := os.Stat(existingPath)
	if err != nil {
		t.Fatalf("Stat existing file failed: %v", err)
	}
	if perm := fi2.Mode().Perm(); perm != 0644 {
		t.Errorf("existing database file perm = %o, want 0644", perm)
	}

	// Reopen a 0640 file. Check that Open preserves 0640 permissions.
	restrictedPath := filepath.Join(tempDir, "existing_0640.db")
	if err := os.WriteFile(restrictedPath, []byte{}, 0640); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if err := os.Chmod(restrictedPath, 0640); err != nil {
		t.Fatalf("Chmod failed: %v", err)
	}

	s3, err := Open(ctx, restrictedPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open 0640 existing file failed: %v", err)
	}
	defer func() { _ = s3.Close() }()

	fi3, err := os.Stat(restrictedPath)
	if err != nil {
		t.Fatalf("Stat 0640 existing file failed: %v", err)
	}
	if perm := fi3.Mode().Perm(); perm != 0640 {
		t.Errorf("existing 0640 database file perm = %o, want 0640", perm)
	}
}

func TestPreExistingSchemaCompatibility(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "pre_existing.db")
	ctx := context.Background()

	// Create pre-existing database tables without the optional columns or unique indexes.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}

	initialSchema := `
	CREATE TABLE users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL,
		pass BLOB NOT NULL DEFAULT X''
	);
	CREATE TABLE kids (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		balance INTEGER NOT NULL,
		allowance INTEGER NOT NULL,
		lastAllowance DATETIME NOT NULL
	);
	CREATE TABLE notes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		value TEXT,
		ledger BLOB,
		created DATETIME DEFAULT CURRENT_TIMESTAMP NOT NULL,
		author TEXT NOT NULL
	);`

	if _, err := rawDB.Exec(initialSchema); err != nil {
		_ = rawDB.Close()
		t.Fatalf("rawDB.Exec initialSchema failed: %v", err)
	}

	// Insert pre-existing user records with passwords.
	secretPass := []byte("secret-password-bytes")
	_, err = rawDB.Exec("INSERT INTO users (username, pass) VALUES (?, ?), (?, ?);", "alice", secretPass, "bob", []byte("bob-secret"))
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert users failed: %v", err)
	}

	// Insert pre-existing child account records.
	_, err = rawDB.Exec("INSERT INTO kids (name, balance, allowance, lastAllowance) VALUES (?, ?, ?, ?), (?, ?, ?, ?);",
		"Charlie", 5000, 1000, "2026-03-01T00:00:00Z",
		"Dana", 3500, 800, "2026-03-01T00:00:00Z",
	)
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert kids failed: %v", err)
	}

	// Insert a pre-existing note with a JSON ledger.
	ledgerData := []model.LedgerEntry{
		{
			KidID:   1,
			KidName: "Charlie",
			Start:   4000,
			Diff:    1000,
			End:     5000,
		},
	}
	ledgerBytes, err := json.Marshal(ledgerData)
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("marshal ledger failed: %v", err)
	}
	_, err = rawDB.Exec("INSERT INTO notes (value, ledger, created, author) VALUES (?, ?, ?, ?);",
		"Monthly allowance", ledgerBytes, "2026-03-01 00:00:00", "system",
	)
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert note failed: %v", err)
	}
	_ = rawDB.Close()

	// Open the pre-existing database with the store.
	s, err := Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open pre-existing database failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	// Check that the store initializes default settings.
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings failed: %v", err)
	}
	if settings.PageTitle != "Money Tracker" || settings.Currency != "CHF" {
		t.Errorf("unexpected settings: %+v", settings)
	}

	// Check that no administrators exist.
	adminCount, err := s.CountAdmins(ctx)
	if err != nil {
		t.Fatalf("CountAdmins failed: %v", err)
	}
	if adminCount != 0 {
		t.Errorf("adminCount = %d, want 0", adminCount)
	}

	// Check zero data loss for existing users and passwords.
	users, err := s.ListUsers(ctx)
	if err != nil {
		t.Fatalf("ListUsers failed: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("len(users) = %d, want 2", len(users))
	}
	var storedPass []byte
	err = s.db.QueryRowContext(ctx, "SELECT pass FROM users WHERE username = 'alice';").Scan(&storedPass)
	if err != nil {
		t.Fatalf("query password failed: %v", err)
	}
	if string(storedPass) != string(secretPass) {
		t.Errorf("storedPass = %q, want %q", storedPass, secretPass)
	}

	// Check promoting an existing non-administrator user via BootstrapFirstAdmin.
	created, err := s.BootstrapFirstAdmin(ctx, "alice")
	if err != nil {
		t.Fatalf("BootstrapFirstAdmin(alice) failed: %v", err)
	}
	if !created {
		t.Error("BootstrapFirstAdmin(alice) returned false, want true")
	}

	// Check that alice is now an administrator and the password remains intact.
	aliceUser, err := s.GetUserByUsername(ctx, "alice")
	if err != nil {
		t.Fatalf("GetUserByUsername(alice) failed: %v", err)
	}
	if !aliceUser.IsAdmin {
		t.Error("alice IsAdmin = false, want true")
	}
	err = s.db.QueryRowContext(ctx, "SELECT pass FROM users WHERE username = 'alice';").Scan(&storedPass)
	if err != nil {
		t.Fatalf("query password after promotion failed: %v", err)
	}
	if string(storedPass) != string(secretPass) {
		t.Errorf("storedPass after promotion = %q, want %q", storedPass, secretPass)
	}

	// Subsequent bootstrap attempts must fail.
	_, err = s.BootstrapFirstAdmin(ctx, "bob")
	if !errors.Is(err, model.ErrAdminAlreadyExists) {
		t.Errorf("BootstrapFirstAdmin(bob) err = %v, want ErrAdminAlreadyExists", err)
	}

	// Check that LoadHomeData loads child accounts and note history intact.
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatalf("LoadLocation failed: %v", err)
	}
	homeData, err := s.LoadHomeData(ctx, 10, time.Date(2026, time.March, 15, 0, 0, 0, 0, loc))
	if err != nil {
		t.Fatalf("LoadHomeData failed: %v", err)
	}
	if len(homeData.Kids) != 2 {
		t.Fatalf("len(homeData.Kids) = %d, want 2", len(homeData.Kids))
	}
	if homeData.Kids[0].Balance != 5000 || homeData.Kids[1].Balance != 3500 {
		t.Errorf("unexpected kid balances: %+v", homeData.Kids)
	}
	if len(homeData.Notes) != 1 {
		t.Fatalf("len(homeData.Notes) = %d, want 1", len(homeData.Notes))
	}
	if homeData.NeedsAdminSetup {
		t.Error("homeData.NeedsAdminSetup = true, want false")
	}
}

func TestPreExistingSchemaDuplicateRejection(t *testing.T) {
	tempDir := t.TempDir()
	ctx := context.Background()

	// Case 1: Open rejects a pre-existing database with duplicate usernames.
	userDBPath := filepath.Join(tempDir, "dup_users.db")
	rawDB, err := sql.Open("sqlite3", userDBPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	_, err = rawDB.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT NOT NULL, pass BLOB DEFAULT X'');`)
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("create users table failed: %v", err)
	}
	_, err = rawDB.Exec("INSERT INTO users (username) VALUES ('duplicate_user'), ('duplicate_user');")
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert duplicate users failed: %v", err)
	}
	_ = rawDB.Close()

	_, err = Open(ctx, userDBPath, defaultTestSettings())
	if err == nil {
		t.Fatal("Open expected error for duplicate usernames, got nil")
	}
	if !strings.Contains(err.Error(), "the database contains a duplicate username: duplicate_user") {
		t.Errorf("unexpected error: %v", err)
	}

	// Case 2: Open rejects a pre-existing database with duplicate child account names.
	kidDBPath := filepath.Join(tempDir, "dup_kids.db")
	rawDB2, err := sql.Open("sqlite3", kidDBPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	_, err = rawDB2.Exec(`CREATE TABLE kids (id INTEGER PRIMARY KEY, name TEXT NOT NULL, balance INTEGER, allowance INTEGER, lastAllowance DATETIME);`)
	if err != nil {
		_ = rawDB2.Close()
		t.Fatalf("create kids table failed: %v", err)
	}
	_, err = rawDB2.Exec("INSERT INTO kids (name, balance, allowance, lastAllowance) VALUES ('DuplicateKid', 100, 50, '2026-01-01'), ('DuplicateKid', 200, 60, '2026-01-01');")
	if err != nil {
		_ = rawDB2.Close()
		t.Fatalf("insert duplicate kids failed: %v", err)
	}
	_ = rawDB2.Close()

	_, err = Open(ctx, kidDBPath, defaultTestSettings())
	if err == nil {
		t.Fatal("Open expected error for duplicate child account names, got nil")
	}
	if !strings.Contains(err.Error(), "the database contains a duplicate child account name: DuplicateKid") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestBootstrapFirstAdmin(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	// Check empty username rejection.
	_, err := s.BootstrapFirstAdmin(ctx, "")
	if err == nil {
		t.Error("BootstrapFirstAdmin empty username err = nil, want error")
	}

	// Initial bootstrap succeeds.
	created, err := s.BootstrapFirstAdmin(ctx, "primaryadmin")
	if err != nil {
		t.Fatalf("BootstrapFirstAdmin failed: %v", err)
	}
	if !created {
		t.Error("BootstrapFirstAdmin returned false, want true")
	}

	adminCount, err := s.CountAdmins(ctx)
	if err != nil {
		t.Fatalf("CountAdmins failed: %v", err)
	}
	if adminCount != 1 {
		t.Errorf("adminCount = %d, want 1", adminCount)
	}

	// Subsequent bootstrap returns ErrAdminAlreadyExists.
	created, err = s.BootstrapFirstAdmin(ctx, "secondadmin")
	if !errors.Is(err, model.ErrAdminAlreadyExists) {
		t.Errorf("BootstrapFirstAdmin second call err = %v, want ErrAdminAlreadyExists", err)
	}
	if created {
		t.Error("BootstrapFirstAdmin second call returned true, want false")
	}
}

func TestBootstrapFirstAdminConcurrent(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	const concurrency = 20
	var wg sync.WaitGroup
	startSignal := make(chan struct{})

	type result struct {
		created bool
		err     error
	}
	results := make([]result, concurrency)

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startSignal
			username := fmt.Sprintf("admin_%d", idx)
			created, err := s.BootstrapFirstAdmin(ctx, username)
			results[idx] = result{created: created, err: err}
		}(i)
	}

	close(startSignal)
	wg.Wait()

	var successCount int
	var alreadyExistsCount int
	for _, res := range results {
		if res.created && res.err == nil {
			successCount++
		} else if errors.Is(res.err, model.ErrAdminAlreadyExists) {
			alreadyExistsCount++
		} else {
			t.Errorf("unexpected concurrent result: created=%v err=%v", res.created, res.err)
		}
	}

	if successCount != 1 {
		t.Errorf("successCount = %d, want exactly 1", successCount)
	}
	if alreadyExistsCount != concurrency-1 {
		t.Errorf("alreadyExistsCount = %d, want %d", alreadyExistsCount, concurrency-1)
	}

	adminCount, err := s.CountAdmins(ctx)
	if err != nil {
		t.Fatalf("CountAdmins failed: %v", err)
	}
	if adminCount != 1 {
		t.Errorf("adminCount = %d, want 1", adminCount)
	}
}

func TestStoreListNotesMixedTimestampOrdering(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	// Create a child account with an initial balance using an offset timezone (+01:00).
	// CreateKid stores created in UTC RFC3339 format.
	zurichCreate := time.Date(2026, time.March, 1, 13, 0, 0, 0, loc) // 12:00:00Z
	lastAllow := time.Date(2026, time.January, 15, 0, 0, 0, 0, loc)
	kid, err := s.CreateKid(ctx, "Leo", 1000, 500, lastAllow, "admin", 0, 0, zurichCreate)
	if err != nil {
		t.Fatalf("CreateKid failed: %v", err)
	}

	// Trigger a scheduled allowance on 2026-02-15 (midnight +01:00 = 2026-02-14T23:00:00Z).
	// ApplyAllowance stores created in UTC RFC3339 format.
	allowNow := time.Date(2026, time.March, 1, 10, 0, 0, 0, loc)
	if err := s.ApplyAllowance(ctx, allowNow); err != nil {
		t.Fatalf("ApplyAllowance failed: %v", err)
	}

	// Check that CreateKid and ApplyAllowance wrote UTC RFC3339 timestamps (ending in Z).
	rows, err := s.db.QueryContext(ctx, `SELECT value, created FROM notes ORDER BY id ASC;`)
	if err != nil {
		t.Fatalf("query raw notes failed: %v", err)
	}
	for rows.Next() {
		var val, rawCreated string
		if err := rows.Scan(&val, &rawCreated); err != nil {
			_ = rows.Close()
			t.Fatalf("scan raw note failed: %v", err)
		}
		if !strings.HasSuffix(rawCreated, "Z") {
			t.Errorf("note %q stored raw created %q, want UTC RFC3339 ending with Z", val, rawCreated)
		}
	}
	_ = rows.Close()

	// Record an adjustment with a -05:00 timestamp (2026-03-01 07:30:00-05:00 = 12:30:00Z).
	nyLoc := time.FixedZone("EST", -5*3600)
	adjTime := time.Date(2026, time.March, 1, 7, 30, 0, 0, nyLoc)
	if err := s.RecordAdjustment(ctx, "admin", "NY adjustment", map[int64]int64{kid.ID: 100}, adjTime); err != nil {
		t.Fatalf("RecordAdjustment failed: %v", err)
	}

	// Insert mixed-format timestamps directly into SQLite.
	// The +01:00 RFC3339 timestamp equals 12:15:00Z.
	// The -05:00 RFC3339 timestamp equals 13:00:00Z.
	// The naive timestamps equal 12:45:00Z and 11:30:00Z.
	mixedRows := []struct {
		value   string
		created string
	}{
		{value: "Plus one offset", created: "2026-03-01T13:15:00+01:00"},
		{value: "Minus five offset", created: "2026-03-01T08:00:00-05:00"},
		{value: "SQLite naive newer", created: "2026-03-01 12:45:00"},
		{value: "SQLite naive older", created: "2026-03-01 11:30:00"},
	}
	for _, r := range mixedRows {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO notes (value, ledger, created, author) VALUES (?, NULL, ?, ?);`, r.value, r.created, "legacy"); err != nil {
			t.Fatalf("insert mixed note %q failed: %v", r.value, err)
		}
	}

	notes, err := s.listNotes(ctx, 20, loc)
	if err != nil {
		t.Fatalf("listNotes failed: %v", err)
	}

	// Expected chronological order from newest to oldest:
	// 1. "Minus five offset" equals 13:00:00Z.
	// 2. "SQLite naive newer" equals 12:45:00Z.
	// 3. "NY adjustment" equals 12:30:00Z.
	// 4. "Plus one offset" equals 12:15:00Z.
	// 5. "Initial balance" equals 12:00:00Z.
	// 6. "SQLite naive older" equals 11:30:00Z.
	// 7. "February monthly allowance" equals 2026-02-14T23:00:00Z.
	wantOrder := []string{
		"Minus five offset",
		"SQLite naive newer",
		"NY adjustment",
		"Plus one offset",
		"Initial balance",
		"SQLite naive older",
		"February monthly allowance",
	}
	if len(notes) != len(wantOrder) {
		t.Fatalf("got %d notes, want %d", len(notes), len(wantOrder))
	}
	for i, wantVal := range wantOrder {
		if notes[i].Value != wantVal {
			t.Errorf("notes[%d].Value = %q, want %q (created=%v)", i, notes[i].Value, wantVal, notes[i].Created)
		}
		if notes[i].Created.Location().String() != loc.String() {
			t.Errorf("notes[%d].Created location = %s, want %s", i, notes[i].Created.Location(), loc)
		}
	}
}

func TestStoreOpenSpecialCharactersFilename(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "kids?query=1#frag%20space.db")
	ctx := context.Background()

	s, err := Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open with special chars failed: %v", err)
	}

	fi, err := os.Stat(dbPath)
	if err != nil {
		_ = s.Close()
		t.Fatalf("Stat exact dbPath failed: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0600 {
		t.Errorf("db perm = %o, want 0600", perm)
	}

	// Check that Open did not create a truncated file before '?'.
	truncatedPath := filepath.Join(tempDir, "kids")
	if _, err := os.Stat(truncatedPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unexpected truncated file at %q: err=%v", truncatedPath, err)
	}

	// Check that query parameters took effect (foreign_keys=on).
	var fkEnabled int
	if err := s.db.QueryRowContext(ctx, `PRAGMA foreign_keys;`).Scan(&fkEnabled); err != nil {
		_ = s.Close()
		t.Fatalf("query PRAGMA foreign_keys failed: %v", err)
	}
	if fkEnabled != 1 {
		t.Errorf("foreign_keys pragma = %d, want 1", fkEnabled)
	}

	// Write records to the database. Reopen the store. Check persistence.
	loc, _ := time.LoadLocation("Europe/Zurich")
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, loc)
	kid, err := s.CreateKid(ctx, "SpecialKid", 1500, 200, now, "admin", 0, 0, now)
	if err != nil {
		_ = s.Close()
		t.Fatalf("CreateKid failed: %v", err)
	}
	if err := s.RecordAdjustment(ctx, "admin", "Special path write", map[int64]int64{kid.ID: 250}, now.Add(time.Minute)); err != nil {
		_ = s.Close()
		t.Fatalf("RecordAdjustment failed: %v", err)
	}
	_ = s.Close()

	s2, err := Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("reopen special chars db failed: %v", err)
	}
	defer func() { _ = s2.Close() }()

	kids, err := s2.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids after reopen failed: %v", err)
	}
	if len(kids) != 1 || kids[0].Balance != 1750 {
		t.Fatalf("unexpected persisted kids: %+v", kids)
	}
}

func TestStoreOpenSymlinkAndCleanupFailures(t *testing.T) {
	tempDir := t.TempDir()
	ctx := context.Background()

	// Case 1: Open rejects a dangling symlink without creating the target.
	targetPath := filepath.Join(tempDir, "dangling_target.db")
	danglingLink := filepath.Join(tempDir, "dangling.db")
	if err := os.Symlink(targetPath, danglingLink); err != nil {
		t.Fatalf("Symlink failed: %v", err)
	}

	_, err := Open(ctx, danglingLink, defaultTestSettings())
	if err == nil || !strings.Contains(err.Error(), "the database path cannot use a symlink") {
		t.Fatalf("expected symlink rejection error, got %v", err)
	}
	if _, statErr := os.Stat(targetPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Open created the dangling symlink target unexpectedly: %v", statErr)
	}

	// Case 2: Open also rejects a valid symlink.
	realFile := filepath.Join(tempDir, "real_target.db")
	if err := os.WriteFile(realFile, []byte{}, 0600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	validLink := filepath.Join(tempDir, "valid_link.db")
	if err := os.Symlink(realFile, validLink); err != nil {
		t.Fatalf("Symlink failed: %v", err)
	}
	_, err = Open(ctx, validLink, defaultTestSettings())
	if err == nil || !strings.Contains(err.Error(), "the database path cannot use a symlink") {
		t.Fatalf("expected symlink rejection for valid symlink, got %v", err)
	}

	// Case 3: Open deletes the newly created file when initialization fails.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	failNewPath := filepath.Join(tempDir, "cleanup_on_fail.db")
	_, err = Open(cancelledCtx, failNewPath, defaultTestSettings())
	if err == nil {
		t.Fatal("expected Open with cancelled context to fail")
	}
	if _, statErr := os.Stat(failNewPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected Open to delete the newly created database file on failure, stat err = %v", statErr)
	}
}

func TestStoreRecordAdjustmentOverflowAndInvalidIDs(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, loc)

	// Test overflow on a positive balance.
	kidMax, err := s.CreateKid(ctx, "MaxKid", math.MaxInt64-10, 0, now, "admin", 0, 0, now)
	if err != nil {
		t.Fatalf("CreateKid MaxKid failed: %v", err)
	}
	err = s.RecordAdjustment(ctx, "admin", "Overflow", map[int64]int64{kidMax.ID: 100}, now.Add(time.Minute))
	if !errors.Is(err, money.ErrAmountOverflow) {
		t.Fatalf("expected ErrAmountOverflow, got %v", err)
	}
	if !strings.Contains(err.Error(), "add balance amounts") {
		t.Errorf("expected error to contain 'add balance amounts', got %v", err)
	}

	// Test underflow on a negative balance.
	kidMin, err := s.CreateKid(ctx, "MinKid", math.MinInt64+10, 0, now, "admin", 0, 0, now)
	if err != nil {
		t.Fatalf("CreateKid MinKid failed: %v", err)
	}
	err = s.RecordAdjustment(ctx, "admin", "Underflow", map[int64]int64{kidMin.ID: -100}, now.Add(2*time.Minute))
	if !errors.Is(err, money.ErrAmountOverflow) {
		t.Fatalf("expected ErrAmountOverflow on underflow, got %v", err)
	}

	// Balances remain unchanged after failed adjustments.
	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	for _, k := range kids {
		if k.ID == kidMax.ID && k.Balance != math.MaxInt64-10 {
			t.Errorf("MaxKid balance changed to %d after failed adjustment", k.Balance)
		}
		if k.ID == kidMin.ID && k.Balance != math.MinInt64+10 {
			t.Errorf("MinKid balance changed to %d after failed adjustment", k.Balance)
		}
	}

	// UpdateKid and DeleteKid with id <= 0 return ErrInvalidKid.
	for _, badID := range []int64{0, -1, -100} {
		if err := s.UpdateKid(ctx, badID, "Bad", 100, now, 0, 0, now); !errors.Is(err, model.ErrInvalidKid) {
			t.Errorf("UpdateKid(%d) err = %v, want ErrInvalidKid", badID, err)
		}
		if err := s.DeleteKid(ctx, badID); !errors.Is(err, model.ErrInvalidKid) {
			t.Errorf("DeleteKid(%d) err = %v, want ErrInvalidKid", badID, err)
		}
	}
}

func TestStoreOpenEmptyAndFilePrefixHandling(t *testing.T) {
	ctx := context.Background()

	// Reject empty and whitespace-only database paths.
	for _, badPath := range []string{"", "   ", "\t\n"} {
		if _, err := Open(ctx, badPath, defaultTestSettings()); err == nil {
			t.Fatalf("Open(%q) expected error, got nil", badPath)
		}
	}

	tempDir := t.TempDir()
	t.Chdir(tempDir)

	// Open creates ./file:test.db as a regular file with 0600 permissions.
	relFilePath := "./file:test.db"
	s, err := Open(ctx, relFilePath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", relFilePath, err)
	}
	loc, _ := time.LoadLocation("Europe/Zurich")
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, loc)
	if _, err := s.CreateKid(ctx, "PrefixKid", 100, 50, now, "admin", 0, 0, now); err != nil {
		_ = s.Close()
		t.Fatalf("CreateKid failed: %v", err)
	}
	_ = s.Close()

	cleanFile := filepath.Join(tempDir, "file:test.db")
	fi, err := os.Lstat(cleanFile)
	if err != nil {
		t.Fatalf("Lstat(%q) failed: %v", cleanFile, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("%q must not be a symlink", cleanFile)
	}
	if perm := fi.Mode().Perm(); perm != 0600 {
		t.Errorf("perm = %o, want 0600", perm)
	}

	// Open rejects a dangling symlink named ./file:sym.db without creating its target.
	symTarget := filepath.Join(tempDir, "sym_target.db")
	symLink := filepath.Join(tempDir, "file:sym.db")
	if err := os.Symlink(symTarget, symLink); err != nil {
		t.Fatalf("Symlink failed: %v", err)
	}
	_, err = Open(ctx, "./file:sym.db", defaultTestSettings())
	if err == nil || !strings.Contains(err.Error(), "the database path cannot use a symlink") {
		t.Fatalf("Open(./file:sym.db) err = %v, want symlink error", err)
	}
	if _, statErr := os.Stat(symTarget); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Open created the dangling symlink target unexpectedly: %v", statErr)
	}

	// Open fails on a file URI when its parent directory does not exist.
	// Open creates no file: directory in the current working directory.
	missingURI := "file://" + filepath.ToSlash(filepath.Join(tempDir, "nonexistent", "test.db"))
	if _, err := Open(ctx, missingURI, defaultTestSettings()); err == nil {
		t.Fatalf("Open(%q) expected error, got nil", missingURI)
	}
	if _, statErr := os.Stat(filepath.Join(tempDir, "file:")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Open created a file: directory in CWD unexpectedly: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(tempDir, "nonexistent")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Open created the missing URI parent directory unexpectedly: %v", statErr)
	}
}

func TestStoreScanNotesTextColumnUTC(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "text_notes.db")
	ctx := context.Background()

	// Create a database where notes.created uses TEXT instead of DATETIME.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	schema := `
	CREATE TABLE notes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		value TEXT,
		ledger BLOB,
		created TEXT NOT NULL,
		author TEXT NOT NULL
	);`
	if _, err := rawDB.ExecContext(ctx, schema); err != nil {
		_ = rawDB.Close()
		t.Fatalf("create notes table failed: %v", err)
	}

	rows := []struct {
		value   string
		created string
		wantUTC time.Time
	}{
		{
			value:   "naive-space-utc",
			created: "2026-03-01 12:00:00",
			wantUTC: time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC),
		},
		{
			value:   "naive-t-utc",
			created: "2026-03-01T12:15:00",
			wantUTC: time.Date(2026, time.March, 1, 12, 15, 0, 0, time.UTC),
		},
		{
			value:   "offset-minus-five",
			created: "2026-03-01T07:30:00-05:00",
			wantUTC: time.Date(2026, time.March, 1, 12, 30, 0, 0, time.UTC),
		},
		{
			value:   "space-offset-minus-five",
			created: "2026-03-01 07:45:00-05:00",
			wantUTC: time.Date(2026, time.March, 1, 12, 45, 0, 0, time.UTC),
		},
		{
			value:   "fractional-z-utc",
			created: "2026-03-01T12:50:00.250Z",
			wantUTC: time.Date(2026, time.March, 1, 12, 50, 0, 250_000_000, time.UTC),
		},
		{
			value:   "fractional-naive-space-utc",
			created: "2026-03-01 12:55:00.500",
			wantUTC: time.Date(2026, time.March, 1, 12, 55, 0, 500_000_000, time.UTC),
		},
		{
			value:   "fractional-naive-t-utc",
			created: "2026-03-01T12:58:00.750",
			wantUTC: time.Date(2026, time.March, 1, 12, 58, 0, 750_000_000, time.UTC),
		},
	}

	for _, r := range rows {
		if _, err := rawDB.ExecContext(ctx, `INSERT INTO notes (value, ledger, created, author) VALUES (?, NULL, ?, ?);`, r.value, r.created, "legacy"); err != nil {
			_ = rawDB.Close()
			t.Fatalf("insert note %q failed: %v", r.value, err)
		}
	}
	_ = rawDB.Close()

	s, err := Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatalf("LoadLocation failed: %v", err)
	}

	notes, err := s.listNotes(ctx, 20, loc)
	if err != nil {
		t.Fatalf("listNotes failed: %v", err)
	}
	if len(notes) != len(rows) {
		t.Fatalf("got %d notes, want %d", len(notes), len(rows))
	}

	// Check that scanNotes orders and parses TEXT timestamps as UTC before converting to loc.
	for i := 0; i < len(rows); i++ {
		want := rows[len(rows)-1-i]
		got := notes[i]
		if got.Value != want.value {
			t.Errorf("notes[%d].Value = %q, want %q", i, got.Value, want.value)
		}
		if !got.Created.Equal(want.wantUTC) {
			t.Errorf("notes[%d] (%s) Created = %v, want instant %v", i, got.Value, got.Created, want.wantUTC)
		}
		if got.Created.Location().String() != loc.String() {
			t.Errorf("notes[%d].Created location = %s, want %s", i, got.Created.Location(), loc)
		}
	}
}

func TestStoreDSTMidnightSpringForward(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatalf("LoadLocation America/Havana failed: %v", err)
	}

	tests := []struct {
		name           string
		initialDate    string
		checkNow       time.Time
		wantBalance    int64
		wantLastDate   string
		wantRawDate    string
		wantNotesCount int
	}{
		{
			name:           "March 7 23:00 does not fire March 8 allowance early",
			initialDate:    "2026-02-08",
			checkNow:       time.Date(2026, time.March, 7, 23, 0, 0, 0, havana),
			wantBalance:    1000,
			wantLastDate:   "2026-02-08",
			wantRawDate:    "2026-03-08",
			wantNotesCount: 0,
		},
		{
			name:           "March 8 01:00 fires March 8 allowance and preserves day 8",
			initialDate:    "2026-02-08",
			checkNow:       time.Date(2026, time.March, 8, 1, 0, 0, 0, havana),
			wantBalance:    1500,
			wantLastDate:   "2026-03-08",
			wantRawDate:    "2026-03-08",
			wantNotesCount: 1,
		},
		{
			name:           "April 7 23:00 does not fire April 8 allowance early",
			initialDate:    "2026-03-08",
			checkNow:       time.Date(2026, time.April, 7, 23, 0, 0, 0, havana),
			wantBalance:    1000,
			wantLastDate:   "2026-03-08",
			wantRawDate:    "2026-03-08",
			wantNotesCount: 0,
		},
		{
			name:           "April 8 00:00 fires April 8 allowance from March 8 baseline",
			initialDate:    "2026-03-08",
			checkNow:       time.Date(2026, time.April, 8, 0, 0, 0, 0, havana),
			wantBalance:    1500,
			wantLastDate:   "2026-04-08",
			wantRawDate:    "2026-04-08",
			wantNotesCount: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			dbPath := filepath.Join(tempDir, "havana_dst.db")
			ctx := context.Background()

			settings := defaultTestSettings()
			settings.Timezone = "America/Havana"
			st, err := Open(ctx, dbPath, settings)
			if err != nil {
				t.Fatalf("Open failed: %v", err)
			}
			defer func() { _ = st.Close() }()

			lastDate, err := model.ParseCalendarDate(tc.initialDate, havana)
			if err != nil {
				t.Fatalf("ParseCalendarDate failed: %v", err)
			}
			createNow := model.StartOfDay(2026, time.February, 8, havana)
			if _, err := st.CreateKid(ctx, "Sofia", 1000, 500, lastDate, "admin", 0, 0, createNow); err != nil {
				t.Fatalf("CreateKid failed: %v", err)
			}

			// Check that scanKids preserves bare YYYY-MM-DD dates.
			if _, err := st.CreateKid(ctx, "RawDateKid", 0, 0, lastDate, "admin", 0, 0, createNow); err != nil {
				t.Fatalf("CreateKid RawDateKid failed: %v", err)
			}
			if _, err := st.db.ExecContext(ctx, `UPDATE kids SET lastAllowance = '2026-03-08' WHERE name = 'RawDateKid';`); err != nil {
				t.Fatalf("update raw date failed: %v", err)
			}

			preKids, err := st.ListKids(ctx, havana)
			if err != nil {
				t.Fatalf("ListKids failed: %v", err)
			}
			for _, k := range preKids {
				if k.Name == "RawDateKid" && k.LastAllowance.In(havana).Format("2006-01-02") != "2026-03-08" {
					t.Fatalf("pre-check RawDateKid LastAllowance = %s, want 2026-03-08", k.LastAllowance.In(havana).Format("2006-01-02"))
				}
			}

			homeData, err := st.LoadHomeData(ctx, 20, tc.checkNow)
			if err != nil {
				t.Fatalf("LoadHomeData failed: %v", err)
			}
			var sofia, rawKid *model.Kid
			for i := range homeData.Kids {
				switch homeData.Kids[i].Name {
				case "Sofia":
					sofia = &homeData.Kids[i]
				case "RawDateKid":
					rawKid = &homeData.Kids[i]
				}
			}
			if sofia == nil || rawKid == nil {
				t.Fatalf("expected both child accounts, got %+v", homeData.Kids)
			}
			if sofia.Balance != tc.wantBalance {
				t.Errorf("Sofia balance = %d, want %d", sofia.Balance, tc.wantBalance)
			}
			if gotDate := sofia.LastAllowance.In(havana).Format("2006-01-02"); gotDate != tc.wantLastDate {
				t.Errorf("Sofia LastAllowance = %s, want %s", gotDate, tc.wantLastDate)
			}
			if gotRawDate := rawKid.LastAllowance.In(havana).Format("2006-01-02"); gotRawDate != tc.wantRawDate {
				t.Errorf("RawDateKid LastAllowance = %s, want %s", gotRawDate, tc.wantRawDate)
			}
			// Check allowance notes (excluding the initial balance note).
			var allowNotes int
			for _, n := range homeData.Notes {
				if strings.Contains(n.Value, "monthly allowance") {
					allowNotes++
				}
			}
			if allowNotes != tc.wantNotesCount {
				t.Errorf("allowance notes = %d, want %d", allowNotes, tc.wantNotesCount)
			}
		})
	}
}

func TestStoreScanKidsNaiveTextDSTPreservation(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatalf("LoadLocation America/Havana failed: %v", err)
	}

	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "naive_text_dst.db")
	ctx := context.Background()

	// Create a child accounts table with lastAllowance TEXT NOT NULL and a naive DST midnight timestamp.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	schema := `
	CREATE TABLE kids (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		balance INTEGER NOT NULL,
		allowance INTEGER NOT NULL,
		lastAllowance TEXT NOT NULL
	);`
	if _, err := rawDB.ExecContext(ctx, schema); err != nil {
		_ = rawDB.Close()
		t.Fatalf("create kids table failed: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO kids (name, balance, allowance, lastAllowance) VALUES ('Sofia', 1000, 500, '2026-03-08 00:00:00');`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("insert child account failed: %v", err)
	}
	_ = rawDB.Close()

	settings := defaultTestSettings()
	settings.Timezone = "America/Havana"
	st, err := Open(ctx, dbPath, settings)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Check that scanKids preserves 2026-03-08 without a backward shift to 2026-03-07.
	kids, err := st.ListKids(ctx, havana)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	if len(kids) != 1 {
		t.Fatalf("got %d child accounts, want 1", len(kids))
	}
	if gotDate := kids[0].LastAllowance.In(havana).Format("2006-01-02"); gotDate != "2026-03-08" {
		t.Fatalf("initial LastAllowance = %s, want 2026-03-08", gotDate)
	}

	// Check that November 7 at 23:00 pays April through October only (7 months).
	nov7 := time.Date(2026, time.November, 7, 23, 0, 0, 0, havana)
	homeNov7, err := st.LoadHomeData(ctx, 20, nov7)
	if err != nil {
		t.Fatalf("LoadHomeData on Nov 7 failed: %v", err)
	}
	if homeNov7.Kids[0].Balance != 4500 {
		t.Errorf("Nov 7 balance = %d, want 4500", homeNov7.Kids[0].Balance)
	}
	if gotDate := homeNov7.Kids[0].LastAllowance.In(havana).Format("2006-01-02"); gotDate != "2026-10-08" {
		t.Errorf("Nov 7 LastAllowance = %s, want 2026-10-08", gotDate)
	}

	// Check that November 8 pays the November allowance on 2026-11-08, not 2026-11-07.
	nov8 := time.Date(2026, time.November, 8, 12, 0, 0, 0, havana)
	homeNov8, err := st.LoadHomeData(ctx, 20, nov8)
	if err != nil {
		t.Fatalf("LoadHomeData on Nov 8 failed: %v", err)
	}
	if homeNov8.Kids[0].Balance != 5000 {
		t.Errorf("Nov 8 balance = %d, want 5000", homeNov8.Kids[0].Balance)
	}
	if gotDate := homeNov8.Kids[0].LastAllowance.In(havana).Format("2006-01-02"); gotDate != "2026-11-08" {
		t.Errorf("Nov 8 LastAllowance = %s, want 2026-11-08", gotDate)
	}
}

func TestStoreSettingsFailClosedOnCorruptedOrMissingNumericSettings(t *testing.T) {
	tests := []struct {
		name      string
		key       string
		query     string
		wantText  string
		wantErrIs error
	}{
		{
			name:      "invalid birthday allowance increment",
			key:       "birthday_allowance_increment",
			query:     `UPDATE settings SET value = 'invalid' WHERE key = ?;`,
			wantText:  "the store cannot parse the setting for birthday allowance increment",
			wantErrIs: strconv.ErrSyntax,
		},
		{
			name:      "empty birthday allowance increment",
			key:       "birthday_allowance_increment",
			query:     `UPDATE settings SET value = '' WHERE key = ?;`,
			wantText:  "the store cannot parse the setting for birthday allowance increment",
			wantErrIs: strconv.ErrSyntax,
		},
		{
			name:      "overflow birthday allowance increment",
			key:       "birthday_allowance_increment",
			query:     `UPDATE settings SET value = '99999999999999999999999999' WHERE key = ?;`,
			wantText:  "the store cannot parse the setting for birthday allowance increment",
			wantErrIs: strconv.ErrRange,
		},
		{
			name:      "missing birthday allowance increment",
			key:       "birthday_allowance_increment",
			query:     `DELETE FROM settings WHERE key = ?;`,
			wantText:  "the store cannot find the setting for birthday allowance increment",
			wantErrIs: sql.ErrNoRows,
		},
		{
			name:      "invalid default note count",
			key:       "default_note_count",
			query:     `UPDATE settings SET value = 'invalid' WHERE key = ?;`,
			wantText:  "the store cannot parse the setting for default note count",
			wantErrIs: strconv.ErrSyntax,
		},
		{
			name:      "missing default note count",
			key:       "default_note_count",
			query:     `DELETE FROM settings WHERE key = ?;`,
			wantText:  "the store cannot find the setting for default note count",
			wantErrIs: sql.ErrNoRows,
		},
		{
			name:      "invalid maximum note count",
			key:       "max_note_count",
			query:     `UPDATE settings SET value = 'invalid' WHERE key = ?;`,
			wantText:  "the store cannot parse the setting for maximum note count",
			wantErrIs: strconv.ErrSyntax,
		},
		{
			name:      "missing maximum note count",
			key:       "max_note_count",
			query:     `DELETE FROM settings WHERE key = ?;`,
			wantText:  "the store cannot find the setting for maximum note count",
			wantErrIs: sql.ErrNoRows,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestStore(t)
			ctx := context.Background()

			if _, err := s.db.ExecContext(ctx, tc.query, tc.key); err != nil {
				t.Fatalf("mutate settings row %q failed: %v", tc.key, err)
			}

			_, err := s.Settings(ctx)
			if err == nil {
				t.Fatalf("Settings() expected error for %s, got nil", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("Settings() error = %q, want substring %q", err.Error(), tc.wantText)
			}
			if !errors.Is(err, tc.wantErrIs) {
				t.Fatalf("Settings() error = %v, want wrapped %v", err, tc.wantErrIs)
			}
		})
	}
}

func TestStoreSourceCurrenciesSettingsPersistence(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "fx_settings.db")
	ctx := context.Background()

	defaults := defaultTestSettings()
	defaults.SourceCurrencies = "USD,EUR"
	s, err := Open(ctx, dbPath, defaults)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	loaded, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings failed: %v", err)
	}
	if loaded.SourceCurrencies != "USD,EUR" {
		t.Fatalf("SourceCurrencies = %q, want USD,EUR", loaded.SourceCurrencies)
	}

	updated := loaded
	updated.SourceCurrencies = "USD,GBP"
	if err := s.UpdateSettings(ctx, updated); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}

	reloaded, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings reload failed: %v", err)
	}
	if reloaded.SourceCurrencies != "USD,GBP" {
		t.Fatalf("reloaded SourceCurrencies = %q, want USD,GBP", reloaded.SourceCurrencies)
	}

	// Clearing source currencies succeeds and persists.
	updated.SourceCurrencies = ""
	if err := s.UpdateSettings(ctx, updated); err != nil {
		t.Fatalf("UpdateSettings clear failed: %v", err)
	}
	cleared, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings after clear failed: %v", err)
	}
	if cleared.SourceCurrencies != "" {
		t.Fatalf("cleared SourceCurrencies = %q, want empty", cleared.SourceCurrencies)
	}
}

func TestStoreTwoAdminsConcurrentDeleteAndDemote(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()

	admin1, err := s.CreateUser(ctx, "admin1", true)
	if err != nil {
		t.Fatalf("CreateUser admin1 failed: %v", err)
	}
	admin2, err := s.CreateUser(ctx, "admin2", true)
	if err != nil {
		t.Fatalf("CreateUser admin2 failed: %v", err)
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, 4)

	run := func(fn func() error) {
		defer wg.Done()
		<-start
		errCh <- fn()
	}

	wg.Add(4)
	go run(func() error { return s.DeleteUser(ctx, admin1.ID) })
	go run(func() error { return s.DeleteUser(ctx, admin2.ID) })
	go run(func() error { return s.SetUserAdmin(ctx, admin1.ID, false) })
	go run(func() error { return s.SetUserAdmin(ctx, admin2.ID, false) })

	close(start)
	wg.Wait()
	close(errCh)

	var successes int
	for err := range errCh {
		if err == nil {
			successes++
		} else if !errors.Is(err, ErrLastAdmin) && !errors.Is(err, ErrUserNotFound) {
			t.Errorf("unexpected error during concurrent admin removal: %v", err)
		}
	}
	if successes == 0 {
		t.Fatal("expected at least one concurrent operation on 2 admins to succeed")
	}

	remaining, err := s.CountAdmins(ctx)
	if err != nil {
		t.Fatalf("CountAdmins failed: %v", err)
	}
	if remaining != 1 {
		t.Fatalf("remaining admins = %d, want exactly 1", remaining)
	}
}

func TestStoreCrossZoneLastAllowanceNormalization(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	// 2026-03-01 23:30 UTC is 2026-03-02 00:30 in Europe/Zurich (+01:00).
	utcInput := time.Date(2026, time.March, 1, 23, 30, 0, 0, time.UTC)
	now := time.Date(2026, time.March, 10, 12, 0, 0, 0, loc)

	kid, err := s.CreateKid(ctx, "Nora", 1000, 500, utcInput, "admin", 0, 0, now)
	if err != nil {
		t.Fatalf("CreateKid failed: %v", err)
	}

	wantStart := model.StartOfDay(2026, time.March, 2, loc)
	if !kid.LastAllowance.Equal(wantStart) {
		t.Fatalf("CreateKid LastAllowance = %v, want %v", kid.LastAllowance, wantStart)
	}
	if kid.AllowanceDay != 2 {
		t.Fatalf("CreateKid AllowanceDay = %d, want 2", kid.AllowanceDay)
	}

	// Update with a cross-zone timestamp from UTC-5 (2026-04-14 23:30-05:00 = 2026-04-15 06:30+02:00).
	nyLoc := time.FixedZone("EST", -5*3600)
	updateInput := time.Date(2026, time.April, 14, 23, 30, 0, 0, nyLoc)
	if err := s.UpdateKid(ctx, kid.ID, "Nora", 600, updateInput, 0, 0, now); err != nil {
		t.Fatalf("UpdateKid failed: %v", err)
	}

	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	wantUpdated := model.StartOfDay(2026, time.April, 15, loc)
	if !kids[0].LastAllowance.Equal(wantUpdated) {
		t.Fatalf("UpdateKid LastAllowance = %v, want %v", kids[0].LastAllowance, wantUpdated)
	}
	if kids[0].AllowanceDay != 15 {
		t.Fatalf("UpdateKid AllowanceDay = %d, want 15", kids[0].AllowanceDay)
	}

	// Out-of-range years fail validation.
	ancient := time.Date(26, time.January, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.CreateKid(ctx, "Ancient", 0, 100, ancient, "admin", 0, 0, now); !errors.Is(err, model.ErrInvalidKid) {
		t.Fatalf("CreateKid year 0026 err = %v, want ErrInvalidKid", err)
	}
	if err := s.UpdateKid(ctx, kid.ID, "Nora", 600, ancient, 0, 0, now); !errors.Is(err, model.ErrInvalidKid) {
		t.Fatalf("UpdateKid year 0026 err = %v, want ErrInvalidKid", err)
	}
}

func TestStoreUpgradeNonISOCurrencyWithDefaultSourceCurrencies(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "non_iso_upgrade.db")
	ctx := context.Background()

	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	seedSQL := `
	CREATE TABLE settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);
	INSERT INTO settings (key, value) VALUES
		('page_title', 'Family Bank'),
		('currency', 'Fr.'),
		('timezone', 'Europe/Zurich'),
		('default_note_count', '20'),
		('max_note_count', '500'),
		('allowance_author', 'system'),
		('birthday_allowance_increment', '0');`
	if _, err := rawDB.ExecContext(ctx, seedSQL); err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed non-ISO currency db failed: %v", err)
	}
	_ = rawDB.Close()

	defaults := defaultTestSettings()
	defaults.SourceCurrencies = "USD"

	s, err := Open(ctx, dbPath, defaults)
	if err != nil {
		t.Fatalf("Open with non-ISO stored currency and default SourceCurrencies failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings failed: %v", err)
	}
	if settings.Currency != "Fr." {
		t.Fatalf("Currency = %q, want Fr.", settings.Currency)
	}
	if settings.SourceCurrencies != "" {
		t.Fatalf("SourceCurrencies = %q, want empty string", settings.SourceCurrencies)
	}
}

func TestStoreBirthdayEditAfterSameYearIncrementNoDuplicate(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings failed: %v", err)
	}
	settings.BirthdayAllowanceIncrement = 200
	if err := s.UpdateSettings(ctx, settings); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}

	march1 := time.Date(2026, time.March, 1, 0, 0, 0, 0, loc)
	kid, err := s.CreateKid(ctx, "Maya", 1000, 500, march1, "admin", 3, 15, march1)
	if err != nil {
		t.Fatalf("CreateKid failed: %v", err)
	}

	// Trigger the 2026 birthday increment on March 20.
	march20 := time.Date(2026, time.March, 20, 12, 0, 0, 0, loc)
	if err := s.ApplyAllowance(ctx, march20); err != nil {
		t.Fatalf("ApplyAllowance March 20 failed: %v", err)
	}
	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	if kids[0].Allowance != 700 || kids[0].LastBirthdayYear != 2026 {
		t.Fatalf("after March 20 increment got allowance=%d year=%d, want 700 and 2026", kids[0].Allowance, kids[0].LastBirthdayYear)
	}

	// Edit birthday to April 10 on March 20 (later in the same year).
	if err := s.UpdateKid(ctx, kid.ID, "Maya", kids[0].Allowance, kids[0].LastAllowance, 4, 10, march20); err != nil {
		t.Fatalf("UpdateKid birthday edit failed: %v", err)
	}

	// Advance to April 15, 2026: monthly allowance runs, but no duplicate 2026 birthday increment runs.
	april15 := time.Date(2026, time.April, 15, 12, 0, 0, 0, loc)
	if err := s.ApplyAllowance(ctx, april15); err != nil {
		t.Fatalf("ApplyAllowance April 15 failed: %v", err)
	}
	kids, err = s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids after April 15 failed: %v", err)
	}
	if kids[0].Allowance != 700 {
		t.Fatalf("Allowance after April 15 = %d, want 700 (no duplicate increment in 2026)", kids[0].Allowance)
	}
	if kids[0].LastBirthdayYear != 2026 {
		t.Fatalf("LastBirthdayYear = %d, want 2026", kids[0].LastBirthdayYear)
	}

	// Advance to April 15, 2027: the 2027 birthday increment fires once.
	april2027 := time.Date(2027, time.April, 15, 12, 0, 0, 0, loc)
	if err := s.ApplyAllowance(ctx, april2027); err != nil {
		t.Fatalf("ApplyAllowance April 2027 failed: %v", err)
	}
	kids, err = s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids after April 2027 failed: %v", err)
	}
	if kids[0].Allowance != 900 || kids[0].LastBirthdayYear != 2027 {
		t.Fatalf("after April 2027 got allowance=%d year=%d, want 900 and 2027", kids[0].Allowance, kids[0].LastBirthdayYear)
	}
}

func TestStoreRecordAdjustmentZeroDeltaAndValidation(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, loc)

	alice, err := s.CreateKid(ctx, "Alice", 1000, 0, now, "admin", 0, 0, now)
	if err != nil {
		t.Fatalf("CreateKid Alice failed: %v", err)
	}
	bob, err := s.CreateKid(ctx, "Bob", 2000, 0, now, "admin", 0, 0, now)
	if err != nil {
		t.Fatalf("CreateKid Bob failed: %v", err)
	}

	// Zero-delta map with empty or whitespace note returns ErrNoChanges.
	if err := s.RecordAdjustment(ctx, "admin", "   ", map[int64]int64{alice.ID: 0}, now); !errors.Is(err, ErrNoChanges) {
		t.Fatalf("zero-delta adjustment err = %v, want ErrNoChanges", err)
	}

	// Empty author or control chars fail validation.
	if err := s.RecordAdjustment(ctx, "", "Note", map[int64]int64{alice.ID: 100}, now); err == nil {
		t.Fatal("expected error for empty author, got nil")
	}
	if err := s.RecordAdjustment(ctx, "bad\nauthor", "Note", map[int64]int64{alice.ID: 100}, now); err == nil {
		t.Fatal("expected error for control char in author, got nil")
	}

	// Zero timestamp fails validation.
	if err := s.RecordAdjustment(ctx, "admin", "Note", map[int64]int64{alice.ID: 100}, time.Time{}); err == nil {
		t.Fatal("expected error for zero timestamp, got nil")
	}

	// Mixed zero and non-zero delta filters out the zero-delta entry and trims note text.
	if err := s.RecordAdjustment(ctx, "admin", "  Bonus  ", map[int64]int64{alice.ID: 0, bob.ID: 250}, now.Add(time.Minute)); err != nil {
		t.Fatalf("mixed delta RecordAdjustment failed: %v", err)
	}

	notes, err := s.listNotes(ctx, 1, loc)
	if err != nil {
		t.Fatalf("listNotes failed: %v", err)
	}
	if len(notes) != 1 {
		t.Fatalf("len(notes) = %d, want 1", len(notes))
	}
	if notes[0].Value != "Bonus" {
		t.Errorf("note Value = %q, want Bonus", notes[0].Value)
	}
	if len(notes[0].Ledger) != 1 || notes[0].Ledger[0].KidID != bob.ID || notes[0].Ledger[0].Diff != 250 {
		t.Fatalf("unexpected ledger entries: %+v", notes[0].Ledger)
	}
}

func TestStoreLoadHomeDataSingleKidOverflowAndEffectiveNoteCount(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()
	jan1 := time.Date(2026, time.January, 1, 0, 0, 0, 0, loc)

	if _, err := s.CreateKid(ctx, "OverflowKid", math.MaxInt64-10, 500, jan1, "admin", 0, 0, jan1); err != nil {
		t.Fatalf("CreateKid OverflowKid failed: %v", err)
	}
	if _, err := s.CreateKid(ctx, "HealthyKid", 1000, 500, jan1, "admin", 0, 0, jan1); err != nil {
		t.Fatalf("CreateKid HealthyKid failed: %v", err)
	}

	march15 := time.Date(2026, time.March, 15, 12, 0, 0, 0, loc)
	// Request an out-of-range note count (99999) so LoadHomeData falls back to DefaultNoteCount (20).
	homeData, err := s.LoadHomeData(ctx, 99999, march15)
	if err != nil {
		t.Fatalf("LoadHomeData failed on single-kid overflow: %v", err)
	}
	if !errors.Is(homeData.AllowanceError, money.ErrAmountOverflow) {
		t.Fatalf("homeData.AllowanceError = %v, want ErrAmountOverflow", homeData.AllowanceError)
	}
	if homeData.EffectiveNoteCount != 20 {
		t.Fatalf("homeData.EffectiveNoteCount = %d, want 20", homeData.EffectiveNoteCount)
	}

	byName := make(map[string]model.Kid, len(homeData.Kids))
	for _, k := range homeData.Kids {
		byName[k.Name] = k
	}
	if byName["HealthyKid"].Balance != 2000 {
		t.Fatalf("HealthyKid.Balance = %d, want 2000", byName["HealthyKid"].Balance)
	}
	if byName["OverflowKid"].Balance != math.MaxInt64-10 {
		t.Fatalf("OverflowKid.Balance = %d, want unchanged %d", byName["OverflowKid"].Balance, math.MaxInt64-10)
	}

	// Verify explicit valid note count is returned on EffectiveNoteCount.
	homeValid, err := s.LoadHomeData(ctx, 7, jan1)
	if err != nil {
		t.Fatalf("LoadHomeData valid note count failed: %v", err)
	}
	if homeValid.EffectiveNoteCount != 7 {
		t.Fatalf("homeValid.EffectiveNoteCount = %d, want 7", homeValid.EffectiveNoteCount)
	}
}

func TestStoreAllowanceDayPersistenceAcrossShortMonths(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	jan31 := time.Date(2025, time.January, 31, 0, 0, 0, 0, loc)
	kid, err := s.CreateKid(ctx, "MonthEnd", 0, 500, jan31, "admin", 0, 0, jan31)
	if err != nil {
		t.Fatalf("CreateKid failed: %v", err)
	}
	if kid.AllowanceDay != 31 {
		t.Fatalf("AllowanceDay = %d, want 31", kid.AllowanceDay)
	}

	steps := []struct {
		now         time.Time
		wantDate    string
		wantBalance int64
	}{
		{now: time.Date(2025, time.March, 5, 12, 0, 0, 0, loc), wantDate: "2025-02-28", wantBalance: 500},
		{now: time.Date(2025, time.April, 5, 12, 0, 0, 0, loc), wantDate: "2025-03-31", wantBalance: 1000},
		{now: time.Date(2025, time.May, 5, 12, 0, 0, 0, loc), wantDate: "2025-04-30", wantBalance: 1500},
		{now: time.Date(2025, time.June, 5, 12, 0, 0, 0, loc), wantDate: "2025-05-31", wantBalance: 2000},
	}

	for _, step := range steps {
		homeData, err := s.LoadHomeData(ctx, 20, step.now)
		if err != nil {
			t.Fatalf("LoadHomeData(%v) failed: %v", step.now, err)
		}
		if len(homeData.Kids) != 1 {
			t.Fatalf("len(Kids) = %d, want 1", len(homeData.Kids))
		}
		got := homeData.Kids[0]
		if gotDate := got.LastAllowance.In(loc).Format("2006-01-02"); gotDate != step.wantDate {
			t.Fatalf("at %v LastAllowance = %s, want %s", step.now, gotDate, step.wantDate)
		}
		if got.AllowanceDay != 31 {
			t.Fatalf("at %v AllowanceDay = %d, want 31", step.now, got.AllowanceDay)
		}
		if got.Balance != step.wantBalance {
			t.Fatalf("at %v Balance = %d, want %d", step.now, got.Balance, step.wantBalance)
		}
	}
}

func TestStoreOpenRejectsWALAndSHMSymlinksAndInvalidDefaults(t *testing.T) {
	tempDir := t.TempDir()
	ctx := context.Background()

	// Invalid defaults fail closed before creating any file.
	badDefaults := defaultTestSettings()
	badDefaults.PageTitle = ""
	badPath := filepath.Join(tempDir, "invalid_defaults.db")
	if _, err := Open(ctx, badPath, badDefaults); err == nil {
		t.Fatal("Open with invalid defaults expected error, got nil")
	}
	if _, err := os.Stat(badPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Open created file on invalid defaults: %v", err)
	}

	// Reject symlinked -wal and -shm sidecar files.
	for _, suffix := range []string{"-wal", "-shm"} {
		dbPath := filepath.Join(tempDir, "sidecar"+suffix+".db")
		sidecarLink := dbPath + suffix
		target := filepath.Join(tempDir, "target"+suffix)
		if err := os.Symlink(target, sidecarLink); err != nil {
			t.Fatalf("Symlink(%s) failed: %v", suffix, err)
		}
		_, err := Open(ctx, dbPath, defaultTestSettings())
		if err == nil || !strings.Contains(err.Error(), "the database path cannot use a symlink") {
			t.Fatalf("Open with %s symlink err = %v, want symlink error", suffix, err)
		}
	}
}

func TestStoreUpdateKidPreservesAllowanceDay(t *testing.T) {
	s, loc := newTestStore(t)
	ctx := context.Background()

	jan31 := time.Date(2025, time.January, 31, 0, 0, 0, 0, loc)
	kid, err := s.CreateKid(ctx, "MonthEnd", 0, 500, jan31, "admin", 0, 0, jan31)
	if err != nil {
		t.Fatalf("CreateKid failed: %v", err)
	}
	if kid.AllowanceDay != 31 {
		t.Fatalf("initial AllowanceDay = %d, want 31", kid.AllowanceDay)
	}

	// Apply the February 28 clamped payout.
	mar1 := time.Date(2025, time.March, 1, 12, 0, 0, 0, loc)
	if err := s.ApplyAllowance(ctx, mar1); err != nil {
		t.Fatalf("ApplyAllowance March 1 failed: %v", err)
	}
	kids, err := s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids after February payout failed: %v", err)
	}
	if len(kids) != 1 {
		t.Fatalf("len(kids) = %d, want 1", len(kids))
	}
	if gotDate := kids[0].LastAllowance.In(loc).Format("2006-01-02"); gotDate != "2025-02-28" {
		t.Fatalf("LastAllowance = %s, want 2025-02-28", gotDate)
	}
	if kids[0].AllowanceDay != 31 || kids[0].Balance != 500 {
		t.Fatalf("after February payout got AllowanceDay=%d Balance=%d, want 31 and 500", kids[0].AllowanceDay, kids[0].Balance)
	}

	// Edit name, allowance, and birthday while keeping lastAllowance on 2025-02-28.
	feb28 := time.Date(2025, time.February, 28, 0, 0, 0, 0, loc)
	if err := s.UpdateKid(ctx, kid.ID, "MonthEndEdited", 600, feb28, 6, 15, mar1); err != nil {
		t.Fatalf("UpdateKid keeping lastAllowance failed: %v", err)
	}
	kids, err = s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids after UpdateKid failed: %v", err)
	}
	if kids[0].Name != "MonthEndEdited" || kids[0].Allowance != 600 || kids[0].AllowanceDay != 31 {
		t.Fatalf("after UpdateKid got %+v, want Name=MonthEndEdited Allowance=600 AllowanceDay=31", kids[0])
	}

	// March 30 must not trigger a payout because the anchor day remains 31.
	mar30 := time.Date(2025, time.March, 30, 12, 0, 0, 0, loc)
	if err := s.ApplyAllowance(ctx, mar30); err != nil {
		t.Fatalf("ApplyAllowance March 30 failed: %v", err)
	}
	kids, err = s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids after March 30 failed: %v", err)
	}
	if kids[0].Balance != 500 || kids[0].LastAllowance.In(loc).Format("2006-01-02") != "2025-02-28" {
		t.Fatalf("unexpected early payout on March 30: %+v", kids[0])
	}

	// March 31 triggers the payout and keeps AllowanceDay at 31.
	mar31 := time.Date(2025, time.March, 31, 12, 0, 0, 0, loc)
	if err := s.ApplyAllowance(ctx, mar31); err != nil {
		t.Fatalf("ApplyAllowance March 31 failed: %v", err)
	}
	kids, err = s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids after March 31 failed: %v", err)
	}
	if gotDate := kids[0].LastAllowance.In(loc).Format("2006-01-02"); gotDate != "2025-03-31" {
		t.Fatalf("LastAllowance = %s, want 2025-03-31", gotDate)
	}
	if kids[0].AllowanceDay != 31 || kids[0].Balance != 1100 {
		t.Fatalf("after March 31 payout got AllowanceDay=%d Balance=%d, want 31 and 1100", kids[0].AllowanceDay, kids[0].Balance)
	}

	// Changing lastAllowance to a different date updates AllowanceDay.
	mar15 := time.Date(2025, time.March, 15, 0, 0, 0, 0, loc)
	if err := s.UpdateKid(ctx, kid.ID, "MonthEndEdited", 600, mar15, 6, 15, mar31); err != nil {
		t.Fatalf("UpdateKid changing lastAllowance failed: %v", err)
	}
	kids, err = s.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids after changing lastAllowance failed: %v", err)
	}
	if gotDate := kids[0].LastAllowance.In(loc).Format("2006-01-02"); gotDate != "2025-03-15" {
		t.Fatalf("LastAllowance = %s, want 2025-03-15", gotDate)
	}
	if kids[0].AllowanceDay != 15 {
		t.Fatalf("AllowanceDay after date change = %d, want 15", kids[0].AllowanceDay)
	}
}

func TestStoreLegacyAllowanceDayUpgrade(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "legacy_allowance_day.db")
	ctx := context.Background()

	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	legacySchema := `
	CREATE TABLE kids (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		balance INTEGER NOT NULL,
		allowance INTEGER NOT NULL,
		lastAllowance DATETIME NOT NULL,
		birthday_month INTEGER NOT NULL DEFAULT 0,
		birthday_day INTEGER NOT NULL DEFAULT 0,
		last_birthday_year INTEGER NOT NULL DEFAULT 0
	);
	INSERT INTO kids (name, balance, allowance, lastAllowance)
	VALUES ('LegacyMonthEnd', 0, 500, '2025-01-31T00:00:00+01:00');`
	if _, err := rawDB.ExecContext(ctx, legacySchema); err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed legacy database failed: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close raw database failed: %v", err)
	}

	// Open runs the ALTER TABLE migration and sets allowance_day = 0 on legacy rows.
	s, err := Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open legacy database failed: %v", err)
	}
	defer func() { _ = s.Close() }()

	var migratedAllowanceDay int
	if err := s.db.QueryRowContext(ctx, `SELECT allowance_day FROM kids WHERE name = 'LegacyMonthEnd';`).Scan(&migratedAllowanceDay); err != nil {
		t.Fatalf("query migrated allowance_day failed: %v", err)
	}
	if migratedAllowanceDay != 0 {
		t.Fatalf("migrated allowance_day = %d, want 0", migratedAllowanceDay)
	}

	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatalf("LoadLocation failed: %v", err)
	}

	steps := []struct {
		now         time.Time
		wantDate    string
		wantBalance int64
	}{
		{now: time.Date(2025, time.March, 5, 12, 0, 0, 0, loc), wantDate: "2025-02-28", wantBalance: 500},
		{now: time.Date(2025, time.March, 30, 12, 0, 0, 0, loc), wantDate: "2025-02-28", wantBalance: 500},
		{now: time.Date(2025, time.March, 31, 12, 0, 0, 0, loc), wantDate: "2025-03-31", wantBalance: 1000},
		{now: time.Date(2025, time.April, 30, 12, 0, 0, 0, loc), wantDate: "2025-04-30", wantBalance: 1500},
		{now: time.Date(2025, time.May, 31, 12, 0, 0, 0, loc), wantDate: "2025-05-31", wantBalance: 2000},
	}

	for _, step := range steps {
		homeData, err := s.LoadHomeData(ctx, 20, step.now)
		if err != nil {
			t.Fatalf("LoadHomeData(%v) failed: %v", step.now, err)
		}
		if len(homeData.Kids) != 1 {
			t.Fatalf("len(Kids) = %d, want 1", len(homeData.Kids))
		}
		got := homeData.Kids[0]
		if gotDate := got.LastAllowance.In(loc).Format("2006-01-02"); gotDate != step.wantDate {
			t.Fatalf("at %v LastAllowance = %s, want %s", step.now, gotDate, step.wantDate)
		}
		if got.AllowanceDay != 31 {
			t.Fatalf("at %v AllowanceDay = %d, want 31", step.now, got.AllowanceDay)
		}
		if got.Balance != step.wantBalance {
			t.Fatalf("at %v Balance = %d, want %d", step.now, got.Balance, step.wantBalance)
		}
	}

	var persistedAllowanceDay int
	if err := s.db.QueryRowContext(ctx, `SELECT allowance_day FROM kids WHERE name = 'LegacyMonthEnd';`).Scan(&persistedAllowanceDay); err != nil {
		t.Fatalf("query persisted allowance_day failed: %v", err)
	}
	if persistedAllowanceDay != 31 {
		t.Fatalf("persisted allowance_day in SQLite = %d, want 31", persistedAllowanceDay)
	}
}
