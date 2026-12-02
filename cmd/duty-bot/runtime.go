package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"dutybot/internal/config"
	"dutybot/internal/core"
	"dutybot/internal/scheduler"
	"dutybot/internal/storage"
	"dutybot/internal/telegram"
)

type runtimeSettings struct {
	personalMorning bool
	testMode        bool
	token           string
	chatID          int64
	threadID        int64
	loc             *time.Location
	logger          *slog.Logger
	users           map[int64]telegram.User
	roster          []telegram.User
}

var tokenPattern = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)

func loadRuntime(c *config.Config) (runtimeSettings, error) {
	s := runtimeSettings{token: os.Getenv("TELEGRAM_BOT_TOKEN"), users: make(map[int64]telegram.User)}
	switch os.Getenv("DUTY_BOT_MODE") {
	case "", "production":
	case "test":
		s.testMode = true
	default:
		return s, errors.New("DUTY_BOT_MODE must be production or test")
	}
	if !tokenPattern.MatchString(s.token) {
		return s, errors.New("set a valid TELEGRAM_BOT_TOKEN")
	}
	switch os.Getenv("TELEGRAM_PERSONAL_MORNING") {
	case "", "false":
	case "true":
		s.personalMorning = true
	default:
		return s, errors.New("TELEGRAM_PERSONAL_MORNING must be true or false")
	}
	var err error
	var testAs, testAccount int64
	threadKey := "TELEGRAM_MESSAGE_THREAD_ID"
	if s.testMode {
		threadKey = "TEST_TELEGRAM_MESSAGE_THREAD_ID"
		testAccount, err = strconv.ParseInt(os.Getenv("TEST_TELEGRAM_ID"), 10, 64)
		if err != nil || testAccount <= 0 {
			return s, errors.New("set TEST_TELEGRAM_ID to the positive numeric ID of the test account")
		}
		s.chatID = testAccount
		if group := os.Getenv("TEST_TELEGRAM_CHAT_ID"); group != "" {
			s.chatID, err = strconv.ParseInt(group, 10, 64)
			if err != nil || s.chatID >= 0 {
				return s, errors.New("set TEST_TELEGRAM_CHAT_ID to the negative numeric ID of the test group or leave it empty")
			}
		}
		testAs, err = strconv.ParseInt(os.Getenv("TEST_AS_USER_ID"), 10, 64)
		if err != nil || testAs <= 0 {
			return s, errors.New("set TEST_AS_USER_ID to a user_id from config.json")
		}
	} else {
		s.chatID, err = strconv.ParseInt(os.Getenv("TELEGRAM_CHAT_ID"), 10, 64)
		if err != nil || s.chatID >= 0 {
			return s, errors.New("set TELEGRAM_CHAT_ID to the numeric group chat ID (negative)")
		}
	}
	if value := os.Getenv(threadKey); value != "" {
		s.threadID, err = strconv.ParseInt(value, 10, 64)
		if err != nil || s.threadID <= 0 {
			return s, fmt.Errorf("%s must be a positive numeric topic ID or empty", threadKey)
		}
		if s.chatID >= 0 {
			return s, fmt.Errorf("%s requires a group chat ID", threadKey)
		}
	}
	zone := os.Getenv("TIMEZONE")
	if zone == "" {
		zone = "Europe/Moscow"
	}
	s.loc, err = time.LoadLocation(zone)
	if err != nil {
		return s, errors.New("TIMEZONE must be a valid time zone")
	}
	var level slog.Level
	if v := os.Getenv("LOG_LEVEL"); v != "" {
		if err := level.UnmarshalText([]byte(strings.ToUpper(v))); err != nil {
			return s, errors.New("LOG_LEVEL must be a valid log level")
		}
	}
	s.logger = slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	add := func(p config.Person, role string, group int64) error {
		u := telegram.User{ID: p.UserID, Name: p.FullName, Role: role, GroupID: group}
		s.roster = append(s.roster, u)
		if s.testMode {
			if p.UserID == testAs {
				s.users[testAccount] = u
			}
			return nil
		}
		if p.TelegramID <= 0 {
			return fmt.Errorf("run requires telegram_id for user_id %d", p.UserID)
		}
		s.users[p.TelegramID] = u
		return nil
	}
	for _, g := range c.Groups {
		for _, m := range g.Members {
			if err := add(m.Person, m.Role, int64(g.ID)); err != nil {
				return s, err
			}
		}
	}
	if err := add(c.Admin, "admin", 0); err != nil {
		return s, err
	}
	if s.testMode && len(s.users) != 1 {
		return s, fmt.Errorf("TEST_AS_USER_ID %d is not in config.json", testAs)
	}
	return s, nil
}

func (s runtimeSettings) databasePath(path string) string {
	if s.testMode {
		return ":memory:"
	}
	return path
}

func (s runtimeSettings) start(ctx context.Context, schedule config.Schedule, repo *storage.LessonRepository) error {
	service := core.NewService(repo, nil)
	calendar := scheduler.NewCalendar(schedule, s.loc)
	bot := telegram.New(s.token, telegram.App{Users: s.users, Roster: s.roster, TestMode: s.testMode, PersonalMorning: s.personalMorning, Service: service, Calendar: calendar, ChatID: s.chatID, ThreadID: s.threadID, Logger: s.logger})
	plan := scheduler.New(calendar, service, repo, bot.Notify, s.logger)
	if err := plan.Recover(ctx); err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}
		return fmt.Errorf("recover scheduler: %w", err)
	}
	s.logger.Info("starting duty bot", "timezone", s.loc.String(), "test_mode", s.testMode)
	return runWorkers(ctx, plan.Run, func(ctx context.Context) error {
		menuCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := bot.SetPrivateMenu(menuCtx)
		cancel()
		if err != nil && ctx.Err() == nil {
			s.logger.Warn("could not register Telegram menu", "error", err)
		}
		return bot.Run(ctx)
	})
}

func runWorkers(parent context.Context, schedule, telegramLoop func(context.Context) error) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	errs := make(chan error, 2)
	go func() { errs <- schedule(ctx) }()
	go func() { errs <- telegramLoop(ctx) }()
	first := <-errs
	cancel()
	second := <-errs
	for _, err := range []error{first, second} {
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	return nil
}
