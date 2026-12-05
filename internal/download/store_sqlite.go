package download

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure Go: release builds have CGO_ENABLED=0
)

const taskColumns = `id, seq, name, dest, fid, total, done, part_size, status, error,
	created_at, ended_at, active_elapsed, auto_paused_by_quit`

// sqliteStore keeps one row per task. Save diffs the set it is given against
// the rows it last wrote or read and, in one transaction, writes only the
// tasks that changed and deletes only the ones that left, so a folder of
// thousands of files costs a row per change, not a rewrite of the history.
// Rows another process added are never in that diff, so they are left alone.
type sqliteStore struct {
	path     string
	readOnly bool
	logf     func(string, ...any)

	mu     sync.Mutex
	db     *sql.DB
	last   map[string]PersistTask
	seq    int64
	writes int // rows written or deleted, for tests
}

func newSQLiteStore(path string, readOnly bool) *sqliteStore {
	return &sqliteStore{path: path, readOnly: readOnly, logf: log.Printf, last: map[string]PersistTask{}}
}

func (s *sqliteStore) openLocked() (*sql.DB, error) {
	if s.db != nil {
		return s.db, nil
	}
	pragmas := "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	dsn := "file:" + s.path + "?" + pragmas
	if s.readOnly {
		dsn = "file:" + s.path + "?mode=ro&_pragma=busy_timeout(5000)"
	} else {
		if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if !s.readOnly {
		if _, err := db.Exec(sqliteSchema); err != nil {
			db.Close()
			return nil, err
		}
		_ = os.Chmod(s.path, 0o600)
	}
	s.db = db
	return db, nil
}

func (s *sqliteStore) setAsideLocked(cause error) {
	if s.db != nil {
		_ = s.db.Close()
		s.db = nil
	}
	setAsideFiles(s.path, cause, s.logf)
}

func (s *sqliteStore) Load() ([]PersistTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readOnly {
		if _, err := os.Stat(s.path); os.IsNotExist(err) {
			return readJSONHistory(sqliteJSONPath(s.path)) // not migrated yet
		}
	}
	items, err := s.loadLocked()
	if unreadable(err) && !s.readOnly {
		s.setAsideLocked(err)
		items, err = s.loadLocked()
	}
	if err != nil {
		return nil, err
	}
	if len(items) == 0 && !s.readOnly {
		return s.migrateJSONLocked()
	}
	return items, nil
}

func (s *sqliteStore) loadLocked() ([]PersistTask, error) {
	db, err := s.openLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT ` + taskColumns + ` FROM tasks ORDER BY seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []PersistTask
	last := map[string]PersistTask{}
	var maxSeq int64
	for rows.Next() {
		var it PersistTask
		var seq, created, ended int64
		var autoQuit int
		if err := rows.Scan(&it.ID, &seq, &it.Name, &it.Dest, &it.FID, &it.Total, &it.Done, &it.PartSize,
			&it.Status, &it.Error, &created, &ended, &it.ActiveElapsed, &autoQuit); err != nil {
			return nil, err
		}
		it.CreatedAt, it.EndedAt, it.AutoPausedByQuit = fromNanos(created), fromNanos(ended), autoQuit != 0
		items = append(items, it)
		last[it.ID] = it
		maxSeq = max(maxSeq, seq)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.last, s.seq = last, maxSeq
	return items, nil
}

// migrateJSONLocked imports the downloads.json of an earlier version into the
// empty database once, then renames it to downloads.json.migrated.
func (s *sqliteStore) migrateJSONLocked() ([]PersistTask, error) {
	db, err := s.openLocked()
	if err != nil {
		return nil, err
	}
	var done string
	if db.QueryRow(`SELECT value FROM meta WHERE key = 'json_migrated'`).Scan(&done) == nil {
		return nil, nil
	}
	src := sqliteJSONPath(s.path)
	items, err := readJSONHistory(src)
	if err != nil {
		// Hand-edited or truncated: keep it for a look, start empty.
		_ = os.Rename(src, src+".corrupt")
		s.logf("download history %s unreadable (%v); kept as %s.corrupt", src, err, src)
		items = nil
	}
	for i := range items {
		if items[i].ID == "" {
			items[i].ID = fmt.Sprintf("dl-import-%d", i+1)
		}
	}
	if err := s.saveLocked(items); err != nil {
		return nil, err
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('json_migrated', ?)`, time.Now().Format(time.RFC3339)); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		_ = os.Rename(src, src+".migrated")
		s.logf("download history: imported %d task(s) from %s", len(items), src)
	}
	return items, nil
}

func (s *sqliteStore) Save(items []PersistTask) error {
	if s.readOnly {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked(items)
}

func (s *sqliteStore) saveLocked(items []PersistTask) error {
	db, err := s.openLocked()
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	upsert, err := tx.Prepare(`INSERT INTO tasks (` + taskColumns + `)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, dest = excluded.dest, fid = excluded.fid,
			total = excluded.total, done = excluded.done, part_size = excluded.part_size,
			status = excluded.status, error = excluded.error, created_at = excluded.created_at,
			ended_at = excluded.ended_at, active_elapsed = excluded.active_elapsed,
			auto_paused_by_quit = excluded.auto_paused_by_quit`)
	if err != nil {
		return err
	}
	defer upsert.Close()

	next := make(map[string]PersistTask, len(items))
	seq := s.seq
	for _, it := range items {
		next[it.ID] = it
		if old, ok := s.last[it.ID]; ok && samePersist(old, it) {
			continue
		}
		seq++ // only used when the row is new; ON CONFLICT keeps the old seq
		autoQuit := 0
		if it.AutoPausedByQuit {
			autoQuit = 1
		}
		if _, err := upsert.Exec(it.ID, seq, it.Name, it.Dest, it.FID, it.Total, it.Done, it.PartSize,
			string(it.Status), it.Error, toNanos(it.CreatedAt), toNanos(it.EndedAt), it.ActiveElapsed, autoQuit); err != nil {
			return err
		}
		s.writes++
	}
	for id := range s.last {
		if _, ok := next[id]; !ok {
			if _, err := tx.Exec(`DELETE FROM tasks WHERE id = ?`, id); err != nil {
				return err
			}
			s.writes++
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.last, s.seq = next, seq
	return nil
}

func (s *sqliteStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS tasks (
	id                  TEXT PRIMARY KEY,
	seq                 INTEGER NOT NULL,
	name                TEXT NOT NULL,
	dest                TEXT NOT NULL,
	fid                 TEXT NOT NULL DEFAULT '',
	total               INTEGER NOT NULL DEFAULT 0,
	done                INTEGER NOT NULL DEFAULT 0,
	part_size           INTEGER NOT NULL DEFAULT 0,
	status              TEXT NOT NULL,
	error               TEXT NOT NULL DEFAULT '',
	created_at          INTEGER NOT NULL DEFAULT 0,
	ended_at            INTEGER NOT NULL DEFAULT 0,
	active_elapsed      INTEGER NOT NULL DEFAULT 0,
	auto_paused_by_quit INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
`

// sqliteJSONPath is where earlier versions kept the history, next to the
// database: the downloads.json imported once into downloads.db.
func sqliteJSONPath(dbPath string) string {
	return strings.TrimSuffix(dbPath, ".db") + ".json"
}

// setAsideFiles renames a damaged database and its WAL files out of the way,
// so a fresh one starts and the old one is still there to look at.
func setAsideFiles(path string, cause error, logf func(string, ...any)) {
	stamp := time.Now().Format("20060102-150405")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Rename(path+suffix, path+".corrupt-"+stamp+suffix)
	}
	logf("download history %s unreadable (%v); kept as %s.corrupt-%s, starting a new one", path, cause, path, stamp)
}

// unreadable reports a file that is not, or no longer, a usable database.
func unreadable(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not a database") || strings.Contains(msg, "malformed") ||
		strings.Contains(msg, "corrupt")
}

func samePersist(a, b PersistTask) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Dest == b.Dest && a.FID == b.FID &&
		a.Total == b.Total && a.Done == b.Done && a.PartSize == b.PartSize &&
		a.Status == b.Status && a.Error == b.Error && a.CreatedAt.Equal(b.CreatedAt) &&
		a.EndedAt.Equal(b.EndedAt) && a.ActiveElapsed == b.ActiveElapsed &&
		a.AutoPausedByQuit == b.AutoPausedByQuit
}

func toNanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNanos(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}
