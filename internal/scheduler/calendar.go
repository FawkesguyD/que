// Package scheduler builds local lesson windows and reconciles due events.
package scheduler

import (
	"strings"
	"time"

	"dutybot/internal/config"
	"dutybot/internal/core"
)

type Calendar struct {
	location      *time.Location
	planningWeeks int
	days          [7]config.Day
}

func NewCalendar(schedule config.Schedule, location *time.Location) *Calendar {
	if location == nil {
		location = time.Local
	}
	c := &Calendar{location: location, planningWeeks: schedule.PlanningWeeks}
	for weekday := time.Sunday; weekday <= time.Saturday; weekday++ {
		c.days[weekday] = schedule.Days[strings.ToLower(weekday.String())]
	}
	return c
}

// Windows returns all lessons from Monday of the current local week through
// Sunday of the last configured planning week, including finished lessons.
func (c *Calendar) Windows(now time.Time) []core.LessonWindow {
	date := c.localDate(now)
	monday := date.AddDate(0, 0, -(int(date.Weekday())+6)%7)
	var windows []core.LessonWindow
	for week := 0; week < c.planningWeeks; week++ {
		for day := 0; day < 7; day++ {
			if w, ok := c.window(monday.AddDate(0, 0, day)); ok {
				windows = append(windows, w)
			}
		}
		monday = monday.AddDate(0, 0, 7)
	}
	return windows
}

// Window looks up a local YYYY-MM-DD date, independent of the planning horizon.
func (c *Calendar) Window(date string) (core.LessonWindow, bool) {
	day, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return core.LessonWindow{}, false
	}
	return c.window(day)
}

// CurrentOrNext finds the first configured lesson that has not ended.
func (c *Calendar) CurrentOrNext(now time.Time) (core.LessonWindow, bool) {
	date := c.localDate(now)
	for day := 0; day <= 7; day++ {
		if w, ok := c.window(date.AddDate(0, 0, day)); ok && now.Before(w.End) {
			return w, true
		}
	}
	return core.LessonWindow{}, false
}

// Keep date arithmetic in UTC; a local midnight can be skipped or repeated.
func (c *Calendar) localDate(at time.Time) time.Time {
	year, month, day := at.In(c.location).Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func (c *Calendar) window(date time.Time) (core.LessonWindow, bool) {
	d := c.days[date.Weekday()]
	w := core.LessonWindow{
		Start: c.wallTime(date, d.Start),
		Lock:  c.wallTime(date, d.Lock),
		End:   c.wallTime(date, d.End),
	}
	if w.Start.IsZero() || w.Lock.IsZero() || w.End.IsZero() || !w.Start.Before(w.Lock) || !w.Lock.Before(w.End) {
		return core.LessonWindow{}, false
	}
	return w, true
}

func (c *Calendar) wallTime(date time.Time, clock string) time.Time {
	t, err := time.Parse("15:04", clock)
	if err != nil {
		return time.Time{}
	}
	year, month, day := date.Date()
	// Go picks an offset for ambiguous or nonexistent times. Reject a result
	// on another local date; callers also check the resulting event order.
	at := time.Date(year, month, day, t.Hour(), t.Minute(), 0, 0, c.location)
	if y, m, d := at.Date(); y != year || m != month || d != day {
		return time.Time{}
	}
	return at
}
