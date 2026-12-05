package download

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func persistItems(n int) []PersistTask {
	base := time.Date(2026, 10, 28, 12, 0, 0, 0, time.Local)
	items := make([]PersistTask, n)
	for i := range items {
		items[i] = PersistTask{
			ID: fmt.Sprintf("dl-%d", i), Name: fmt.Sprintf("folder/f%04d.mp3", i),
			Dest: fmt.Sprintf("/dl/folder/f%04d.mp3", i), FID: fmt.Sprintf("fid%d", i),
			Total: 4 << 20, Done: 4 << 20, Status: StatusDone,
			CreatedAt: base.Add(time.Duration(i) * time.Second), EndedAt: base.Add(time.Hour),
		}
	}
	return items
}

func TestSQLiteStoreRoundTripAndDiff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downloads.db")
	s := newSQLiteStore(path, false)
	items := persistItems(3000)
	if err := s.Save(items); err != nil {
		t.Fatal(err)
	}
	// One task finishes in a 3000-file folder: one row, not 3000.
	s.writes = 0
	items[1500].Status, items[1500].Error = StatusError, "boom"
	if err := s.Save(items); err != nil {
		t.Fatal(err)
	}
	if s.writes != 1 {
		t.Errorf("one changed task wrote %d rows", s.writes)
	}
	s.writes = 0
	if err := s.Save(items[:2999]); err != nil {
		t.Fatal(err)
	}
	if s.writes != 1 {
		t.Errorf("one removed task wrote %d rows", s.writes)
	}
	s.Close()

	got, err := newSQLiteStore(path, true).Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2999 || got[1500].Error != "boom" || !got[0].CreatedAt.Equal(items[0].CreatedAt) {
		t.Fatalf("reloaded %d tasks, [1500]=%+v", len(got), got[1500])
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("database mode %v, want 0600", fi.Mode().Perm())
	}
}

// The downloads.json of an earlier version is imported once and kept aside.
func TestSQLiteStoreMigratesJSON(t *testing.T) {
	dir := t.TempDir()
	b, _ := json.Marshal(persistItems(3))
	if err := os.WriteFile(filepath.Join(dir, "downloads.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	// A viewer reads the old file without creating the database.
	if got, _ := newSQLiteStore(filepath.Join(dir, "downloads.db"), true).Load(); len(got) != 3 {
		t.Fatalf("viewer before migration read %d tasks", len(got))
	}
	if _, err := os.Stat(filepath.Join(dir, "downloads.db")); !os.IsNotExist(err) {
		t.Fatal("a viewer created the database")
	}

	s := newSQLiteStore(filepath.Join(dir, "downloads.db"), false)
	got, err := s.Load()
	if err != nil || len(got) != 3 {
		t.Fatalf("migrated %d tasks: %v", len(got), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "downloads.json.migrated")); err != nil {
		t.Error("old history not kept as downloads.json.migrated")
	}
	// Emptied later, it stays empty: no second import.
	if err := s.Save(nil); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "downloads.json"), b, 0o600)
	s.Close()
	if got, _ := newSQLiteStore(filepath.Join(dir, "downloads.db"), false).Load(); len(got) != 0 {
		t.Errorf("imported again: %d tasks", len(got))
	}
}

// A damaged history is set aside, never silently replaced.
func TestSQLiteStoreSetsAsideDamage(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "downloads.db")
	if err := os.WriteFile(db, []byte("this is not a database, someone edited it"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newSQLiteStore(db, false)
	s.logf = func(string, ...any) {}
	if got, err := s.Load(); err != nil || len(got) != 0 {
		t.Fatalf("Load = %d, %v", len(got), err)
	}
	if err := s.Save(persistItems(2)); err != nil {
		t.Fatalf("fresh database not usable: %v", err)
	}
	matches, _ := filepath.Glob(db + ".corrupt-*")
	if len(matches) == 0 {
		t.Error("damaged database not kept")
	}

	dir2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir2, "downloads.json"), []byte(`[{"id": "x", `), 0o600)
	s2 := newSQLiteStore(filepath.Join(dir2, "downloads.db"), false)
	s2.logf = func(string, ...any) {}
	if got, err := s2.Load(); err != nil || len(got) != 0 {
		t.Fatalf("broken json: %d, %v", len(got), err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "downloads.json.corrupt")); err != nil {
		t.Error("broken downloads.json not kept")
	}
}

type countingStore struct{ saves, items int }

func (c *countingStore) Load() ([]PersistTask, error) { return nil, nil }
func (c *countingStore) Save(items []PersistTask) error {
	c.saves++
	c.items = len(items)
	return nil
}
func (c *countingStore) Close() error { return nil }

// A burst of changes — a folder queueing thousands of files — is one save.
func TestSavesCoalesce(t *testing.T) {
	old := saveDelay
	saveDelay = 50 * time.Millisecond
	defer func() { saveDelay = old }()
	m := NewManager(nil, t.TempDir())
	cs := &countingStore{}
	m.store = cs
	for i := 0; i < 3000; i++ {
		m.mu.Lock()
		m.tasks = append(m.tasks, &Task{ID: fmt.Sprint(i), Name: "f", Dest: "/d/f" + fmt.Sprint(i), Status: StatusQueued})
		_ = m.saveLocked()
		m.mu.Unlock()
	}
	m.WaitSaves()
	if cs.saves > 3 || cs.items != 3000 {
		t.Errorf("3000 changes made %d saves (last had %d tasks)", cs.saves, cs.items)
	}
	if !strings.HasSuffix(defaultStatePath(), "downloads.db") {
		t.Errorf("default history %s", defaultStatePath())
	}
}
