package signaling

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/transfers"
)

const (
	defaultSessionLifetime = 30 * time.Minute
	defaultTicketLifetime  = 30 * time.Second
	maxSessions            = 1000
	maxSessionsShare       = 10
	maxTicketsPerRole      = 3
	maxMessagesMinute      = 120
	outboundBuffer         = 32
)

var (
	ErrUnauthenticated       = errors.New("signaling: unauthenticated")
	ErrNotFound              = errors.New("signaling: transfer not found")
	ErrInvalidRole           = errors.New("signaling: invalid participant role")
	ErrRoleConnected         = errors.New("signaling: participant role already connected")
	ErrPeerUnavailable       = errors.New("signaling: peer is not connected")
	ErrInvalidMessage        = errors.New("signaling: invalid message")
	ErrMessageLimit          = errors.New("signaling: message rate limit exceeded")
	ErrBackpressure          = errors.New("signaling: peer is not keeping up")
	ErrCapacity              = errors.New("signaling: capacity reached")
	ErrSessionNotActive      = errors.New("signaling: transfer is not active")
	ErrNotTransferOwner      = errors.New("signaling: transfer owner required")
	ErrApprovalRequired      = errors.New("signaling: recipient approval required")
	ErrValidationUnavailable = errors.New("signaling: participant validation unavailable")
	ErrPersistence           = errors.New("signaling: transfer persistence unavailable")
)

// Role identifies one of the two participants in a transfer session.
type Role string

const (
	RoleSender    Role = "sender"
	RoleRecipient Role = "recipient"
)

// Principal is the parent capability bound to a one-time signaling ticket.
// Only its token hash is retained; the bearer token is never stored.
type Principal struct {
	CapabilityID string
	ShareID      string
	TokenHash    [32]byte
	Kind         capabilities.Kind
	Permission   capabilities.Permission
}

// Ticket is returned once to an authenticated participant.
type Ticket struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type ticketRecord struct {
	principal Principal
	role      Role
	expiresAt time.Time
}

type participant struct {
	role       Role
	principal  Principal
	outbound   chan Message
	done       chan struct{}
	connected  bool
	windowFrom time.Time
	windowUses int
	closeOnce  sync.Once
}

type room struct {
	session           transfers.Session
	ownerCapabilityID string
	recipientCapID    string
	// clientIP is the address that created the session, when known. It is used
	// only for the per-address active session limit and is never persisted.
	clientIP       string
	tickets        map[[32]byte]ticketRecord
	peers          map[Role]*participant
	offerReceived  bool
	answerReceived bool
}

type BrokerEvent struct {
	SessionID      string  `json:"session_id"`
	Origin         Role    `json:"origin,omitempty"`
	OriginInstance string  `json:"origin_instance"`
	Message        Message `json:"message"`
}

// Broker distributes signaling messages between API processes. A local
// implementation is sufficient for Clyp Local and tests.
type Broker interface {
	Publish(context.Context, BrokerEvent) error
	Subscribe(context.Context, string, func(BrokerEvent)) (context.CancelFunc, error)
	Close() error
}

type inMemoryBroker struct {
	mu          sync.Mutex
	subscribers map[string]map[uint64]func(BrokerEvent)
	next        uint64
}

func NewInMemoryBroker() Broker {
	return &inMemoryBroker{subscribers: make(map[string]map[uint64]func(BrokerEvent))}
}

func (b *inMemoryBroker) Publish(ctx context.Context, event BrokerEvent) error {
	b.mu.Lock()
	subs := make([]func(BrokerEvent), 0, len(b.subscribers[event.SessionID]))
	for _, fn := range b.subscribers[event.SessionID] {
		subs = append(subs, fn)
	}
	b.mu.Unlock()
	for _, fn := range subs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fn(event)
	}
	return nil
}

func (b *inMemoryBroker) Subscribe(ctx context.Context, sessionID string, fn func(BrokerEvent)) (context.CancelFunc, error) {
	b.mu.Lock()
	id := b.next
	b.next++
	if b.subscribers[sessionID] == nil {
		b.subscribers[sessionID] = make(map[uint64]func(BrokerEvent))
	}
	b.subscribers[sessionID][id] = fn
	b.mu.Unlock()
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subscribers[sessionID], id)
			if len(b.subscribers[sessionID]) == 0 {
				delete(b.subscribers, sessionID)
			}
			b.mu.Unlock()
		})
	}
	go func() {
		<-ctx.Done()
		cancel()
	}()
	return cancel, nil
}

func (b *inMemoryBroker) Close() error { return nil }

// Hub owns short-lived signaling sessions in one API process. It is
// intentionally not multi-instance safe; sessions will move to shared
// coordination before horizontal scaling.
type Hub struct {
	mu              sync.Mutex
	now             func() time.Time
	sessions        map[string]*room
	broker          Broker
	brokerCancels   map[string]context.CancelFunc
	instanceID      string
	sessionLifetime time.Duration
	ticketLifetime  time.Duration
	// maxSessionsPerIP bounds active sessions created from one client address in
	// this process. Zero disables the limit.
	maxSessionsPerIP int
	sessionCreator   func(context.Context, transfers.Session, transfers.SenderTicket) error
	sessionPersister func(context.Context, transfers.Session) error
	ticketPersister  func(context.Context, string, [32]byte, string, string, string, [32]byte, string, string, time.Time) error
	ticketConsumer   func(context.Context, string, [32]byte, time.Time) (string, string, string, string, string, [32]byte, error)
}

type Limits struct {
	SessionLifetime time.Duration
	TicketLifetime  time.Duration
	// MaxSessionsPerIP bounds how many sessions one client address may keep
	// active. The count covers sessions this process created and is not shared
	// between instances.
	MaxSessionsPerIP int
	sessionPersister func(context.Context, transfers.Session) error
	ticketPersister  func(context.Context, string, [32]byte, string, string, string, [32]byte, string, string, time.Time) error
	ticketConsumer   func(context.Context, string, [32]byte, time.Time) (string, string, string, string, string, [32]byte, error)
}

// NewHub constructs an in-memory signaling hub.
func NewHub(now func() time.Time) *Hub {
	if now == nil {
		now = time.Now
	}
	instanceID, err := id.New("api")
	if err != nil {
		instanceID = fmt.Sprintf("api_%d", time.Now().UnixNano())
	}
	return &Hub{
		now:             now,
		sessions:        make(map[string]*room),
		broker:          NewInMemoryBroker(),
		brokerCancels:   make(map[string]context.CancelFunc),
		instanceID:      instanceID,
		sessionLifetime: defaultSessionLifetime,
		ticketLifetime:  defaultTicketLifetime,
	}
}

func NewHubWithLimits(now func() time.Time, limits Limits) *Hub {
	hub := NewHub(now)
	if limits.SessionLifetime > 0 {
		hub.sessionLifetime = limits.SessionLifetime
	}
	if limits.TicketLifetime > 0 {
		hub.ticketLifetime = limits.TicketLifetime
	}
	if limits.MaxSessionsPerIP > 0 {
		hub.maxSessionsPerIP = limits.MaxSessionsPerIP
	}
	return hub
}

// SetBroker enables cross-process signaling fan-out. Transient peers still live
// only on the process that owns their WebSocket connection.
func (h *Hub) SetBroker(broker Broker) error {
	if broker == nil {
		return nil
	}
	h.mu.Lock()
	h.broker = broker
	h.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	for sessionID := range h.sessions {
		h.subscribeLocked(sessionID)
	}
	return nil
}

func (h *Hub) subscribeLocked(sessionID string) {
	if h.broker == nil {
		return
	}
	if _, exists := h.brokerCancels[sessionID]; exists {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancelSubscription, err := h.broker.Subscribe(ctx, sessionID, func(event BrokerEvent) {
		if event.OriginInstance == h.instanceID {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		room, ok := h.sessions[sessionID]
		if !ok {
			return
		}
		switch event.Message.Type {
		case "offer":
			room.offerReceived = true
		case "answer":
			room.answerReceived = true
		case "transport_connected":
			if event.Origin != "" {
				if peer := room.peers[event.Origin]; peer != nil {
					peer.connected = true
				}
			}
		}
		for role, peer := range room.peers {
			if event.Origin != "" && role == event.Origin {
				continue
			}
			peer.enqueue(event.Message)
		}
	})
	if err != nil {
		cancel()
		return
	}
	h.brokerCancels[sessionID] = func() {
		cancelSubscription()
		cancel()
	}
}

// SetSessionCreator installs the durable insert for a new session and its first
// signaling ticket. The two rows must be written in one transaction; otherwise
// a failed ticket insert can leave a pending session with no way to join it.
func (h *Hub) SetSessionCreator(create func(context.Context, transfers.Session, transfers.SenderTicket) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessionCreator = create
}

// SetSessionPersister installs the durable lifecycle transition callback.
func (h *Hub) SetSessionPersister(persist func(context.Context, transfers.Session) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessionPersister = persist
}

// SetTicketStore installs atomic durable ticket issuance and consumption.
func (h *Hub) SetTicketStore(
	persist func(context.Context, string, [32]byte, string, string, string, [32]byte, string, string, time.Time) error,
	consume func(context.Context, string, [32]byte, time.Time) (string, string, string, string, string, [32]byte, error),
) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ticketPersister = persist
	h.ticketConsumer = consume
}

// RestoreSessions reconstructs local signaling rooms without transient
// tickets, peers, or SDP state.
func (h *Hub) RestoreSessions(sessionsToRestore []transfers.Session) error {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	shareCounts := make(map[string]int, len(h.sessions))
	for _, current := range h.sessions {
		shareCounts[current.session.ShareID]++
	}
	seen := make(map[string]struct{}, len(sessionsToRestore))
	for _, session := range sessionsToRestore {
		if session.ID == "" || session.OwnerCapabilityID == "" ||
			(session.Route != transfers.RouteDirect && session.Route != transfers.RouteHybrid) ||
			!session.ExpiresAt.After(session.CreatedAt) {
			return transfers.ErrInvalidSession
		}
		if _, exists := h.sessions[session.ID]; exists {
			return transfers.ErrInvalidSession
		}
		if _, exists := seen[session.ID]; exists {
			return transfers.ErrInvalidSession
		}
		seen[session.ID] = struct{}{}
		shareCounts[session.ShareID]++
		if shareCounts[session.ShareID] > maxSessionsShare {
			return ErrCapacity
		}
	}
	if len(h.sessions)+len(sessionsToRestore) > maxSessions {
		return ErrCapacity
	}
	for _, session := range sessionsToRestore {
		h.sessions[session.ID] = &room{
			session:           session,
			ownerCapabilityID: session.OwnerCapabilityID,
			recipientCapID:    session.RecipientCapabilityID,
			tickets:           make(map[[32]byte]ticketRecord),
			peers:             make(map[Role]*participant),
		}
		h.subscribeLocked(session.ID)
	}
	return nil
}

// RemoveSession discards a newly-created local room when persistence fails.
func (h *Hub) RemoveSession(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sessionRoom, ok := h.sessions[sessionID]; ok {
		for _, peer := range sessionRoom.peers {
			peer.close()
		}
		delete(h.sessions, sessionID)
	}
	if cancel := h.brokerCancels[sessionID]; cancel != nil {
		cancel()
		delete(h.brokerCancels, sessionID)
	}
}

// BindApprovedRecipient applies a committed database approval to the local
// signaling room.
func (h *Hub) BindApprovedRecipient(sessionID, capabilityID string) error {
	if capabilityID == "" {
		return ErrUnauthenticated
	}
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	sessionRoom, ok := h.sessions[sessionID]
	if !ok {
		return ErrNotFound
	}
	if sessionRoom.recipientCapID == capabilityID &&
		sessionRoom.session.RecipientCapabilityID == capabilityID {
		return nil
	}
	if !sessionActive(sessionRoom, now) {
		return ErrSessionNotActive
	}
	if sessionRoom.recipientCapID != "" && sessionRoom.recipientCapID != capabilityID {
		return ErrUnauthenticated
	}
	sessionRoom.recipientCapID = capabilityID
	sessionRoom.session.RecipientCapabilityID = capabilityID
	return nil
}

// CreateSession creates a transfer and returns a one-time sender ticket.
func (h *Hub) CreateSession(shareID string, owner capabilities.Capability, route transfers.RouteMode, shareExpiresAt time.Time, files ...sessions.FileMetadata) (transfers.Session, Ticket, error) {
	return h.createSession("", shareID, owner, route, false, shareExpiresAt, files...)
}

// CreateSessionWithOptions creates a transfer with explicit ICE privacy policy.
func (h *Hub) CreateSessionWithOptions(shareID string, owner capabilities.Capability, route transfers.RouteMode, relayOnly bool, shareExpiresAt time.Time, files ...sessions.FileMetadata) (transfers.Session, Ticket, error) {
	return h.createSession("", shareID, owner, route, relayOnly, shareExpiresAt, files...)
}

// CreateSessionForClient creates a transfer for a known client address and
// enforces the per-address limit on active sessions. Once clientIP already has
// MaxSessionsPerIP active sessions this process created, the call fails with
// ErrCapacity. A cancelled, completed, failed, or expired session frees its
// slot. An empty clientIP skips the per-address check.
func (h *Hub) CreateSessionForClient(clientIP, shareID string, owner capabilities.Capability, route transfers.RouteMode, relayOnly bool, shareExpiresAt time.Time, files ...sessions.FileMetadata) (transfers.Session, Ticket, error) {
	return h.createSession(clientIP, shareID, owner, route, relayOnly, shareExpiresAt, files...)
}

func (h *Hub) createSession(clientIP, shareID string, owner capabilities.Capability, route transfers.RouteMode, relayOnly bool, shareExpiresAt time.Time, files ...sessions.FileMetadata) (transfers.Session, Ticket, error) {
	now := h.now().UTC()
	if owner.Kind != capabilities.KindManagement ||
		!owner.Has(capabilities.PermissionInvite) ||
		owner.ShareID != shareID ||
		!owner.Active(now) {
		return transfers.Session{}, Ticket{}, ErrUnauthenticated
	}

	expiresAt := now.Add(h.sessionLifetime)
	if shareExpiresAt.Before(expiresAt) {
		expiresAt = shareExpiresAt
	}
	session, err := transfers.NewSession(shareID, route, now, expiresAt, files...)
	if err != nil {
		return transfers.Session{}, Ticket{}, err
	}
	session.OwnerCapabilityID = owner.ID
	session.RelayOnly = relayOnly

	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	if len(h.sessions) >= maxSessions {
		return transfers.Session{}, Ticket{}, ErrCapacity
	}
	activeForShare := 0
	for _, current := range h.sessions {
		if current.session.ShareID == shareID {
			activeForShare++
		}
	}
	if activeForShare >= maxSessionsShare {
		return transfers.Session{}, Ticket{}, ErrCapacity
	}
	if clientIP != "" && h.maxSessionsPerIP > 0 {
		activeForIP := 0
		for _, current := range h.sessions {
			if current.clientIP == clientIP && sessionActive(current, now) {
				activeForIP++
			}
		}
		if activeForIP >= h.maxSessionsPerIP {
			return transfers.Session{}, Ticket{}, ErrCapacity
		}
	}

	sessionRoom := &room{
		session:           session,
		ownerCapabilityID: owner.ID,
		clientIP:          clientIP,
		tickets:           make(map[[32]byte]ticketRecord),
		peers:             make(map[Role]*participant),
	}
	principal := Principal{
		CapabilityID: owner.ID,
		ShareID:      shareID,
		TokenHash:    owner.TokenHash,
		Kind:         owner.Kind,
		Permission:   capabilities.PermissionInvite,
	}
	ticket, hash, err := h.mintTicketLocked(sessionRoom, RoleSender, principal, now)
	if err != nil {
		return transfers.Session{}, Ticket{}, err
	}
	sessionRoom.tickets[hash] = ticketRecord{principal: principal, role: RoleSender, expiresAt: ticket.ExpiresAt}

	// The session row and the sender ticket row are stored together. A failed
	// insert leaves no local room and no pending session to clean up later.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	switch {
	case h.sessionCreator != nil:
		if err := h.sessionCreator(ctx, session, transfers.SenderTicket{
			Hash:            hash,
			CapabilityID:    owner.ID,
			ShareID:         shareID,
			ParentTokenHash: owner.TokenHash,
			Kind:            string(owner.Kind),
			Permission:      string(capabilities.PermissionInvite),
			ExpiresAt:       ticket.ExpiresAt,
		}); err != nil {
			return transfers.Session{}, Ticket{}, fmt.Errorf("%w: %v", ErrPersistence, err)
		}
	case h.ticketPersister != nil:
		if err := h.ticketPersister(ctx, session.ID, hash, "sender", owner.ID, shareID,
			owner.TokenHash, string(owner.Kind), string(capabilities.PermissionInvite), ticket.ExpiresAt); err != nil {
			return transfers.Session{}, Ticket{}, fmt.Errorf("%w: %v", ErrPersistence, err)
		}
	}
	h.sessions[session.ID] = sessionRoom
	h.subscribeLocked(session.ID)
	return session, ticket, nil
}

// IssueTicket creates a short-lived participant ticket after the caller has
// authenticated the corresponding management or recipient capability.
func (h *Hub) IssueTicket(sessionID string, capability capabilities.Capability, role Role) (Ticket, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)

	sessionRoom, ok := h.sessions[sessionID]
	if !ok {
		return Ticket{}, ErrNotFound
	}
	if !sessionActive(sessionRoom, now) {
		return Ticket{}, ErrSessionNotActive
	}
	principal, err := principalForRole(sessionRoom, capability, role, now)
	if err != nil {
		return Ticket{}, err
	}
	if role == RoleRecipient && sessionRoom.recipientCapID != capability.ID {
		if sessionRoom.recipientCapID == "" {
			return Ticket{}, ErrApprovalRequired
		}
		return Ticket{}, ErrUnauthenticated
	}
	ticket, hash, err := h.mintTicketLocked(sessionRoom, role, principal, now)
	if err != nil {
		return Ticket{}, err
	}
	if h.ticketPersister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.ticketPersister(ctx, sessionID, hash, string(role), principal.CapabilityID,
			principal.ShareID, principal.TokenHash, string(principal.Kind), string(principal.Permission), ticket.ExpiresAt); err != nil {
			return Ticket{}, fmt.Errorf("%w: %v", ErrPersistence, err)
		}
	}
	sessionRoom.tickets[hash] = ticketRecord{principal: principal, role: role, expiresAt: ticket.ExpiresAt}
	return ticket, nil
}

// ValidateParticipant verifies an already-bound participant without changing
// transfer state or minting a signaling ticket.
func (h *Hub) ValidateParticipant(sessionID string, capability capabilities.Capability, role Role) error {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	sessionRoom, ok := h.sessions[sessionID]
	if !ok {
		return ErrNotFound
	}
	if !sessionActive(sessionRoom, now) {
		return ErrSessionNotActive
	}
	if _, err := principalForRole(sessionRoom, capability, role, now); err != nil {
		return err
	}
	if role == RoleRecipient && sessionRoom.recipientCapID != capability.ID {
		return ErrUnauthenticated
	}
	return nil
}

// Session returns a copy of the current lifecycle metadata.
func (h *Hub) Session(sessionID string) (transfers.Session, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	sessionRoom, ok := h.sessions[sessionID]
	if !ok {
		return transfers.Session{}, ErrNotFound
	}
	return sessionRoom.session, nil
}

// CancelSession cancels a transfer if called by its creating management
// capability.
func (h *Hub) CancelSession(sessionID, shareID string, capability capabilities.Capability) error {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	sessionRoom, ok := h.sessions[sessionID]
	if !ok || sessionRoom.session.ShareID != shareID {
		return ErrNotFound
	}
	if capability.ID != sessionRoom.ownerCapabilityID ||
		capability.Kind != capabilities.KindManagement ||
		!capability.Has(capabilities.PermissionInvite) ||
		!capability.Active(now) {
		return ErrNotTransferOwner
	}
	previous := sessionRoom.session
	if err := sessionRoom.session.Cancel(now); err != nil {
		return err
	}
	if err := h.persistSessionLocked(sessionRoom); err != nil {
		sessionRoom.session = previous
		return err
	}
	h.broadcastLocked(sessionRoom, Message{Type: "transfer_status", Status: string(transfers.StateCancelled)})
	return nil
}

// CompleteSession records the direct item after a recipient confirms it. The
// recipient identity is the capability already bound to the session ticket.
func (h *Hub) CompleteSession(sessionID, recipientCapabilityID, itemID string) error {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	sessionRoom, ok := h.sessions[sessionID]
	if !ok {
		return ErrNotFound
	}
	if recipientCapabilityID == "" || sessionRoom.recipientCapID != recipientCapabilityID {
		return ErrUnauthenticated
	}
	if sessionRoom.session.State == transfers.StateCompleted {
		if sessionRoom.session.DirectItemID == itemID {
			return nil
		}
		return ErrSessionNotActive
	}
	if sessionRoom.session.State != transfers.StateConnected || itemID == "" {
		return ErrSessionNotActive
	}
	previous := sessionRoom.session
	if err := sessionRoom.session.Complete(now); err != nil {
		return err
	}
	sessionRoom.session.DirectItemID = itemID
	if err := h.persistSessionLocked(sessionRoom); err != nil {
		sessionRoom.session = previous
		return err
	}
	h.broadcastLocked(sessionRoom, Message{Type: "transfer_status", Status: string(transfers.StateCompleted)})
	return nil
}

func (h *Hub) persistSessionLocked(sessionRoom *room) error {
	if h.sessionPersister == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.sessionPersister(ctx, sessionRoom.session); err != nil {
		return fmt.Errorf("%w: %w", ErrPersistence, err)
	}
	return nil
}

// ServeSignal upgrades one HTTP connection and relays validated signaling
// messages between the sender and recipient.
func (h *Hub) ServeSignal(w http.ResponseWriter, r *http.Request, sessionID string, validate func(context.Context, Principal) error) {
	h.serveSignal(w, r, sessionID, validate)
}

func principalForRole(sessionRoom *room, capability capabilities.Capability, role Role, now time.Time) (Principal, error) {
	if !capability.Active(now) || capability.ShareID != sessionRoom.session.ShareID {
		return Principal{}, ErrUnauthenticated
	}
	switch role {
	case RoleSender:
		if capability.Kind != capabilities.KindManagement ||
			capability.ID != sessionRoom.ownerCapabilityID ||
			!capability.Has(capabilities.PermissionInvite) {
			return Principal{}, ErrUnauthenticated
		}
		return Principal{
			CapabilityID: capability.ID,
			ShareID:      capability.ShareID,
			TokenHash:    capability.TokenHash,
			Kind:         capability.Kind,
			Permission:   capabilities.PermissionInvite,
		}, nil
	case RoleRecipient:
		if capability.Kind != capabilities.KindRecipient ||
			!capability.Has(capabilities.PermissionDownload) {
			return Principal{}, ErrUnauthenticated
		}
		return Principal{
			CapabilityID: capability.ID,
			ShareID:      capability.ShareID,
			TokenHash:    capability.TokenHash,
			Kind:         capability.Kind,
			Permission:   capabilities.PermissionDownload,
		}, nil
	default:
		return Principal{}, ErrInvalidRole
	}
}

func (h *Hub) mintTicketLocked(sessionRoom *room, role Role, principal Principal, now time.Time) (Ticket, [32]byte, error) {
	count := 0
	for hash, ticket := range sessionRoom.tickets {
		if !now.Before(ticket.expiresAt) {
			delete(sessionRoom.tickets, hash)
			continue
		}
		if ticket.role == role {
			count++
		}
	}
	if count >= maxTicketsPerRole {
		return Ticket{}, [32]byte{}, ErrCapacity
	}
	token, hash, err := capabilities.GenerateToken()
	if err != nil {
		return Ticket{}, [32]byte{}, err
	}
	expiresAt := now.Add(h.ticketLifetime)
	if sessionRoom.session.ExpiresAt.Before(expiresAt) {
		expiresAt = sessionRoom.session.ExpiresAt
	}
	return Ticket{Token: token, ExpiresAt: expiresAt}, hash, nil
}

func (h *Hub) pruneLocked(now time.Time) {
	for id, sessionRoom := range h.sessions {
		if !now.Before(sessionRoom.session.ExpiresAt) {
			for _, peer := range sessionRoom.peers {
				peer.close()
			}
			delete(h.sessions, id)
			continue
		}
		for hash, ticket := range sessionRoom.tickets {
			if !now.Before(ticket.expiresAt) {
				delete(sessionRoom.tickets, hash)
			}
		}
	}
}

func sessionActive(sessionRoom *room, now time.Time) bool {
	switch sessionRoom.session.State {
	case transfers.StateFallback, transfers.StateCancelled, transfers.StateCompleted, transfers.StateFailed, transfers.StateExpired:
		return false
	default:
		return now.Before(sessionRoom.session.ExpiresAt)
	}
}

func (h *Hub) broadcastLocked(sessionRoom *room, message Message) {
	for _, peer := range sessionRoom.peers {
		peer.enqueue(message)
	}
	if h.broker != nil {
		_ = h.broker.Publish(context.Background(), BrokerEvent{
			SessionID:      sessionRoom.session.ID,
			OriginInstance: h.instanceID,
			Message:        message,
		})
	}
}

func (p *participant) enqueue(message Message) bool {
	select {
	case p.outbound <- message:
		return true
	default:
		return false
	}
}

func (p *participant) close() {
	p.closeOnce.Do(func() { close(p.done) })
}
