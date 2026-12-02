CREATE UNIQUE INDEX lessons_date ON lessons(date);

ALTER TABLE lessons ADD COLUMN assigned_group_id INTEGER REFERENCES groups(id);

-- Prefer the recorded group over the member's current group after a transfer.
UPDATE lessons
SET assigned_group_id = COALESCE(
    (SELECT group_id FROM duty_history WHERE lesson_id = lessons.id AND member_id = lessons.assigned_member_id),
    (SELECT group_id FROM users WHERE id = lessons.assigned_member_id)
)
WHERE assigned_member_id IS NOT NULL;

CREATE TABLE duty_history_new (
    id INTEGER PRIMARY KEY,
    lesson_id INTEGER NOT NULL UNIQUE REFERENCES lessons(id),
    date TEXT NOT NULL,
    group_id INTEGER REFERENCES groups(id),
    member_id INTEGER REFERENCES users(id),
    assignment_type TEXT,
    result TEXT NOT NULL,
    completed_at TEXT NOT NULL
);

INSERT INTO duty_history_new (id, lesson_id, date, group_id, member_id, assignment_type, result, completed_at)
SELECT id, lesson_id, date, group_id, member_id, assignment_type, result, completed_at FROM duty_history;

DROP TABLE duty_history;
ALTER TABLE duty_history_new RENAME TO duty_history;
