package core

import "context"

type ScheduleEntry struct {
	Window LessonWindow
	Lesson Lesson
}

// GetSchedule reads one consistent snapshot. The caller supplies consecutive
// calendar windows in chronological order, including any current lesson.
func (s *Service) GetSchedule(ctx context.Context, windows []LessonWindow) ([]ScheduleEntry, error) {
	entries := make([]ScheduleEntry, len(windows))
	for i, w := range windows {
		date, err := w.date()
		if err != nil || (i > 0 && date <= entries[i-1].Lesson.Date) {
			return nil, ErrLessonWindow
		}
		entries[i] = ScheduleEntry{Window: w, Lesson: Lesson{Date: date}}
	}
	err := s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		q, err := tx.Queues(ctx)
		if err != nil {
			return err
		}
		lessons := make([]ForecastLesson, len(entries))
		for i := range entries {
			date := entries[i].Lesson.Date
			l, err := tx.Lesson(ctx, date)
			if err != nil {
				return err
			}
			entries[i].Lesson = l
			lessons[i].Status = l.Status
			switch l.Status {
			case "cancelled":
			case "locked", "completed":
				lessons[i].Assignment = l.Duty
			default:
				if l.AssignmentType == "manual" {
					lessons[i].Assignment = l.Duty
				}
				lessons[i].Attendance, err = tx.Attendance(ctx, date)
				if err != nil {
					return err
				}
			}
		}
		for i, duty := range Forecast(q, lessons) {
			l := &entries[i].Lesson
			switch {
			case duty == nil:
				l.AssignmentType = ""
			case l.Status == "locked" || l.Status == "completed":
			case l.AssignmentType == "manual" && l.Duty != nil && *l.Duty == *duty:
			default:
				l.AssignmentType = "automatic"
			}
			l.Duty = duty
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}
