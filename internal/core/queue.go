package core

import "slices"

// QueueState is in priority order. Each group occurs once and contains only
// member-role user IDs, also in priority order.
type QueueState []GroupQueue

type GroupQueue struct {
	GroupID int64
	Members []int64
}

type Duty struct {
	GroupID int64
	UserID  int64
}

// Attendance is scoped to one lesson. A missing entry means present.
type Attendance map[int64]string

// SelectDuty returns nil if every group is empty or unavailable.
func SelectDuty(queues QueueState, attendance Attendance) *Duty {
	return selectDuty(queues, attendance, nil)
}

func selectDuty(queues QueueState, attendance Attendance, manual *Duty) *Duty {
	var first *Duty
	for _, group := range queues {
		for _, user := range group.Members {
			if status, ok := attendance[user]; ok && status != "present" && status != "forced_present" {
				continue
			}
			duty := Duty{GroupID: group.GroupID, UserID: user}
			if manual == nil || duty == *manual {
				return &duty
			}
			if first == nil {
				first = &duty
			}
		}
	}
	return first
}

func (queues QueueState) clone() QueueState {
	next := slices.Clone(queues)
	for i := range next {
		next[i].Members = slices.Clone(queues[i].Members)
	}
	return next
}

// AdvanceQueue returns an independent snapshot after the given duty was
// performed. A duty not belonging to the specified group consumes no turn.
func AdvanceQueue(queues QueueState, duty Duty) QueueState {
	next := queues.clone()
	next.advance(duty)
	return next
}

// advance operates only on a private snapshot.
func (queues QueueState) advance(duty Duty) {
	queues.moveDuty(duty, false)
}

func (queues QueueState) advanceGroupDuty(duty Duty) {
	queues.moveDuty(duty, true)
}

func (queues QueueState) moveDuty(duty Duty, moveGroupWithoutMember bool) {
	for i, group := range queues {
		if group.GroupID != duty.GroupID {
			continue
		}
		j := slices.Index(group.Members, duty.UserID)
		if j >= 0 {
			copy(group.Members[j:], group.Members[j+1:])
			group.Members[len(group.Members)-1] = duty.UserID
		}
		if j >= 0 || moveGroupWithoutMember {
			copy(queues[i:], queues[i+1:])
			queues[len(queues)-1] = group
		}
		return
	}
}

func selectDutyForMember(q QueueState, user int64) bool {
	for _, group := range q {
		if slices.Contains(group.Members, user) {
			return true
		}
	}
	return false
}

type ForecastLesson struct {
	Status     string
	Attendance Attendance
	// Assignment is the manual override for an open lesson, or the recorded
	// duty (possibly nil) for a locked or completed lesson.
	Assignment *Duty
}

// Forecast returns one assignment per lesson, in the supplied chronological
// order. The starting queues must already reflect all completed duties.
func Forecast(queues QueueState, lessons []ForecastLesson) []*Duty {
	next := queues.clone()
	duties := make([]*Duty, len(lessons))
	for i, lesson := range lessons {
		switch lesson.Status {
		case "cancelled":
			continue
		case "completed", "locked":
			if lesson.Assignment == nil {
				continue
			}
			recorded := *lesson.Assignment
			duties[i] = &recorded
		default:
			duties[i] = selectDuty(next, lesson.Attendance, lesson.Assignment)
		}
		if duties[i] != nil && lesson.Status != "completed" {
			next.moveDuty(*duties[i], lesson.Status == "locked")
		}
	}
	return duties
}
