// Package service implements recipient access use cases: issuing numeric
// codes, resolving them, sender approval, and exchanging an approved code for a
// scoped recipient capability.
//
// Resolving a code never consumes anything and never issues capabilities, so
// automated link scanners and previews cannot spend a one-time allowance. Only
// an explicit claim issues a capability.
//
// Codes are discovery mechanisms, not strong credentials. Every attempt against
// a code draws from that client's budget for the code, and repeated wrong PINs
// add a progressive delay for that code and client.
package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"time"

	"clyp.app/backend/internal/abuse"
	"clyp.app/backend/internal/access"
	"clyp.app/backend/internal/capabilities"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/sessions"
)

var (
	// ErrShareNotAccessible is returned when a code points at a share that is no
	// longer accepting access.
	ErrShareNotAccessible = errors.New("access: share is not accessible")
	// ErrCodeUnavailable is returned for unknown, expired, and revoked codes. It
	// is deliberately uniform so code validity cannot be enumerated.
	ErrCodeUnavailable = errors.New("access: code is not available")
	// ErrPINRequired is returned when a share is PIN protected and no PIN was
	// supplied.
	ErrPINRequired = errors.New("access: a PIN is required")
	// ErrInvalidPIN is returned when a supplied PIN does not match.
	ErrInvalidPIN = errors.New("access: invalid PIN")
	// ErrApprovalRequired is returned when a recipient must request approval
	// before claiming.
	ErrApprovalRequired = errors.New("access: sender approval is required")
	// ErrApprovalPending is returned while an approval request is undecided.
	ErrApprovalPending = errors.New("access: approval is pending")
	// ErrApprovalNotRequired is returned when a share does not use approval.
	ErrApprovalNotRequired = errors.New("access: share does not require approval")
	// ErrRequestNotFound is returned when an approval request is unknown or
	// belongs to another share.
	ErrRequestNotFound = errors.New("access: approval request not found")
)

// ThrottledError reports a refused attempt and how long to wait before retrying.
type ThrottledError struct {
	RetryAfter time.Duration
}

func (e *ThrottledError) Error() string {
	return fmt.Sprintf("access: too many attempts; retry in %s", e.RetryAfter.Round(time.Second))
}

// Repository is the persistence surface required by the access service.
type Repository interface {
	dbpkg.Repository
	dbpkg.Transactioner
}

// Limits contains the lifetimes and throttling the service enforces.
type Limits struct {
	// CodeLifetime is how long a numeric code can be resolved.
	CodeLifetime time.Duration
	// PendingLifetime is how long an approval request stays open.
	PendingLifetime time.Duration
	// CapabilityLifetime bounds a recipient capability; it is further capped by
	// the share's own expiry.
	CapabilityLifetime time.Duration
	// CodeAttempts bounds attempts against a single code by a single client.
	// Resolution, approval requests, and claims share one budget so a client
	// cannot multiply attempts by switching endpoints, and one client's
	// attempts never exhaust another client's budget for the same code.
	CodeAttempts abuse.Policy
	// PINDelay is the progressive delay applied after repeated wrong PINs for
	// the same code and client.
	PINDelay abuse.Delay
}

// Option configures a Service.
type Option func(*Service)

// WithLimiter shares an existing limiter, so per-code budgets and the per-IP
// middleware draw from one store. A nil limiter is ignored. Limits apply only
// when the corresponding policy in Limits is enabled.
func WithLimiter(limiter abuse.AttemptLimiter) Option {
	return func(s *Service) {
		if limiter != nil {
			s.limiter = limiter
		}
	}
}

// Service implements recipient access use cases.
type Service struct {
	repo         Repository
	codes        *access.CodeManager
	limits       Limits
	now          func() time.Time
	limiter      abuse.AttemptLimiter
	statusMu     sync.RWMutex
	statusTokens map[string]string
	codeReserved func(string) bool
}

// NewService constructs an access service. If now is nil, time.Now is used.
func NewService(repo Repository, codes *access.CodeManager, limits Limits, now func() time.Time, options ...Option) *Service {
	if now == nil {
		now = time.Now
	}
	service := &Service{
		repo:         repo,
		codes:        codes,
		limits:       limits,
		now:          now,
		limiter:      abuse.NewLimiter(now),
		statusTokens: make(map[string]string),
	}
	for _, option := range options {
		option(service)
	}
	return service
}

// recipientPermissions are granted to a recipient capability. Downloads are a
// separate permission so a view-only policy can be added later without changing
// the access flow.
var recipientPermissions = []capabilities.Permission{
	capabilities.PermissionView,
	capabilities.PermissionDownload,
}

// IssueResult carries a newly issued code. Plaintext is shown to the creator
// exactly once; only the HMAC lookup value is persisted.
type IssueResult struct {
	Code      access.Code
	Plaintext string
}

// Resolution is the public view of a resolved code: what the share needs from
// the recipient, never the code's lookup value.
type Resolution struct {
	Share            sessions.Share
	Code             access.Code
	RequiresApproval bool
	RequiresPIN      bool
}

// Grant is the outcome of a successful claim.
type Grant struct {
	Capability capabilities.Capability
	Token      string
}

// IssueCode creates a discovery code for a share. The share must still be able
// to serve content when the code is issued; terminal shares cannot hand out new
// access.
func (s *Service) IssueCode(ctx context.Context, shareID string) (IssueResult, error) {
	for attempts := 0; attempts < 10; attempts++ {
		plaintext, _, err := s.codes.Generate()
		if err != nil {
			return IssueResult{}, err
		}
		if s.codeReserved != nil && s.codeReserved(plaintext) {
			continue
		}
		inUse, err := s.CodeInUse(ctx, plaintext)
		if err != nil {
			return IssueResult{}, err
		}
		if inUse {
			continue
		}
		return s.issueCode(ctx, shareID, plaintext)
	}
	return IssueResult{}, errors.New("access: could not allocate a unique code")
}

func (s *Service) SetCodeReserved(check func(string) bool) {
	s.codeReserved = check
}

func (s *Service) CodeInUse(ctx context.Context, plaintext string) (bool, error) {
	lookups, err := s.codes.Lookups(plaintext)
	if err != nil {
		return false, err
	}
	now := s.now().UTC()
	for _, lookup := range lookups {
		code, err := s.repo.Access().GetCodeByLookup(ctx, lookup.Hash)
		if errors.Is(err, access.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("access: check code availability: %w", err)
		}
		share, shareErr := s.repo.Shares().GetByID(ctx, code.ShareID)
		if shareErr == nil && code.Active(now) && share.Accessible(now) {
			return true, nil
		}
		if shareErr != nil && !errors.Is(shareErr, sessions.ErrNotFound) {
			return false, fmt.Errorf("access: check code share: %w", shareErr)
		}
		if err := s.repo.Access().DeleteCode(ctx, code.ID); err != nil && !errors.Is(err, access.ErrNotFound) {
			return false, fmt.Errorf("access: remove expired code: %w", err)
		}
	}
	return false, nil
}

// IssueCodeWithPlaintext binds an already allocated six-digit sender code to a
// share without storing its plaintext in the database.
func (s *Service) IssueCodeWithPlaintext(ctx context.Context, shareID, plaintext string) (IssueResult, error) {
	lookup, err := s.codes.LookupValue(plaintext)
	if err != nil {
		return IssueResult{}, err
	}
	inUse, err := s.CodeInUse(ctx, plaintext)
	if err != nil {
		return IssueResult{}, err
	}
	if inUse {
		return IssueResult{}, access.ErrConflict
	}
	return s.issueCodeWithLookup(ctx, shareID, plaintext, lookup)
}

func (s *Service) issueCode(ctx context.Context, shareID, plaintext string) (IssueResult, error) {
	lookups, err := s.codes.Lookups(plaintext)
	if err != nil {
		return IssueResult{}, err
	}
	return s.issueCodeWithLookup(ctx, shareID, plaintext, lookups[0])
}

func (s *Service) issueCodeWithLookup(ctx context.Context, shareID, plaintext string, lookup access.Lookup) (IssueResult, error) {
	share, err := s.repo.Shares().GetByID(ctx, shareID)
	if err != nil {
		return IssueResult{}, err
	}

	// A code is only useful while the share can serve content, so refusing to
	// issue one early keeps issuance and resolution consistent.
	now := s.now().UTC()
	if !share.Accessible(now) {
		return IssueResult{}, ErrShareNotAccessible
	}
	if s.limits.CodeLifetime <= 0 {
		return IssueResult{}, errors.New("access: code lifetime must be positive")
	}

	codeID, err := id.New("cod")
	if err != nil {
		return IssueResult{}, err
	}
	code := access.Code{
		ID:         codeID,
		ShareID:    shareID,
		KeyVersion: lookup.Version,
		LookupHash: lookup.Hash,
		CreatedAt:  now,
		ExpiresAt:  now.Add(s.limits.CodeLifetime),
	}
	if err := s.repo.Access().CreateCode(ctx, code); err != nil {
		return IssueResult{}, err
	}
	return IssueResult{Code: code, Plaintext: plaintext}, nil
}

// Resolve looks up a numeric code across every retained key version and reports
// what the share requires. It is read-only and safe for a GET-style landing
// page: nothing is consumed and no capability is issued. The client identity
// keys the per-code attempt budget.
func (s *Service) Resolve(ctx context.Context, plaintext, client string) (Resolution, error) {
	code, share, err := s.locate(ctx, plaintext, client)
	if err != nil {
		return Resolution{}, err
	}
	return Resolution{
		Share:            share,
		Code:             code,
		RequiresApproval: share.RequireApproval,
		RequiresPIN:      share.PINHash != "",
	}, nil
}

// RequestAccess opens a sender-approval request for a code. Repeating the call
// returns the existing open request instead of creating duplicates.
func (s *Service) RequestAccess(ctx context.Context, plaintext, client string) (access.Request, error) {
	code, share, err := s.locate(ctx, plaintext, client)
	if err != nil {
		return access.Request{}, err
	}
	if !share.RequireApproval {
		return access.Request{}, ErrApprovalNotRequired
	}
	if s.limits.PendingLifetime <= 0 {
		return access.Request{}, errors.New("access: pending lifetime must be positive")
	}

	now := s.now().UTC()
	existing, err := s.repo.Access().GetOpenRequestByCode(ctx, code.ID, now)
	switch {
	case err == nil:
		return existing, nil
	case !errors.Is(err, access.ErrNotFound):
		return access.Request{}, err
	}

	requestID, err := id.New("req")
	if err != nil {
		return access.Request{}, err
	}
	request := access.Request{
		ID:        requestID,
		ShareID:   share.ID,
		CodeID:    code.ID,
		Status:    access.RequestPending,
		CreatedAt: now,
		ExpiresAt: now.Add(s.limits.PendingLifetime),
	}

	if err := s.repo.Access().CreateRequest(ctx, request); err != nil {
		// A concurrent request for the same code won the insert; return theirs.
		if errors.Is(err, access.ErrConflict) {
			if open, openErr := s.repo.Access().GetOpenRequestByCode(ctx, code.ID, now); openErr == nil {
				return open, nil
			}
		}
		return access.Request{}, err
	}
	return request, nil
}

// EnsureStatusToken returns a process-local bearer for polling one approval
// request. It is intentionally short-lived and never identifies other requests.
func (s *Service) EnsureStatusToken(requestID string) (string, error) {
	s.statusMu.RLock()
	if token := s.statusTokens[requestID]; token != "" {
		s.statusMu.RUnlock()
		return token, nil
	}
	s.statusMu.RUnlock()

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("access: generate request status token: %w", err)
	}
	token := "rst_" + base64.RawURLEncoding.EncodeToString(raw)
	s.statusMu.Lock()
	if existing := s.statusTokens[requestID]; existing != "" {
		token = existing
	} else {
		s.statusTokens[requestID] = token
	}
	s.statusMu.Unlock()
	return token, nil
}

// ListRequests returns approval requests visible to the share manager.
func (s *Service) ListRequests(ctx context.Context, shareID string) ([]access.Request, error) {
	return s.repo.Access().ListRequestsByShare(ctx, shareID)
}

// GetRequestStatus validates a requester status token and returns only that request.
func (s *Service) GetRequestStatus(ctx context.Context, requestID, token string) (access.Request, error) {
	s.statusMu.RLock()
	expected := s.statusTokens[requestID]
	s.statusMu.RUnlock()
	if expected == "" || token == "" || expected != token {
		return access.Request{}, ErrRequestNotFound
	}
	request, err := s.repo.Access().GetRequestByID(ctx, requestID)
	if err != nil {
		return access.Request{}, ErrRequestNotFound
	}
	if !s.now().UTC().Before(request.ExpiresAt) && request.Status == access.RequestPending {
		return access.Request{}, ErrRequestNotFound
	}
	return request, nil
}

// ApproveRequest lets the sender approve a pending request. The request must
// belong to the authenticated share.
func (s *Service) ApproveRequest(ctx context.Context, shareID, requestID string) (access.Request, error) {
	request, err := s.loadRequest(ctx, shareID, requestID)
	if err != nil {
		return access.Request{}, err
	}
	if request.Status == access.RequestApproved {
		return request, nil
	}
	if request.Status != access.RequestPending {
		return access.Request{}, fmt.Errorf("%w: request is %s", access.ErrInvalidTransition, request.Status)
	}

	now := s.now().UTC()
	if !now.Before(request.ExpiresAt) {
		_ = s.repo.Access().ExpireRequest(ctx, request.ID, now)
		return access.Request{}, fmt.Errorf("%w: request has expired", access.ErrInvalidTransition)
	}
	if err := s.repo.Access().ApproveRequest(ctx, request.ID, now); err != nil {
		return access.Request{}, err
	}
	request.Status = access.RequestApproved
	request.DecidedAt = &now
	return request, nil
}

// RejectRequest lets the sender deny a pending request.
func (s *Service) RejectRequest(ctx context.Context, shareID, requestID string) (access.Request, error) {
	request, err := s.loadRequest(ctx, shareID, requestID)
	if err != nil {
		return access.Request{}, err
	}
	if request.Status == access.RequestRejected {
		return request, nil
	}
	if request.Status != access.RequestPending {
		return access.Request{}, fmt.Errorf("%w: request is %s", access.ErrInvalidTransition, request.Status)
	}

	now := s.now().UTC()
	if err := s.repo.Access().RejectRequest(ctx, request.ID, now); err != nil {
		return access.Request{}, err
	}
	request.Status = access.RequestRejected
	request.DecidedAt = &now
	return request, nil
}

// Claim exchanges a code, and its PIN or approval when required, for a scoped
// recipient capability. The client identity keys both the per-code attempt
// budget and PIN throttling; an empty value shares one bucket across callers,
// so HTTP callers should pass the client address.
func (s *Service) Claim(ctx context.Context, plaintext, pin, client string) (Grant, error) {
	code, share, err := s.locate(ctx, plaintext, client)
	if err != nil {
		return Grant{}, err
	}

	now := s.now().UTC()
	if share.PINHash != "" {
		if err := s.checkPIN(share, code, pin, client); err != nil {
			return Grant{}, err
		}
	}

	var approved *access.Request
	if share.RequireApproval {
		request, err := s.repo.Access().GetOpenRequestByCode(ctx, code.ID, now)
		switch {
		case errors.Is(err, access.ErrNotFound):
			return Grant{}, ErrApprovalRequired
		case err != nil:
			return Grant{}, err
		}
		if request.Status == access.RequestPending {
			return Grant{}, ErrApprovalPending
		}
		if request.Status != access.RequestApproved {
			return Grant{}, ErrApprovalRequired
		}
		approved = &request
	}

	if s.limits.CapabilityLifetime <= 0 {
		return Grant{}, errors.New("access: capability lifetime must be positive")
	}
	expiresAt := now.Add(s.limits.CapabilityLifetime)
	if share.ExpiresAt != nil && share.ExpiresAt.Before(expiresAt) {
		expiresAt = *share.ExpiresAt
	}

	issued, err := capabilities.Issue(
		share.ID,
		capabilities.KindRecipient,
		recipientPermissions,
		now,
		expiresAt,
		nil,
	)
	if err != nil {
		return Grant{}, err
	}

	err = s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		if approved != nil {
			if err := tx.Access().ConsumeRequest(ctx, approved.ID, now); err != nil {
				return err
			}
		}
		return tx.Capabilities().Create(ctx, issued.Capability)
	})
	if err != nil {
		// Losing the consumption race means another claim already used this
		// approval; the recipient must request approval again.
		if errors.Is(err, access.ErrInvalidTransition) {
			return Grant{}, ErrApprovalPending
		}
		return Grant{}, err
	}

	return Grant{Capability: issued.Capability, Token: issued.Token}, nil
}

// locate resolves a code, draws one attempt from that client's budget for the
// code, and returns the code with its share.
func (s *Service) locate(ctx context.Context, plaintext, client string) (access.Code, sessions.Share, error) {
	code, err := s.findCode(ctx, plaintext)
	if err != nil {
		return access.Code{}, sessions.Share{}, err
	}
	if err := s.consumeCodeAttempt(code.ID, client); err != nil {
		return access.Code{}, sessions.Share{}, err
	}

	now := s.now().UTC()
	if !code.Active(now) {
		return access.Code{}, sessions.Share{}, ErrCodeUnavailable
	}
	share, err := s.repo.Shares().GetByID(ctx, code.ShareID)
	if err != nil {
		if errors.Is(err, sessions.ErrNotFound) {
			return access.Code{}, sessions.Share{}, ErrCodeUnavailable
		}
		return access.Code{}, sessions.Share{}, err
	}
	if !share.Accessible(now) {
		return access.Code{}, sessions.Share{}, ErrShareNotAccessible
	}
	return code, share, nil
}

// consumeCodeAttempt draws one attempt from the client's budget for the code. A
// disabled policy always allows, so this only reports a refusal when the budget
// is exhausted.
func (s *Service) consumeCodeAttempt(codeID, client string) error {
	retryAfter, allowed := s.limiter.Allow("code:"+codeID+":"+client, s.limits.CodeAttempts)
	if allowed {
		return nil
	}
	return &ThrottledError{RetryAfter: retryAfter}
}

// checkPIN verifies a PIN, applying a progressive delay per code and client
// after repeated failures. A missing PIN is not counted as a failed attempt.
func (s *Service) checkPIN(share sessions.Share, code access.Code, pin, client string) error {
	key := "pin:" + code.ID + ":" + client
	if retryAfter, blocked := s.limiter.Blocked(key); blocked {
		return &ThrottledError{RetryAfter: retryAfter}
	}

	if pin == "" {
		return ErrPINRequired
	}

	ok, err := access.VerifyPIN(pin, share.PINHash)
	if err != nil {
		return fmt.Errorf("access: verify PIN: %w", err)
	}
	if !ok {
		s.limiter.Fail(key, s.limits.PINDelay)
		return ErrInvalidPIN
	}
	s.limiter.Reset(key)
	return nil
}

// findCode resolves a raw code against every retained key version. A malformed
// code and an unknown code both return ErrCodeUnavailable.
func (s *Service) findCode(ctx context.Context, plaintext string) (access.Code, error) {
	lookups, err := s.codes.Lookups(plaintext)
	if err != nil {
		return access.Code{}, ErrCodeUnavailable
	}
	for _, lookup := range lookups {
		code, err := s.repo.Access().GetCodeByLookup(ctx, lookup.Hash)
		if err == nil {
			return code, nil
		}
		if !errors.Is(err, access.ErrNotFound) {
			return access.Code{}, err
		}
	}
	return access.Code{}, ErrCodeUnavailable
}

func (s *Service) loadRequest(ctx context.Context, shareID, requestID string) (access.Request, error) {
	request, err := s.repo.Access().GetRequestByID(ctx, requestID)
	if err != nil {
		if errors.Is(err, access.ErrNotFound) {
			return access.Request{}, ErrRequestNotFound
		}
		return access.Request{}, err
	}
	if request.ShareID != shareID {
		return access.Request{}, ErrRequestNotFound
	}
	return request, nil
}
