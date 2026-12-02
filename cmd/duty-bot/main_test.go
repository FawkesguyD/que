package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInit(t *testing.T) {
	db := filepath.Join(t.TempDir(), "init.db")
	t.Setenv("DB_PATH", db)
	if err := run([]string{"init", "-config", db + ".missing"}); err == nil {
		t.Fatal("accepted missing config")
	}
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no database after validation failure, got %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := run([]string{"init", "-config", "../../config.example.json"}); err != nil {
			t.Fatal(err)
		}
	}
	if s, err := os.Stat(db); err != nil || s.Size() == 0 {
		t.Fatalf("expected initialized database, got %v, %v", s, err)
	}
}
