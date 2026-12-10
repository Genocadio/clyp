// Package transfers models direct and hybrid transfer lifecycles.
package transfers

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/sessions"
)

type RouteMode string

const (
	RouteDirect RouteMode = "direct"
	RouteHybrid RouteMode = "hybrid"
)

type SessionState string

const (
	StatePending   SessionState = "pending"
	StateSignaling SessionState = "signaling"
	StateConnected SessionState = "connected"
	StateFallback  SessionState = "fallback"
	StateCompleted SessionState = "completed"
	StateCancelled SessionState = "cancelled"
	StateFailed    SessionState = "failed"
	StateExpired   SessionState = "expired"
)

var (
	ErrInvalidSession      = errors.New("invalid transfer session")
	ErrInvalidTransition   = errors.New("invalid transfer session transition")
	ErrSessionExpired      = errors.New("transfer session expired")
	ErrSessionNotExpired   = errors.New("transfer session has not expired")
	ErrFallbackUnavailable = errors.New("server fallback is unavailable for direct transfers")
	ErrTimeRegression      = errors.New("transfer session time moved backwards")
)

// Session contains lifecycle metadata only. It must not contain capabilities,
// SDP, ICE candidates, or file content.
type Session struct {
	ID                    string
	ShareID               string
	OwnerCapabilityID     string
	Route                 RouteMode
	RelayOnly             bool
	State                 SessionState
	CreatedAt             time.Time
	UpdatedAt             time.Time
	ExpiresAt             time.Time
	File                  *sessions.FileMetadata
	RecipientCapabilityID string
	DirectItemID          string
	FallbackUploadID      string
}

// SenderTicket is the first signaling ticket stored with a new session. The hub
// mints the token and hands these fields to the durable insert, which writes the
// session and the ticket in one transaction.
type SenderTicket struct {
	Hash            [32]byte
	CapabilityID    string
	ShareID         string
	ParentTokenHash [32]byte
	Kind            string
	Permission      string
	ExpiresAt       time.Time
}

type JoinRequestStatus string

const (
	JoinRequestPending  JoinRequestStatus = "pending"
	JoinRequestApproved JoinRequestStatus = "approved"
	JoinRequestRejected JoinRequestStatus = "rejected"
	JoinRequestExpired  JoinRequestStatus = "expired"
)

type JoinRequest struct {
	ID           string            `json:"id"`
	Status       JoinRequestStatus `json:"status"`
	CreatedAt    time.Time         `json:"created_at"`
	ExpiresAt    time.Time         `json:"expires_at"`
	CapabilityID string            `json:"-"`
}

// NewSession creates a pending, short-lived transfer session. Persistence and
// authorization are owned by the service layer.
func NewSession(shareID string, route RouteMode, now, expiresAt time.Time, files ...sessions.FileMetadata) (Session, error) {
	shareID = strings.TrimSpace(shareID)
	if shareID == "" || (route != RouteDirect && route != RouteHybrid) ||
		now.IsZero() || expiresAt.IsZero() || !expiresAt.After(now) || len(files) > 1 {
		return Session{}, ErrInvalidSession
	}
	var file *sessions.FileMetadata
	if len(files) == 1 {
		metadata := files[0]
		if err := metadata.Validate(); err != nil {
			return Session{}, err
		}
		metadata.Name = strings.TrimSpace(metadata.Name)
		metadata.ContentType = strings.TrimSpace(metadata.ContentType)
		metadata.SHA256 = strings.ToLower(strings.TrimSpace(metadata.SHA256))
		file = &metadata
	}

	sessionID, err := id.New("trf")
	if err != nil {
		return Session{}, fmt.Errorf("create transfer session id: %w", err)
	}

	return Session{
		ID:        sessionID,
		ShareID:   shareID,
		Route:     route,
		State:     StatePending,
		CreatedAt: now,
		UpdatedAt: now,
		ExpiresAt: expiresAt,
		File:      file,
	}, nil
}

func (s *Session) BeginSignaling(now time.Time) error {
	return s.transition(now, StateSignaling, StatePending)
}

func (s *Session) MarkConnected(now time.Time) error {
	return s.transition(now, StateConnected, StateSignaling)
}

func (s *Session) BeginFallback(now time.Time) error {
	if s.Route != RouteHybrid {
		return ErrFallbackUnavailable
	}
	return s.transition(now, StateFallback, StatePending, StateSignaling, StateConnected)
}

func (s *Session) Complete(now time.Time) error {
	return s.transition(now, StateCompleted, StateConnected, StateFallback)
}

func (s *Session) Cancel(now time.Time) error {
	return s.transition(now, StateCancelled, StatePending, StateSignaling, StateConnected, StateFallback)
}

func (s *Session) Fail(now time.Time) error {
	return s.transition(now, StateFailed, StatePending, StateSignaling, StateConnected, StateFallback)
}

func (s *Session) Expire(now time.Time) error {
	if s.State == StateExpired {
		return nil
	}
	if !s.active() {
		return ErrInvalidTransition
	}
	if now.IsZero() {
		return ErrInvalidSession
	}
	if now.Before(s.UpdatedAt) {
		return ErrTimeRegression
	}
	if now.Before(s.ExpiresAt) {
		return ErrSessionNotExpired
	}
	s.State = StateExpired
	s.UpdatedAt = now
	return nil
}

func (s *Session) transition(now time.Time, target SessionState, allowed ...SessionState) error {
	if s.State == target {
		return nil
	}
	if !s.active() {
		return ErrInvalidTransition
	}
	if now.IsZero() {
		return ErrInvalidSession
	}
	if now.Before(s.UpdatedAt) {
		return ErrTimeRegression
	}
	if !now.Before(s.ExpiresAt) {
		return ErrSessionExpired
	}
	for _, state := range allowed {
		if s.State == state {
			s.State = target
			s.UpdatedAt = now
			return nil
		}
	}
	return ErrInvalidTransition
}

func (s *Session) active() bool {
	switch s.State {
	case StatePending, StateSignaling, StateConnected, StateFallback:
		return true
	default:
		return false
	}
}
