package download

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Store keeps the download history (active and finished tasks) on disk.
// Save gets the whole current set each time; a store that can, writes only
// what changed since its last Save or Load.
type Store interface {
	Load() ([]PersistTask, error)
	Save(items []PersistTask) error
	Close() error
}

// openStore picks the store for path: a JSON file for *.json (tests, the
// download-center demo, and the history of earlier versions), SQLite otherwise.
func openStore(path string, readOnly bool) Store {
	if strings.EqualFold(filepath.Ext(path), ".json") {
		return &jsonStore{path: path}
	}
	return newSQLiteStore(path, readOnly)
}

// jsonStore is the whole history as one JSON array, replaced in one rename.
type jsonStore struct{ path string }

func (s *jsonStore) Load() ([]PersistTask, error) { return readJSONHistory(s.path) }

func (s *jsonStore) Save(items []PersistTask) error {
	b, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, b)
}

func (s *jsonStore) Close() error { return nil }

func readJSONHistory(path string) ([]PersistTask, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var items []PersistTask
	if err := json.Unmarshal(b, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}
