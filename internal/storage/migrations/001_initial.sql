-- NULL positions retain inactive identities without occupying a queue slot.
CREATE TABLE groups (
    id INTEGER PRIMARY KEY,
    queue_position INTEGER UNIQUE
);

CREATE TABLE users (
    id INTEGER PRIMARY KEY,
    telegram_username TEXT NOT NULL COLLATE NOCASE UNIQUE,
    telegram_id INTEGER UNIQUE,
    full_name TEXT NOT NULL,
    role TEXT NOT NULL,
    group_id INTEGER REFERENCES groups(id),
    queue_position INTEGER,
    UNIQUE (group_id, queue_position)
);

CREATE TABLE lessons (
    id INTEGER PRIMARY KEY,
    date TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('scheduled', 'in_progress', 'locked', 'completed', 'cancelled')),
    assigned_member_id INTEGER REFERENCES users(id),
    assignment_type TEXT CHECK (assignment_type IN ('automatic', 'manual'))
);

CREATE TABLE attendance (
    lesson_id INTEGER NOT NULL REFERENCES lessons(id),
    member_id INTEGER NOT NULL REFERENCES users(id),
    status TEXT NOT NULL CHECK (status IN ('present', 'absent', 'confirmed_absent', 'forced_present')),
    PRIMARY KEY (lesson_id, member_id)
);

CREATE TABLE duty_history (
    id INTEGER PRIMARY KEY,
    lesson_id INTEGER NOT NULL UNIQUE REFERENCES lessons(id),
    date TEXT NOT NULL,
    group_id INTEGER NOT NULL REFERENCES groups(id),
    member_id INTEGER NOT NULL REFERENCES users(id),
    assignment_type TEXT NOT NULL,
    result TEXT NOT NULL,
    completed_at TEXT NOT NULL
);

CREATE TABLE audit_log (
    id INTEGER PRIMARY KEY,
    occurred_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    entity TEXT NOT NULL,
    group_id INTEGER REFERENCES groups(id),
    previous_state TEXT,
    new_state TEXT
);

CREATE TABLE scheduler_events (
    event_key TEXT NOT NULL PRIMARY KEY,
    executed_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
