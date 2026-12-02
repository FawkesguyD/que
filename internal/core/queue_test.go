package core

import (
	"reflect"
	"testing"
)

func sampleQueues() QueueState {
	return QueueState{{1, []int64{11}}, {2, []int64{21, 22, 23}}, {3, []int64{31}}}
}

func TestSkippedGroupAndMembersKeepPriority(t *testing.T) {
	q := sampleQueues()
	got := SelectDuty(q, Attendance{11: "confirmed_absent", 21: "absent", 22: "forced_present"})
	if got == nil || *got != (Duty{2, 22}) {
		t.Fatalf("selected %v, want group 2 member 22", got)
	}
	next := AdvanceQueue(q, *got)
	want := QueueState{{1, []int64{11}}, {3, []int64{31}}, {2, []int64{21, 23, 22}}}
	if !reflect.DeepEqual(next, want) {
		t.Fatalf("advanced to %v, want %v", next, want)
	}
	next[0].Members[0] = 99
	if !reflect.DeepEqual(q, sampleQueues()) {
		t.Fatalf("input queues changed: %v", q)
	}
}

func TestForecast(t *testing.T) {
	q := sampleQueues()
	lessons := []ForecastLesson{
		{Status: "completed", Assignment: &Duty{1, 11}},
		{Status: "cancelled", Assignment: &Duty{1, 11}},
		{Status: "scheduled", Attendance: Attendance{11: "absent", 21: "absent", 22: "absent", 23: "absent", 31: "absent"}},
		{Status: "scheduled", Assignment: &Duty{2, 22}},
		{Status: "scheduled", Assignment: &Duty{2, 31}}, // Wrong group.
		{Status: "scheduled", Assignment: &Duty{1, 11}, Attendance: Attendance{11: "absent"}},
		{Status: "locked", Assignment: &Duty{1, 11}},
		{Status: "scheduled"},
		{Status: "scheduled"},
	}
	want := []*Duty{{1, 11}, nil, nil, {2, 22}, {1, 11}, {3, 31}, {1, 11}, {2, 21}, {3, 31}}
	got := Forecast(q, lessons)
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("lesson %d: got %v, want %v", i, got[i], want[i])
		}
		if got[i] != nil && got[i] == lessons[i].Assignment {
			t.Fatalf("lesson %d result aliases input assignment", i)
		}
	}
	if !reflect.DeepEqual(q, sampleQueues()) {
		t.Fatalf("forecast changed input queues: %v", q)
	}
}
