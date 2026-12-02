package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"dutybot/internal/config"
	"dutybot/internal/core"
	"dutybot/internal/storage"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runCommand(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	return runCommand(context.Background(), args)
}

func runCommand(ctx context.Context, args []string) error {
	if len(args) == 0 || (args[0] != "init" && args[0] != "run") {
		return fmt.Errorf("usage: duty-bot {init|run} [-config path] [-db path]")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	cfg := flags.String("config", filepath.Join(filepath.Dir(exe), "config.json"), "roster and calendar JSON")
	dbPath := flags.String("db", os.Getenv("DB_PATH"), "SQLite path (default: DB_PATH)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	c, err := config.Load(*cfg)
	if err != nil {
		return err
	}
	var settings runtimeSettings
	if args[0] == "run" {
		settings, err = loadRuntime(c)
		if err != nil {
			return err
		}
	}
	path := settings.databasePath(*dbPath)
	if path == "" {
		return fmt.Errorf("provide a database path via -db or DB_PATH")
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := storage.SyncRoster(ctx, db, configRoster(c)); err != nil {
		return fmt.Errorf("synchronize roster: %w", err)
	}
	if args[0] == "run" {
		return settings.start(ctx, c.Schedule, storage.NewLessonRepository(db))
	}
	return nil
}

func configRoster(c *config.Config) core.Roster {
	var roster core.Roster
	add := func(p config.Person, role string, group int64) {
		roster.People = append(roster.People, core.RosterPerson{
			ID: p.UserID, Name: p.FullName, Username: p.TelegramUsername, Role: role, GroupID: group,
		})
	}
	for _, group := range c.Groups {
		id := int64(group.ID)
		roster.Groups = append(roster.Groups, id)
		for _, member := range group.Members {
			add(member.Person, member.Role, id)
		}
	}
	add(c.Admin, "admin", 0)
	return roster
}
