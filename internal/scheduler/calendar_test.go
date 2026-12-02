package scheduler

import (
	"testing"
	"time"
	_ "time/tzdata"

	"dutybot/internal/config"
)

func TestCalendarLocalPlanningHorizon(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	day := config.Day{Start: "09:00", Lock: "09:30", End: "10:00"}
	c := NewCalendar(config.Schedule{
		PlanningWeeks: 2,
		Days:          map[string]config.Day{"monday": day, "sunday": day},
	}, loc)
	// Monday in UTC is still Sunday locally, on the week of the DST change.
	now := time.Date(2025, time.March, 10, 6, 30, 0, 0, time.UTC)
	win := c.Windows(now)
	want := []struct {
		date    string
		utcHour int
	}{
		{"2025-03-03", 17},
		{"2025-03-09", 16},
		{"2025-03-10", 16},
		{"2025-03-16", 16},
	}
	if len(win) != len(want) {
		t.Fatalf("Windows(%v) = %v, want %d windows", now, win, len(want))
	}
	for i, w := range win {
		date, err := time.Parse(time.DateOnly, want[i].date)
		if err != nil {
			t.Fatal(err)
		}
		start := date.Add(time.Duration(want[i].utcHour) * time.Hour)
		if !w.Start.Equal(start) || !w.Lock.Equal(start.Add(30*time.Minute)) || !w.End.Equal(start.Add(time.Hour)) {
			t.Errorf("window %d = %+v, want start/lock/end at %v, +30m, +1h", i, w, start)
		}
		if got := w.Start.Format("2006-01-02 15:04"); got != want[i].date+" 09:00" {
			t.Errorf("window %d local start = %q, want %s 09:00", i, got, want[i].date)
		}
	}
	if w, ok := c.CurrentOrNext(win[1].End.Add(-time.Nanosecond)); !ok || !w.Start.Equal(win[1].Start) {
		t.Errorf("CurrentOrNext just before Sunday end = %+v, %t; want Sunday", w, ok)
	}
	if w, ok := c.CurrentOrNext(win[1].End); !ok || !w.Start.Equal(win[2].Start) {
		t.Errorf("CurrentOrNext at Sunday end = %+v, %t; want Monday", w, ok)
	}
	if w, ok := c.Window("2025-03-17"); !ok || w.Start.Format(time.DateOnly) != "2025-03-17" {
		t.Errorf("Window outside horizon = %+v, %t; want March 17", w, ok)
	}
}
