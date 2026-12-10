package db

import (
	"context"
	"errors"
	"time"

	"clyp.app/backend/internal/sessions"
)

var (
	ErrTransferSessionNotFound     = errors.New("db: transfer session not found")
	ErrTransferSessionConflict     = errors.New("db: transfer session conflict")
	ErrTransferJoinRequestNotFound = errors.New("db: transfer join request not found")
	ErrTransferJoinRequestConflict = errors.New("db: transfer join request conflict")
)

// TransferSession stores durable transfer metadata, never signaling payloads
// or bearer tokens.
type TransferSession struct {
	ID                    string
	ShareID               string
	OwnerCapabilityID     string
	RecipientCapabilityID string
	Route                 string
	RelayOnly             bool
	State                 string
	CreatedAt             time.Time
	UpdatedAt             time.Time
	ExpiresAt             time.Time
	File                  *sessions.FileMetadata
	DirectItemID          string
	FallbackUploadID      string
}

// TransferJoinRequest stores an explicit recipient's request to join a
// transfer.
type TransferJoinRequest struct {
	ID           string
	TransferID   string
	CapabilityID string
	Status       string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	DecidedAt    *time.Time
}

type TransferTicket struct {
	TokenHash       [32]byte
	TransferID      string
	CapabilityID    string
	ShareID         string
	ParentTokenHash [32]byte
	Role            string
	Kind            string
	Permission      string
	ExpiresAt       time.Time
	ConsumedAt      *time.Time
}

// TransferRepository persists transfer sessions and recipient join requests.
type TransferRepository interface {
	CreateSession(context.Context, TransferSession) error
	GetSessionByID(context.Context, string) (TransferSession, error)
	LockSessionByID(context.Context, string) (TransferSession, error)
	ListUnexpiredSessions(context.Context, time.Time) ([]TransferSession, error)
	UpdateSession(context.Context, TransferSession) error

	CreateJoinRequest(context.Context, TransferJoinRequest) error
	GetJoinRequest(context.Context, string, string) (TransferJoinRequest, error)
	LockJoinRequest(context.Context, string, string) (TransferJoinRequest, error)
	GetJoinRequestByCapability(context.Context, string, string) (TransferJoinRequest, error)
	ListPendingJoinRequests(context.Context, string, time.Time) ([]TransferJoinRequest, error)
	CountJoinRequests(context.Context, string) (int, error)
	UpdateJoinRequest(context.Context, TransferJoinRequest, string) error
	ExpirePendingJoinRequests(context.Context, string, time.Time) error

	CreateTicket(context.Context, TransferTicket) error
	ConsumeTicket(context.Context, [32]byte, time.Time) (TransferTicket, error)
	DeleteExpiredTickets(context.Context, time.Time) error
}
