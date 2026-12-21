package recall

import (
	"path/filepath"
	"testing"

	"github.com/devark28/xhaos/app/sqlitedb"
)

// A recall.db from an older layout (here: chunks without kind and tool) is
// dropped and made again, since CREATE TABLE IF NOT EXISTS would keep it.
func TestOldLayoutIsRebuilt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recall.db")
	db, err := sqlitedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE chunks (id INTEGER PRIMARY KEY, workspace_id TEXT, agent_id INTEGER, seq INTEGER, part INTEGER, role TEXT, at TEXT, text TEXT)`,
		`INSERT INTO chunks VALUES (1, 'w', 1, 1, 0, 'user', '', 'old')`,
		`PRAGMA user_version = 2`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s, err := OpenStore(path, "m")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM chunks WHERE kind = '' AND tool = ''`).Scan(&n); err != nil {
		t.Fatalf("new columns missing: %v", err)
	}
	if n != 0 {
		t.Fatalf("old rows kept: %d", n)
	}
	var v int
	s.db.QueryRow(`PRAGMA user_version`).Scan(&v)
	if v != schemaVersion {
		t.Fatalf("user_version %d, want %d", v, schemaVersion)
	}
	s.Close()
	// Opening again keeps what is there.
	s2, err := OpenStore(path, "m")
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
}
