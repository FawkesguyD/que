package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const example = "../../config.example.json"

func writeConfig(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadPreservesOrder(t *testing.T) {
	c, err := Load(example)
	if err != nil {
		t.Fatal(err)
	}
	c.Groups[0], c.Groups[2] = c.Groups[2], c.Groups[0]
	m := c.Groups[0].Members
	m[0], m[1] = m[1], m[0]
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Load(writeConfig(t, data))
	if err != nil || !reflect.DeepEqual(got, c) {
		t.Fatalf("round trip changed config: got %+v, error %v", got, err)
	}
}

func TestInvalidConfig(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"weeks":           func(c *Config) { c.Schedule.PlanningWeeks = 0 },
		"empty days":      func(c *Config) { c.Schedule.Days = nil },
		"unknown day":     func(c *Config) { c.Schedule.Days["holiday"] = c.Schedule.Days["monday"] },
		"group count":     func(c *Config) { c.Groups = c.Groups[:2] },
		"duplicate ID":    func(c *Config) { c.Groups[1].ID = c.Groups[0].ID },
		"out of range ID": func(c *Config) { c.Groups[1].ID = 4 },
		"missing admin":   func(c *Config) { c.Admin = Person{} },
		"missing user ID": func(c *Config) { c.Groups[0].Members[0].UserID = 0 },
		"duplicate user ID": func(c *Config) {
			c.Admin.UserID = c.Groups[0].Members[0].UserID
		},
		"blank name":      func(c *Config) { c.Groups[1].Members[0].FullName = "  " },
		"blank username":  func(c *Config) { c.Admin.TelegramUsername = "" },
		"at sign":         func(c *Config) { c.Groups[0].Members[0].TelegramUsername = "a@b" },
		"admin collision": func(c *Config) { c.Admin.TelegramUsername = "IVANOV" },
		"group collision": func(c *Config) { c.Groups[2].Members[1].TelegramUsername = c.Groups[0].Members[0].TelegramUsername },
		"invalid role":    func(c *Config) { c.Groups[0].Members[0].Role = "admin" },
		"two commanders":  func(c *Config) { c.Groups[0].Members[1].Role = "commander" },
		"no commander":    func(c *Config) { c.Groups[0].Members[0].Role = "member" },
		"no member":       func(c *Config) { c.Groups[0].Members = c.Groups[0].Members[:1] },
	} {
		t.Run(name, func(t *testing.T) {
			c, err := Load(example)
			if err != nil {
				t.Fatal(err)
			}
			change(c)
			data, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := Load(writeConfig(t, data)); err == nil || got != nil {
				t.Fatalf("expected rejection, got %+v, error %v", got, err)
			}
		})
	}
}

func TestInvalidEventTimes(t *testing.T) {
	c, err := Load(example)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"", "8:30", "08:60", "24:00", "08:28", "08:27", "09:00"} {
		d := c.Schedule.Days["monday"]
		d.Start = value
		c.Schedule.Days["monday"] = d
		if err := c.validate(); err == nil {
			t.Errorf("accepted start %q", value)
		}
	}
}

func TestFileErrors(t *testing.T) {
	for _, path := range []string{filepath.Join(t.TempDir(), "missing"), writeConfig(t, []byte("{")), writeConfig(t, []byte(`{} {}`))} {
		if c, err := Load(path); err == nil || c != nil {
			t.Errorf("Load(%q) = %+v, %v", path, c, err)
		}
	}
}
