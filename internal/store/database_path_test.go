package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSQLiteOpensLiteralDatabasePath(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "state"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fragment#suffix.db", "state%2Falternate.db"} {
		path := filepath.Join(root, name)
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		_, task, err := db.AdmitProjectTask("lab", name, "TEST")
		if err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("database was not created at the literal path: %v", err)
		}
		read, err := OpenReadOnly(path)
		if err != nil {
			t.Fatal(err)
		}
		status, err := read.StatusForProject(task.ID, "lab")
		read.Close()
		if err != nil || status["objective"] != name {
			t.Fatalf("read-only open resolved a different database: %v, %v", status, err)
		}
	}
	for _, wrong := range []string{"fragment", "state/alternate.db"} {
		if _, err := os.Stat(filepath.Join(root, wrong)); !os.IsNotExist(err) {
			t.Fatalf("unexpected database at alternate path %q: %v", wrong, err)
		}
	}
}
