// Package config loads the schedule and roster from JSON.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"
)

type Config struct {
	Schedule Schedule `json:"schedule"`
	Groups   []Group  `json:"groups"`
	Admin    Person   `json:"admin"`
}

type Schedule struct {
	PlanningWeeks int            `json:"planning_weeks"`
	Days          map[string]Day `json:"days"`
}

type Day struct {
	Notification           string `json:"notification"`
	AttendanceNotification string `json:"attendance_notification"`
	Start                  string `json:"start"`
	Lock                   string `json:"lock"`
	End                    string `json:"end"`
}

type Group struct {
	ID      int      `json:"id"`
	Members []Member `json:"members"`
}

type Person struct {
	UserID           int64  `json:"user_id"`
	FullName         string `json:"full_name"`
	TelegramUsername string `json:"telegram_username"`
	TelegramID       int64  `json:"telegram_id,omitempty"`
}

type Member struct {
	Person
	Role string `json:"role"`
}

// Load reads a JSON file and returns its configuration only if it is valid.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) validate() error {
	if c.Schedule.PlanningWeeks < 1 {
		return fmt.Errorf("schedule.planning_weeks must be positive")
	}
	if len(c.Schedule.Days) == 0 {
		return fmt.Errorf("schedule.days must contain at least one weekday")
	}
	for name, d := range c.Schedule.Days {
		switch name {
		case "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday":
		default:
			return fmt.Errorf("schedule.days: unknown weekday %q", name)
		}
		prev := ""
		for _, event := range []struct{ field, value string }{
			{"notification", d.Notification}, {"attendance_notification", d.AttendanceNotification},
			{"start", d.Start}, {"lock", d.Lock}, {"end", d.End},
		} {
			if _, err := time.Parse("15:04", event.value); err != nil || len(event.value) != 5 {
				return fmt.Errorf("schedule.days.%s.%s must be a time in HH:MM format", name, event.field)
			}
			if event.value <= prev {
				return fmt.Errorf("schedule.days.%s.%s must be later than %s", name, event.field, prev)
			}
			prev = event.value
		}
	}
	if len(c.Groups) != 3 {
		return fmt.Errorf("groups must contain exactly three groups")
	}
	userIDs := make(map[int64]string)
	usernames := make(map[string]string)
	telegramIDs := make(map[int64]string)
	checkPerson := func(p Person, field string) error {
		if p.UserID <= 0 {
			return fmt.Errorf("%s.user_id must be a positive integer", field)
		}
		if other, ok := userIDs[p.UserID]; ok {
			return fmt.Errorf("%s.user_id duplicates %s.user_id", field, other)
		}
		userIDs[p.UserID] = field
		if p.TelegramID < 0 {
			return fmt.Errorf("%s.telegram_id must be positive when supplied", field)
		}
		if p.TelegramID != 0 {
			if other, ok := telegramIDs[p.TelegramID]; ok {
				return fmt.Errorf("%s.telegram_id duplicates %s.telegram_id", field, other)
			}
			telegramIDs[p.TelegramID] = field
		}
		if strings.TrimSpace(p.FullName) == "" {
			return fmt.Errorf("%s.full_name must not be blank", field)
		}
		u := strings.ToLower(p.TelegramUsername)
		if u == "" || strings.Contains(u, "@") || strings.IndexFunc(u, unicode.IsSpace) >= 0 {
			return fmt.Errorf("%s.telegram_username must be nonempty and contain neither @ nor whitespace", field)
		}
		if other, ok := usernames[u]; ok {
			return fmt.Errorf("%s.telegram_username duplicates %s.telegram_username", field, other)
		}
		usernames[u] = field
		return nil
	}
	if err := checkPerson(c.Admin, "admin"); err != nil {
		return err
	}
	var ids [4]bool
	for i, g := range c.Groups {
		if g.ID < 1 || g.ID > 3 || ids[g.ID] {
			return fmt.Errorf("groups[%d].id must be unique and between 1 and 3", i)
		}
		ids[g.ID] = true
		commanders := 0
		for j, m := range g.Members {
			field := fmt.Sprintf("groups[%d].members[%d]", i, j)
			if err := checkPerson(m.Person, field); err != nil {
				return err
			}
			switch m.Role {
			case "commander":
				commanders++
			case "member":
			default:
				return fmt.Errorf("%s.role must be commander or member", field)
			}
		}
		if commanders != 1 || len(g.Members) < 2 {
			return fmt.Errorf("groups[%d].members must include exactly one commander and at least one member", i)
		}
	}
	return nil
}
