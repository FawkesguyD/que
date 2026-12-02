// Package telegram connects the duty bot to the Telegram Bot API.
package telegram

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"dutybot/internal/core"
)

type User struct {
	ID      int64
	Name    string
	Role    string
	GroupID int64
}

type Calendar interface {
	// Windows returns the planning horizon, which can include finished lessons.
	Windows(time.Time) []core.LessonWindow
	Window(string) (core.LessonWindow, bool)
}

type App struct {
	Users           map[int64]User // keyed by Telegram user ID, not User.ID
	Roster          []User         // display roster, independent of the authorization map
	TestMode        bool
	PersonalMorning bool
	Service         *core.Service
	Calendar        Calendar
	ChatID          int64 // notification destination, never an authorization source
	ThreadID        int64 // optional notification topic within ChatID
	Logger          *slog.Logger
}

type Bot struct {
	app    App
	token  string
	client *http.Client
	now    func() time.Time
	wait   func(context.Context, time.Duration) error
}

func New(token string, app App) *Bot {
	app.Users = maps.Clone(app.Users)
	if app.Roster == nil {
		app.Roster = slices.Collect(maps.Values(app.Users))
	} else {
		app.Roster = slices.Clone(app.Roster)
	}
	return &Bot{
		app: app, token: token, now: time.Now, wait: waitContext,
		client: &http.Client{
			Timeout: 40 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (b *Bot) Check(ctx context.Context) error {
	var me struct {
		ID    int64 `json:"id"`
		IsBot bool  `json:"is_bot"`
	}
	if err := b.request(ctx, "getMe", struct{}{}, &me); err != nil {
		return err
	}
	if me.ID <= 0 || !me.IsBot {
		return errors.New("telegram getMe: invalid bot identity")
	}
	return nil
}

// SetPrivateMenu exposes existing commands through Telegram's chat menu button.
func (b *Bot) SetPrivateMenu(ctx context.Context) error {
	type command struct {
		Name        string `json:"command"`
		Description string `json:"description"`
	}
	if err := b.request(ctx, "setMyCommands", struct {
		Scope    map[string]string `json:"scope"`
		Commands []command         `json:"commands"`
	}{
		Scope: map[string]string{"type": "all_private_chats"},
		Commands: []command{
			{"menu", "Главное меню и действия по роли"},
			{"schedule", "Расписание занятий"},
			{"queues", "Очереди дежурств"},
			{"history", "История дежурств"},
		},
	}, nil); err != nil {
		return err
	}
	return b.request(ctx, "setChatMenuButton", map[string]any{
		"menu_button": map[string]string{"type": "commands"},
	}, nil)
}

func (b *Bot) Run(ctx context.Context) error {
	const pollTimeout = 25
	params := struct {
		Offset         int64    `json:"offset"`
		Timeout        int      `json:"timeout"`
		AllowedUpdates []string `json:"allowed_updates"`
	}{Timeout: pollTimeout, AllowedUpdates: []string{"message", "callback_query"}}
	var backoff retryBackoff
	for ctx.Err() == nil {
		var updates []update
		err := b.call(ctx, "getUpdates", params, &updates)
		if err != nil {
			var failure *apiError
			if !errors.As(err, &failure) || !failure.retryable {
				return err
			}
			delay := backoff.next(failure.retryAfter)
			if b.app.Logger != nil {
				b.app.Logger.WarnContext(ctx, "Telegram polling failed; retrying", "error", failure, "delay", delay)
			}
			if err := b.wait(ctx, delay); err != nil {
				return err
			}
			continue
		}
		backoff = 0
		slices.SortFunc(updates, func(a, b update) int {
			switch {
			case a.ID < b.ID:
				return -1
			case a.ID > b.ID:
				return 1
			default:
				return 0
			}
		})
		for _, u := range updates {
			if err := ctx.Err(); err != nil {
				return err
			}
			if u.ID < params.Offset || u.ID < 0 {
				continue
			}
			if err := b.handle(ctx, u); err != nil && b.app.Logger != nil && ctx.Err() == nil {
				// An operation may already have committed; do not replay it on a reply failure.
				b.app.Logger.WarnContext(ctx, "Telegram update handling failed", "update_id", u.ID)
			}
			params.Offset = u.ID + 1
		}
	}
	return ctx.Err()
}
