package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// schemaOf reads the database version of the file at path.
func schemaOf(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// listUpdateCopies lists the copies made before updating the database at path.
func listUpdateCopies(t *testing.T, path string) []string {
	t.Helper()
	copies, err := filepath.Glob(strings.TrimSuffix(path, ".db") + "-before-update-*.db")
	if err != nil {
		t.Fatal(err)
	}
	return copies
}

func TestCopyBeforeUpdate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	// A database from the Paperwait before this one.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	migrateTo(t, db, SchemaVersion()-1)
	db.Close()
	// Copies from earlier updates, and a backup made by hand.
	for _, name := range []string{"2000-01-01-000000", "2000-01-02-000000", "2000-01-03-000000", "2000-01-04-000000"} {
		os.WriteFile(filepath.Join(dir, "test-before-update-"+name+".db"), nil, 0o600)
	}
	mine := filepath.Join(dir, "test-mine.db")
	os.WriteFile(mine, nil, 0o600)

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	copied := st.UpdateCopy()
	st.Close()
	if copied == "" {
		t.Fatal("updating the database made no copy")
	}
	if info, err := os.Stat(copied); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the copy's permissions: %v, %v", info, err)
	}
	if v := schemaOf(t, copied); v != SchemaVersion()-1 {
		t.Errorf("the copy is at database version %d, want the one before the update, %d", v, SchemaVersion()-1)
	}
	if v := schemaOf(t, path); v != SchemaVersion() {
		t.Errorf("the database is at version %d after updating, want %d", v, SchemaVersion())
	}

	// Only the newest three copies are kept, and the backup made by hand stays.
	want := []string{filepath.Join(dir, "test-before-update-2000-01-03-000000.db"),
		filepath.Join(dir, "test-before-update-2000-01-04-000000.db"), copied}
	if got := listUpdateCopies(t, path); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("copies kept: %v, want %v", got, want)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Errorf("the backup made by hand: %v", err)
	}

	// Opening it again, with nothing to update, makes no copy.
	st, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.UpdateCopy() != "" || len(listUpdateCopies(t, path)) != 3 {
		t.Errorf("opening a current database made a copy: %q", st.UpdateCopy())
	}
}

func TestNewerDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")

	// A new database gets no copy.
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if st.UpdateCopy() != "" || len(listUpdateCopies(t, path)) != 0 {
		t.Errorf("a new database was copied: %q", st.UpdateCopy())
	}
	// A newer Paperwait updates it.
	if _, err := st.db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatal(err)
	}
	st.Close()

	if _, err := Open(ctx, path); err == nil || !strings.Contains(err.Error(), "newer Paperwait (database version 999;") {
		t.Errorf("opening a newer database: %v", err)
	}
	if v := schemaOf(t, path); v != 999 {
		t.Errorf("the newer database's version became %d", v)
	}
	if copies := listUpdateCopies(t, path); len(copies) != 0 {
		t.Errorf("the newer database was copied: %v", copies)
	}
}

func TestNoUpdateWithoutCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	migrateTo(t, db, SchemaVersion()-1)

	// The copy goes beside a database in a folder that isn't there, so it fails.
	_, err = migrate(context.Background(), db, filepath.Join(t.TempDir(), "gone", "test.db"), time.Now())
	if err == nil || !strings.Contains(err.Error(), "copy the database before updating it") {
		t.Errorf("updating without a copy: %v", err)
	}
	if v := schemaOf(t, path); v != SchemaVersion()-1 {
		t.Errorf("the database was updated to version %d without a copy", v)
	}
}
