package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"dutybot/internal/config"
	"dutybot/internal/storage"
)

func TestRuntimeSettingsRequireTelegramIDs(t *testing.T) {
	t.Setenv("DUTY_BOT_MODE", "production")
	t.Setenv("TEST_TELEGRAM_CHAT_ID", "-100999")
	t.Setenv("TEST_TELEGRAM_MESSAGE_THREAD_ID", "999")
	t.Setenv("TELEGRAM_MESSAGE_THREAD_ID", "42")
	c, err := config.Load("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TELEGRAM_BOT_TOKEN", "123:fake-token")
	t.Setenv("TELEGRAM_CHAT_ID", "-100123")
	t.Setenv("TIMEZONE", "Europe/Moscow")
	t.Setenv("LOG_LEVEL", "info")
	if _, err := loadRuntime(c); err == nil {
		t.Fatal("runtime accepted missing Telegram IDs")
	}
	for i := range c.Groups {
		for j := range c.Groups[i].Members {
			p := &c.Groups[i].Members[j].Person
			p.TelegramID = p.UserID + 10000
		}
	}
	c.Admin.TelegramID = c.Admin.UserID + 10000
	s, err := loadRuntime(c)
	if err != nil {
		t.Fatal(err)
	}
	if u := s.users[c.Admin.TelegramID]; u.ID != c.Admin.UserID || u.Role != "admin" {
		t.Fatalf("unexpected admin mapping: %+v", u)
	}
	if s.chatID != -100123 || s.threadID != 42 {
		t.Fatal("production did not use the production destination")
	}
}

func TestRuntimeTestModeIsolatedIdentity(t *testing.T) {
	c, err := config.Load("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	c.Groups[0].Members[0].TelegramID = 99999
	t.Setenv("DUTY_BOT_MODE", "test")
	t.Setenv("TELEGRAM_BOT_TOKEN", "123:fake-token")
	t.Setenv("TELEGRAM_CHAT_ID", "-100123")
	t.Setenv("LOG_LEVEL", "info")
	t.Setenv("TIMEZONE", "UTC")
	t.Setenv("TEST_TELEGRAM_ID", "54321")
	t.Setenv("TEST_TELEGRAM_CHAT_ID", "")
	t.Setenv("TEST_TELEGRAM_MESSAGE_THREAD_ID", "")
	for _, tc := range []struct{ id, role string }{{"102", "member"}, {"101", "commander"}, {"107", "admin"}} {
		t.Setenv("TEST_AS_USER_ID", tc.id)
		s, err := loadRuntime(c)
		if err != nil {
			t.Fatal(err)
		}
		if !s.testMode || s.chatID != 54321 || len(s.users) != 1 || s.users[54321].Role != tc.role || len(s.roster) != 7 {
			t.Fatalf("incorrect test mode mapping for %s", tc.role)
		}
		if path := s.databasePath("production.db"); path != ":memory:" {
			t.Fatalf("test mode selected unexpected path %q", path)
		}
	}
	t.Setenv("TEST_TELEGRAM_CHAT_ID", "-100999")
	t.Setenv("TEST_TELEGRAM_MESSAGE_THREAD_ID", "42")
	s, err := loadRuntime(c)
	if err != nil || s.chatID != -100999 || s.threadID != 42 || len(s.users) != 1 || s.users[54321].Role != "admin" {
		t.Fatalf("test group changed the authorized account or destination: %v", err)
	}
	for _, invalid := range []string{"0", "12345", "@testgroup"} {
		t.Setenv("TEST_TELEGRAM_CHAT_ID", invalid)
		if _, err := loadRuntime(c); err == nil {
			t.Fatalf("accepted invalid test chat %q", invalid)
		}
	}
	t.Setenv("TEST_TELEGRAM_CHAT_ID", "")
	if _, err := loadRuntime(c); err == nil {
		t.Fatal("accepted a topic without a test group")
	}
	t.Setenv("TEST_TELEGRAM_MESSAGE_THREAD_ID", "")
	t.Setenv("TEST_AS_USER_ID", "999")
	if _, err := loadRuntime(c); err == nil {
		t.Fatal("accepted unknown test identity")
	}
	t.Setenv("TEST_AS_USER_ID", "107")
	t.Setenv("TEST_TELEGRAM_ID", "")
	if _, err := loadRuntime(c); err == nil {
		t.Fatal("accepted missing test Telegram ID")
	}
	t.Setenv("DUTY_BOT_MODE", "typo")
	if _, err := loadRuntime(c); err == nil {
		t.Fatal("accepted unknown mode")
	}
}

func TestRuntimeMemoryDatabaseResets(t *testing.T) {
	ctx := context.Background()
	path := (runtimeSettings{testMode: true}).databasePath("production.db")
	first, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := first.ExecContext(ctx, "INSERT INTO groups(id) VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	second, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var count int
	if err := second.QueryRowContext(ctx, "SELECT count(*) FROM groups").Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected isolated empty database: rows=%d err=%v", count, err)
	}
}

func TestRunWorkersCancelsPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	failure := errors.New("worker failed")
	stopped := make(chan struct{})
	err := runWorkers(ctx, func(context.Context) error { return failure }, func(ctx context.Context) error {
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	})
	if !errors.Is(err, failure) || ctx.Err() != nil {
		t.Fatalf("workers did not stop on peer failure: %v", err)
	}
	<-stopped
}
