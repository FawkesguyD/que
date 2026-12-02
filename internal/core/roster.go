package core

// Roster contains groups and people in configuration order.
type Roster struct {
	Groups []int64
	People []RosterPerson
}

type RosterPerson struct {
	ID       int64
	Name     string
	Username string
	Role     string
	GroupID  int64 // Zero for an administrator without a group.
}
