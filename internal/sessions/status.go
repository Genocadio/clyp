package sessions

// Status is the lifecycle state of a share session.
type Status string

const (
	StatusCreated   Status = "CREATED"
	StatusUploading Status = "UPLOADING"
	StatusActive    Status = "ACTIVE"
	StatusFailed    Status = "FAILED"
	StatusCancelled Status = "CANCELLED"
	StatusClosed    Status = "CLOSED"
	StatusRevoked   Status = "REVOKED"
	StatusExpired   Status = "EXPIRED"
	StatusDeleted   Status = "DELETED"
)

var validStatuses = map[Status]struct{}{
	StatusCreated:   {},
	StatusUploading: {},
	StatusActive:    {},
	StatusFailed:    {},
	StatusCancelled: {},
	StatusClosed:    {},
	StatusRevoked:   {},
	StatusExpired:   {},
	StatusDeleted:   {},
}

var transitions = map[Status]map[Status]struct{}{
	StatusCreated: {
		StatusUploading: {},
		StatusCancelled: {},
	},
	StatusUploading: {
		StatusActive:    {},
		StatusFailed:    {},
		StatusCancelled: {},
	},
	StatusActive: {
		StatusClosed:  {},
		StatusRevoked: {},
		StatusExpired: {},
	},
	StatusFailed:    {StatusDeleted: {}},
	StatusCancelled: {StatusDeleted: {}},
	StatusClosed:    {StatusDeleted: {}},
	StatusRevoked:   {StatusDeleted: {}},
	StatusExpired:   {StatusDeleted: {}},
}

// Valid reports whether s is a known lifecycle state.
func (s Status) Valid() bool {
	_, ok := validStatuses[s]
	return ok
}

// Terminal reports whether s no longer permits content access.
func (s Status) Terminal() bool {
	switch s {
	case StatusFailed, StatusCancelled, StatusClosed, StatusRevoked, StatusExpired, StatusDeleted:
		return true
	default:
		return false
	}
}

// CanTransition reports whether a share may move from one status to another.
// All non-active statuses deny new content access.
func CanTransition(from, to Status) bool {
	next, ok := transitions[from]
	if !ok {
		return false
	}
	_, ok = next[to]
	return ok
}
