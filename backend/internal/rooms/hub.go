package rooms

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"clyp.app/backend/internal/access"
	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/id"
)

const (
	defaultRoomLifetime = 20 * time.Minute
	defaultReserveLife  = 2 * time.Hour
	defaultTicketLife   = 30 * time.Second
	maxRooms            = 1000
	maxParticipants     = 8
	maxPendingJoins     = 10
	maxTicketsPerPeer   = 3
	maxMessagesMinute   = 120
	outboundBuffer      = 32
)

var (
	ErrNotFound         = errors.New("rooms: room not found")
	ErrUnauthenticated  = errors.New("rooms: unauthenticated")
	ErrInactive         = errors.New("rooms: room is not active")
	ErrCapacity         = errors.New("rooms: capacity reached")
	ErrJoinPending      = errors.New("rooms: join approval pending")
	ErrJoinNotFound     = errors.New("rooms: join request not found")
	ErrJoinConflict     = errors.New("rooms: join request cannot be approved")
	ErrAlreadyConnected = errors.New("rooms: participant is already connected")
	ErrInvalidSignal    = errors.New("rooms: invalid signaling message")
	ErrPeerUnavailable  = errors.New("rooms: target participant is not connected")
	ErrBackpressure     = errors.New("rooms: participant is not keeping up")
	ErrMessageLimit     = errors.New("rooms: signaling rate limit exceeded")
	ErrPINRequired      = errors.New("rooms: PIN is required")
	ErrInvalidPIN       = errors.New("rooms: PIN is invalid")
	ErrPINChanged       = errors.New("rooms: PIN changed during join")
)

type Room struct {
	ID        string    `json:"id"`
	Code      string    `json:"code,omitempty"`
	Mode      string    `json:"mode,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Created struct {
	Room             Room   `json:"room"`
	ParticipantID    string `json:"participant_id"`
	ParticipantToken string `json:"participant_token"`
}

type JoinRequest struct {
	ID            string    `json:"id"`
	RoomID        string    `json:"room_id"`
	Status        string    `json:"status"`
	Mode          string    `json:"mode,omitempty"`
	RequesterName string    `json:"requester_name,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type ParticipantInfo struct {
	ID string `json:"id"`
}

type Ticket struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type ticketRecord struct {
	participantID string
	expiresAt     time.Time
}

type participant struct {
	id               string
	tokenHash        [32]byte
	approved         bool
	hasJoined        bool
	rejoinApproved   bool
	upgradeReconnect bool
	connected        bool
	outbound         chan Message
	done             chan struct{}
	windowFrom       time.Time
	windowUses       int
	closeOnce        sync.Once
}

type joinRecord struct {
	request       JoinRequest
	participantID string
	statusHash    [32]byte
}

type roomState struct {
	room               Room
	code               string
	codeHash           [32]byte
	pinHash            string
	hostID             string
	mode               string
	autoApproveFirst   bool
	upgradeRequesterID string
	active             bool
	linkBinding        bool
	participants       map[string]*participant
	tickets            map[[32]byte]ticketRecord
	requests           map[string]joinRecord
}

type Hub struct {
	mu             sync.Mutex
	now            func() time.Time
	rooms          map[string]*roomState
	codes          map[[32]byte]string
	relays         map[string]*relayStream
	relayWaiters   map[string]chan struct{}
	roomLifetime   time.Duration
	reserveLife    time.Duration
	ticketLifetime time.Duration
	codeInUse      func(context.Context, string) (bool, error)
}

type Message struct {
	Type          string             `json:"type"`
	To            string             `json:"to,omitempty"`
	From          string             `json:"from,omitempty"`
	ParticipantID string             `json:"participant_id,omitempty"`
	Status        string             `json:"status,omitempty"`
	SDP           string             `json:"sdp,omitempty"`
	Candidate     *ICECandidate      `json:"candidate,omitempty"`
	Relay         *RelayMeta         `json:"relay,omitempty"`
	Telemetry     *TransferTelemetry `json:"telemetry,omitempty"`
}

type ICECandidate struct {
	Candidate        string  `json:"candidate"`
	SDPMid           *string `json:"sdpMid,omitempty"`
	SDPMLineIndex    *uint16 `json:"sdpMLineIndex,omitempty"`
	UsernameFragment *string `json:"usernameFragment,omitempty"`
}

type peer struct {
	roomID        string
	participantID string
	participant   *participant
}

type Option func(*Hub)

func WithCodeInUse(check func(context.Context, string) (bool, error)) Option {
	return func(h *Hub) {
		h.codeInUse = check
	}
}

func NewHub(now func() time.Time, options ...Option) *Hub {
	if now == nil {
		now = time.Now
	}
	hub := &Hub{
		now:            now,
		rooms:          make(map[string]*roomState),
		codes:          make(map[[32]byte]string),
		relays:         make(map[string]*relayStream),
		relayWaiters:   make(map[string]chan struct{}),
		roomLifetime:   defaultRoomLifetime,
		reserveLife:    defaultReserveLife,
		ticketLifetime: defaultTicketLife,
	}
	for _, option := range options {
		option(hub)
	}
	return hub
}

func (h *Hub) Create(ctx context.Context) (Created, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	if len(h.rooms) >= maxRooms {
		return Created{}, ErrCapacity
	}

	var code string
	var codeHash [32]byte
	for attempts := 0; attempts < 10; attempts++ {
		n, err := cryptographicCode()
		if err != nil {
			return Created{}, err
		}
		code = fmt.Sprintf("%06d", n)
		codeHash = capabilities.HashToken(code)
		if _, exists := h.codes[codeHash]; exists {
			code = ""
			continue
		}
		if h.codeInUse != nil {
			inUse, checkErr := h.codeInUse(ctx, code)
			if checkErr != nil {
				return Created{}, fmt.Errorf("rooms: check code availability: %w", checkErr)
			}
			if inUse {
				code = ""
				continue
			}
		}
		break
	}
	if code == "" {
		return Created{}, ErrCapacity
	}
	roomID, err := id.New("rom")
	if err != nil {
		return Created{}, err
	}
	participantID, err := id.New("par")
	if err != nil {
		return Created{}, err
	}
	token, tokenHash, err := capabilities.GenerateToken()
	if err != nil {
		return Created{}, err
	}
	room := Room{ID: roomID, Code: code, ExpiresAt: now.Add(h.reserveLife)}
	host := &participant{
		id: participantID, tokenHash: tokenHash, approved: true,
		outbound: make(chan Message, outboundBuffer), done: make(chan struct{}),
	}
	h.rooms[roomID] = &roomState{
		room: Room{ID: roomID, ExpiresAt: room.ExpiresAt}, code: code, codeHash: codeHash,
		hostID:       participantID,
		participants: map[string]*participant{participantID: host},
		tickets:      make(map[[32]byte]ticketRecord),
		requests:     make(map[string]joinRecord),
	}
	h.codes[codeHash] = roomID
	return Created{Room: room, ParticipantID: participantID, ParticipantToken: token}, nil
}

func (h *Hub) Activate(roomID, participantToken string) (Room, error) {
	return h.ActivateWithMode(roomID, participantToken, "session")
}

func (h *Hub) ActivateWithMode(roomID, participantToken, mode string) (Room, error) {
	if mode == "" {
		mode = "session"
	}
	autoApproveFirst := false
	if mode == "direct_session" {
		mode = "session"
		autoApproveFirst = true
	}
	if mode != "session" && mode != "quick_send" {
		return Room{}, ErrInvalidSignal
	}
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) || state.linkBinding {
		return Room{}, ErrNotFound
	}
	host := h.findParticipantLocked(state, participantToken)
	if host == nil || host.id != state.hostID {
		return Room{}, ErrUnauthenticated
	}
	if !state.active {
		state.active = true
		state.mode = mode
		state.autoApproveFirst = autoApproveFirst
		state.room.Mode = mode
		state.room.ExpiresAt = now.Add(h.roomLifetime)
		if mode == "quick_send" || autoApproveFirst {
			approvedGuests := 0
			for _, member := range state.participants {
				if member.id != state.hostID && member.approved {
					approvedGuests++
				}
			}
			for requestID, record := range state.requests {
				if approvedGuests > 0 {
					break
				}
				if record.request.Status != "pending" || !now.Before(record.request.ExpiresAt) {
					continue
				}
				if member := state.participants[record.participantID]; member != nil {
					record.request.Status = "approved"
					record.request.Mode = mode
					state.requests[requestID] = record
					member.approved = true
					member.rejoinApproved = true
					state.autoApproveFirst = false
					approvedGuests++
				}
			}
		}
	}
	return state.room, nil
}

// RequestSessionUpgrade lets either connected participant in a quick_send room
// request upscaling to a persistent live session. If the other participant has
// already requested an upgrade (or if only the host is connected before a
// receiver joins), it upgrades immediately and broadcasts session_upgraded.
func (h *Hub) RequestSessionUpgrade(roomID, participantToken string) (Room, bool, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) || !state.active {
		return Room{}, false, ErrNotFound
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil || !member.approved {
		return Room{}, false, ErrUnauthenticated
	}
	if state.mode == "session" {
		return state.room, true, nil
	}
	otherConnected := 0
	for _, other := range state.participants {
		if other.id != member.id && other.connected {
			otherConnected++
		}
	}
	// If no other peer is connected yet (host upgrading before receiver joins),
	// or if the other peer already requested an upgrade, upgrade immediately.
	if (otherConnected == 0 && member.id == state.hostID) ||
		(state.upgradeRequesterID != "" && state.upgradeRequesterID != member.id) {
		state.mode = "session"
		state.room.Mode = "session"
		state.upgradeRequesterID = ""
		for _, current := range state.participants {
			if current.connected {
				current.upgradeReconnect = true
				current.enqueue(Message{Type: "peer_status", Status: "session_upgraded", ParticipantID: member.id})
			}
		}
		return state.room, true, nil
	}
	if otherConnected == 0 {
		return Room{}, false, ErrPeerUnavailable
	}
	state.upgradeRequesterID = member.id
	for _, other := range state.participants {
		if other.id != member.id && other.connected {
			other.enqueue(Message{Type: "peer_status", Status: "session_upgrade_requested", ParticipantID: member.id})
		}
	}
	return state.room, false, nil
}

// DecideSessionUpgrade approves or declines a pending session-upgrade request
// from the other participant.
func (h *Hub) DecideSessionUpgrade(roomID, participantToken string, approve bool) (Room, bool, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) || !state.active {
		return Room{}, false, ErrNotFound
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil || !member.approved {
		return Room{}, false, ErrUnauthenticated
	}
	requesterID := state.upgradeRequesterID
	if requesterID == "" || requesterID == member.id {
		return Room{}, false, ErrJoinConflict
	}
	state.upgradeRequesterID = ""
	if approve {
		state.mode = "session"
		state.room.Mode = "session"
		for _, current := range state.participants {
			if current.connected {
				current.upgradeReconnect = true
				current.enqueue(Message{Type: "peer_status", Status: "session_upgraded", ParticipantID: member.id})
			}
		}
		return state.room, true, nil
	}
	if requester := state.participants[requesterID]; requester != nil && requester.connected {
		requester.enqueue(Message{Type: "peer_status", Status: "session_upgrade_declined", ParticipantID: member.id})
	}
	return state.room, false, nil
}

// UpgradeToSession immediately upscales a room into a persistent session.
func (h *Hub) UpgradeToSession(roomID, participantToken string) (Room, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) || !state.active {
		return Room{}, ErrNotFound
	}
	host := h.findParticipantLocked(state, participantToken)
	if host == nil || host.id != state.hostID {
		return Room{}, ErrUnauthenticated
	}
	state.mode = "session"
	state.room.Mode = "session"
	state.upgradeRequesterID = ""
	for _, member := range state.participants {
		if member.connected {
			member.upgradeReconnect = true
			member.enqueue(Message{Type: "peer_status", Status: "session_upgraded", ParticipantID: host.id})
		}
	}
	return state.room, nil
}

// SetPINHash configures or clears the reservation PIN. Pending requests are
// rejected when the PIN changes so a request made before PIN verification
// cannot be approved afterward.
func (h *Hub) SetPINHash(roomID, participantToken, pinHash string) error {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return ErrNotFound
	}
	host := h.findParticipantLocked(state, participantToken)
	if host == nil || host.id != state.hostID {
		return ErrUnauthenticated
	}
	if state.active || state.linkBinding {
		return ErrInactive
	}
	if state.pinHash == pinHash {
		return nil
	}
	state.pinHash = pinHash
	for requestID, record := range state.requests {
		if record.request.Status != "pending" {
			continue
		}
		record.request.Status = "rejected"
		state.requests[requestID] = record
		if member := state.participants[record.participantID]; member != nil && !member.hasJoined {
			member.close()
			delete(state.participants, member.id)
		}
	}
	return nil
}

func (h *Hub) IsCodeInUse(ctx context.Context, code string) (bool, error) {
	code = trimCode(code)
	if code == "" {
		return false, nil
	}
	if h.codeInUse == nil {
		return false, nil
	}
	return h.codeInUse(ctx, code)
}

func (h *Hub) IsCodeReserved(code string) bool {
	hash := capabilities.HashToken(trimCode(code))
	h.mu.Lock()
	defer h.mu.Unlock()
	_, exists := h.codes[hash]
	return exists
}

func (h *Hub) BindCodeToLink(roomID, participantToken string) (string, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || state.linkBinding || !now.Before(state.room.ExpiresAt) {
		return "", ErrInactive
	}
	host := h.findParticipantLocked(state, participantToken)
	if host == nil || host.id != state.hostID {
		return "", ErrUnauthenticated
	}
	for requestID, request := range state.requests {
		if request.request.Status != "pending" || !now.Before(request.request.ExpiresAt) {
			continue
		}
		request.request.Status = "rejected"
		state.requests[requestID] = request
		member := state.participants[request.participantID]
		if member != nil && !member.hasJoined {
			member.close()
			delete(state.participants, member.id)
		}
	}
	state.linkBinding = true
	return state.code, nil
}

func (h *Hub) CancelLinkBinding(roomID, participantToken string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.rooms[roomID]
	if state == nil {
		return ErrNotFound
	}
	host := h.findParticipantLocked(state, participantToken)
	if host == nil || host.id != state.hostID || !state.linkBinding {
		return ErrUnauthenticated
	}
	state.linkBinding = false
	return nil
}

func (h *Hub) ReleaseReservation(roomID, participantToken string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.rooms[roomID]
	if state == nil {
		return ErrNotFound
	}
	host := h.findParticipantLocked(state, participantToken)
	if host == nil || host.id != state.hostID || (state.active && !state.linkBinding) {
		return ErrUnauthenticated
	}
	h.deleteRoomLocked(roomID, state)
	return nil
}

func (h *Hub) Close(roomID, participantToken string) error {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil {
		return ErrNotFound
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil {
		return ErrUnauthenticated
	}
	if member.id != state.hostID {
		connected := 0
		for _, participant := range state.participants {
			if participant.connected {
				connected++
			}
		}
		if !member.connected || connected != 1 {
			return ErrUnauthenticated
		}
	}
	h.deleteRoomLocked(roomID, state)
	return nil
}

// Leave handles an explicit, consensual participant departure. Unlike detach
// (which preserves the participant slot for reconnection after a connection
// drop), Leave removes the participant permanently and closes the room —
// dropping the lone remaining participant — unless more than one connected
// participant remains.
func (h *Hub) Leave(roomID, participantToken string) error {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil {
		return ErrNotFound
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil {
		return ErrUnauthenticated
	}

	for ticketHash, ticket := range state.tickets {
		if ticket.participantID == member.id {
			delete(state.tickets, ticketHash)
		}
	}
	for requestID, record := range state.requests {
		if record.participantID == member.id && record.request.Status == "pending" {
			record.request.Status = "rejected"
			state.requests[requestID] = record
		}
	}
	member.connected = false
	member.close()
	delete(state.participants, member.id)

	connectedRemaining := make([]*participant, 0, len(state.participants))
	for _, other := range state.participants {
		if other.connected {
			connectedRemaining = append(connectedRemaining, other)
		}
	}

	if len(connectedRemaining) <= 1 {
		for _, other := range state.participants {
			if other.connected {
				other.connected = false
				other.enqueue(Message{Type: "peer_status", Status: "left", ParticipantID: member.id})
				if !other.enqueue(Message{Type: "peer_status", Status: "room_closed", ParticipantID: other.id}) {
					other.close()
				}
			} else {
				other.close()
			}
		}
		delete(h.codes, state.codeHash)
		delete(h.rooms, roomID)
		return nil
	}

	if member.id == state.hostID {
		nextHostID := connectedRemaining[0].id
		for _, other := range connectedRemaining[1:] {
			if other.id < nextHostID {
				nextHostID = other.id
			}
		}
		state.hostID = nextHostID
	}
	for _, other := range connectedRemaining {
		other.enqueue(Message{Type: "peer_status", Status: "left", ParticipantID: member.id})
	}
	return nil
}

func (h *Hub) RemoveParticipant(roomID, participantToken, participantID string) error {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return ErrNotFound
	}
	host := h.findParticipantLocked(state, participantToken)
	if host == nil || host.id != state.hostID {
		return ErrUnauthenticated
	}
	member := state.participants[participantID]
	if member == nil || participantID == state.hostID || !member.connected {
		return ErrPeerUnavailable
	}

	for ticketHash, ticket := range state.tickets {
		if ticket.participantID == participantID {
			delete(state.tickets, ticketHash)
		}
	}
	for requestID, record := range state.requests {
		if record.participantID == participantID && record.request.Status == "pending" {
			record.request.Status = "rejected"
			state.requests[requestID] = record
		}
	}
	member.connected = false
	if !member.enqueue(Message{Type: "peer_status", Status: "removed", ParticipantID: participantID}) {
		member.close()
	}
	delete(state.participants, participantID)
	for _, other := range state.participants {
		if other.connected {
			other.enqueue(Message{Type: "peer_status", Status: "disconnected", ParticipantID: participantID})
		}
	}
	return nil
}

func (h *Hub) RequestJoin(code, pin string) (JoinRequest, string, string, error) {
	return h.RequestJoinWithName(code, pin, "")
}

func (h *Hub) RequestJoinWithName(code, pin, requesterName string) (JoinRequest, string, string, error) {
	now := h.now().UTC()
	code = trimCode(code)
	requesterName = sanitizeDisplayName(requesterName)
	h.mu.Lock()
	h.pruneLocked(now)
	roomID := h.codes[capabilities.HashToken(code)]
	state := h.rooms[roomID]
	if state == nil || state.linkBinding || !now.Before(state.room.ExpiresAt) {
		h.mu.Unlock()
		return JoinRequest{}, "", "", ErrNotFound
	}
	pinHash := state.pinHash
	h.mu.Unlock()

	pinVerified := false
	if pinHash != "" {
		if pin == "" {
			return JoinRequest{}, "", "", ErrPINRequired
		}
		matches, err := access.VerifyPIN(pin, pinHash)
		if err != nil {
			return JoinRequest{}, "", "", fmt.Errorf("rooms: verify PIN: %w", err)
		}
		if !matches {
			return JoinRequest{}, "", "", ErrInvalidPIN
		}
		pinVerified = true
	}

	now = h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state = h.rooms[roomID]
	if state == nil || state.linkBinding || !now.Before(state.room.ExpiresAt) {
		return JoinRequest{}, "", "", ErrNotFound
	}
	if state.pinHash != pinHash {
		return JoinRequest{}, "", "", ErrPINChanged
	}
	return h.newJoinLocked(state, now, nil, requesterName, pinVerified)
}

func (h *Hub) RequestRejoin(roomID, participantToken string) (JoinRequest, string, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return JoinRequest{}, "", ErrNotFound
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil || !member.approved || !member.hasJoined || member.connected {
		return JoinRequest{}, "", ErrUnauthenticated
	}
	// Returning members who were already approved in this room rejoin without re-approval.
	member.rejoinApproved = true
	request, statusToken, _, err := h.newJoinLocked(state, now, member, "", false)
	if err != nil {
		return JoinRequest{}, "", err
	}
	record := state.requests[request.ID]
	record.request.Status = "approved"
	state.requests[request.ID] = record
	return record.request, statusToken, nil
}

func (h *Hub) newJoinLocked(state *roomState, now time.Time, existing *participant, requesterName string, pinVerified bool) (JoinRequest, string, string, error) {
	pending := 0
	for _, record := range state.requests {
		if record.request.Status == "pending" && now.Before(record.request.ExpiresAt) {
			pending++
		}
	}
	if pending >= maxPendingJoins {
		return JoinRequest{}, "", "", ErrCapacity
	}
	participantID := ""
	var participantToken string
	var participantHash [32]byte
	if existing != nil {
		participantID = existing.id
	} else {
		if len(state.participants) >= maxParticipants {
			return JoinRequest{}, "", "", ErrCapacity
		}
		var err error
		participantID, err = id.New("par")
		if err != nil {
			return JoinRequest{}, "", "", err
		}
		participantToken, participantHash, err = capabilities.GenerateToken()
		if err != nil {
			return JoinRequest{}, "", "", err
		}
	}
	requestID, err := id.New("jrn")
	if err != nil {
		return JoinRequest{}, "", "", err
	}
	statusToken, statusHash, err := capabilities.GenerateToken()
	if err != nil {
		return JoinRequest{}, "", "", err
	}
	expiresAt := now.Add(2 * time.Minute)
	if state.room.ExpiresAt.Before(expiresAt) {
		expiresAt = state.room.ExpiresAt
	}
	request := JoinRequest{
		ID:            requestID,
		RoomID:        state.room.ID,
		Status:        "pending",
		Mode:          state.mode,
		RequesterName: requesterName,
		CreatedAt:     now,
		ExpiresAt:     expiresAt,
	}
	if existing == nil {
		autoApprove := false
		if state.active && pinVerified {
			// A correct room PIN replaces sender approval.
			autoApprove = true
			request.Status = "approved"
		} else if state.active && state.mode == "quick_send" {
			connectedGuests := 0
			for _, member := range state.participants {
				if member.id != state.hostID && member.connected {
					connectedGuests++
				}
			}
			if connectedGuests == 0 {
				autoApprove = true
				request.Status = "approved"
			}
		} else if state.active && state.autoApproveFirst {
			approvedGuests := 0
			for _, member := range state.participants {
				if member.id != state.hostID && member.approved {
					approvedGuests++
				}
			}
			if approvedGuests == 0 {
				autoApprove = true
				request.Status = "approved"
				state.autoApproveFirst = false
			}
		}
		state.participants[participantID] = &participant{
			id:             participantID,
			tokenHash:      participantHash,
			approved:       autoApprove,
			rejoinApproved: autoApprove,
			outbound:       make(chan Message, outboundBuffer),
			done:           make(chan struct{}),
		}
	}
	state.requests[requestID] = joinRecord{request: request, participantID: participantID, statusHash: statusHash}
	return request, statusToken, participantToken, nil
}

func (h *Hub) GetJoinStatus(requestID, statusToken string) (JoinRequest, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	for _, state := range h.rooms {
		record, ok := state.requests[requestID]
		if !ok {
			continue
		}
		if capabilities.HashToken(statusToken) != record.statusHash {
			return JoinRequest{}, ErrUnauthenticated
		}
		if record.request.Status == "pending" && !now.Before(record.request.ExpiresAt) {
			record.request.Status = "expired"
			state.requests[requestID] = record
		}
		req := record.request
		if state.mode != "" {
			req.Mode = state.mode
		}
		return req, nil
	}
	return JoinRequest{}, ErrJoinNotFound
}

func (h *Hub) ListPending(roomID, participantToken string) ([]JoinRequest, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil {
		return nil, ErrNotFound
	}
	approver := h.findParticipantLocked(state, participantToken)
	if approver == nil || !approver.approved || (state.active && !approver.connected) ||
		(!state.active && approver.id != state.hostID) {
		return nil, ErrUnauthenticated
	}
	result := make([]JoinRequest, 0)
	for id, record := range state.requests {
		if record.request.Status == "pending" && !now.Before(record.request.ExpiresAt) {
			record.request.Status = "expired"
			state.requests[id] = record
		}
		if record.request.Status == "pending" {
			result = append(result, record.request)
		}
	}
	return result, nil
}

func (h *Hub) DecideJoin(roomID, requestID, participantToken string, approve bool) (JoinRequest, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil {
		return JoinRequest{}, ErrNotFound
	}
	approver := h.findParticipantLocked(state, participantToken)
	if approver == nil || !approver.approved || (state.active && !approver.connected) ||
		(!state.active && approver.id != state.hostID) {
		return JoinRequest{}, ErrUnauthenticated
	}
	record, ok := state.requests[requestID]
	if !ok || record.request.Status != "pending" {
		return JoinRequest{}, ErrJoinNotFound
	}
	if !now.Before(record.request.ExpiresAt) {
		record.request.Status = "expired"
		state.requests[requestID] = record
		return record.request, ErrJoinConflict
	}
	member := state.participants[record.participantID]
	if member == nil {
		return JoinRequest{}, ErrJoinNotFound
	}
	if approve {
		record.request.Status = "approved"
		member.approved = true
		member.rejoinApproved = true
		state.active = true
		state.room.ExpiresAt = now.Add(h.roomLifetime)
	} else {
		record.request.Status = "rejected"
		if !member.hasJoined {
			delete(state.participants, member.id)
		}
	}
	state.requests[requestID] = record
	return record.request, nil
}

func (h *Hub) ListParticipants(roomID, participantToken string) ([]ParticipantInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.rooms[roomID]
	if state == nil {
		return nil, ErrNotFound
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil || !member.approved {
		return nil, ErrUnauthenticated
	}
	participants := make([]ParticipantInfo, 0, len(state.participants))
	for _, candidate := range state.participants {
		if candidate.connected {
			participants = append(participants, ParticipantInfo{ID: candidate.id})
		}
	}
	return participants, nil
}

func (h *Hub) GetRoom(roomID, participantToken string) (Room, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return Room{}, ErrNotFound
	}
	if !state.active {
		return Room{}, ErrInactive
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil || !member.approved {
		return Room{}, ErrUnauthenticated
	}
	room := state.room
	room.Code = ""
	return room, nil
}

func (h *Hub) IssueTicket(roomID, participantToken string) (Ticket, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return Ticket{}, ErrNotFound
	}
	if !state.active {
		return Ticket{}, ErrInactive
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil || !member.approved {
		return Ticket{}, ErrUnauthenticated
	}
	if member.connected {
		return Ticket{}, ErrAlreadyConnected
	}
	ticketCount := 0
	for _, ticket := range state.tickets {
		if ticket.participantID == member.id && now.Before(ticket.expiresAt) {
			ticketCount++
		}
	}
	if ticketCount >= maxTicketsPerPeer {
		return Ticket{}, ErrCapacity
	}
	token, hash, err := capabilities.GenerateToken()
	if err != nil {
		return Ticket{}, err
	}
	expiresAt := now.Add(h.ticketLifetime)
	if state.room.ExpiresAt.Before(expiresAt) {
		expiresAt = state.room.ExpiresAt
	}
	state.tickets[hash] = ticketRecord{participantID: member.id, expiresAt: expiresAt}
	return Ticket{Token: token, ExpiresAt: expiresAt}, nil
}

func (h *Hub) join(roomID, token string) (*peer, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return nil, ErrNotFound
	}
	hash := capabilities.HashToken(token)
	record, ok := state.tickets[hash]
	if !ok || !now.Before(record.expiresAt) {
		return nil, ErrUnauthenticated
	}
	member := state.participants[record.participantID]
	if member == nil || !member.approved || member.connected {
		return nil, ErrUnauthenticated
	}
	delete(state.tickets, hash)
	member.connected = true
	member.hasJoined = true
	member.rejoinApproved = true
	p := &peer{roomID: roomID, participantID: member.id, participant: member}
	member.enqueue(Message{Type: "peer_status", Status: "joined", ParticipantID: member.id})
	for _, other := range state.participants {
		if other.id == member.id || !other.connected {
			continue
		}
		member.enqueue(Message{Type: "peer_status", Status: "joined", ParticipantID: other.id})
		other.enqueue(Message{Type: "peer_status", Status: "joined", ParticipantID: member.id})
	}
	return p, nil
}

func (h *Hub) forward(peer *peer, message Message) error {
	if message.From != "" || message.To == "" || message.ParticipantID != "" || message.Status != "" ||
		message.Type == "peer_status" || message.Type == "authenticate" || message.Type == "" {
		return ErrInvalidSignal
	}
	switch message.Type {
	case "offer", "answer":
		if message.SDP == "" || len(message.SDP) > 12<<10 || message.Candidate != nil || message.Relay != nil {
			return ErrInvalidSignal
		}
	case "candidate":
		if message.SDP != "" || message.Candidate == nil || len(message.Candidate.Candidate) > 2048 || message.Relay != nil {
			return ErrInvalidSignal
		}
	case "relay_offer", "relay_ack":
		if message.SDP != "" || message.Candidate != nil || message.Relay == nil ||
			!validTransferID(message.Relay.TransferID) || len(message.Relay.Name) > 255 ||
			len(message.Relay.ContentType) > 128 || len(message.Relay.SHA256) > 128 ||
			message.Relay.Size < 0 || message.Relay.Size > maxRelayFileBytes || message.Relay.Offset < 0 {
			return ErrInvalidSignal
		}
	default:
		return ErrInvalidSignal
	}
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.rooms[peer.roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return ErrInactive
	}
	sender := state.participants[peer.participantID]
	target := state.participants[message.To]
	if sender != peer.participant || !sender.connected || target == nil || !target.connected {
		return ErrPeerUnavailable
	}
	if now.Sub(sender.windowFrom) >= time.Minute || sender.windowFrom.IsZero() {
		sender.windowFrom = now
		sender.windowUses = 0
	}
	sender.windowUses++
	if sender.windowUses > maxMessagesMinute {
		return ErrMessageLimit
	}
	message.From = sender.id
	if !target.enqueue(message) {
		return ErrBackpressure
	}
	return nil
}

func (h *Hub) detach(peer *peer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.rooms[peer.roomID]
	if state == nil {
		peer.participant.close()
		return
	}
	member := state.participants[peer.participantID]
	if member != peer.participant {
		peer.participant.close()
		return
	}
	member.connected = false
	member.rejoinApproved = true
	member.upgradeReconnect = false
	member.close()
	member.closeOnce = sync.Once{}
	member.outbound = make(chan Message, outboundBuffer)
	member.done = make(chan struct{})
	for _, other := range state.participants {
		if other.connected {
			other.enqueue(Message{Type: "peer_status", Status: "disconnected", ParticipantID: member.id})
		}
	}
}

func (h *Hub) pruneLocked(now time.Time) {
	for id, state := range h.rooms {
		if !now.Before(state.room.ExpiresAt) {
			h.deleteRoomLocked(id, state)
			continue
		}
		for hash, ticket := range state.tickets {
			if !now.Before(ticket.expiresAt) {
				delete(state.tickets, hash)
			}
		}
		for requestID, record := range state.requests {
			if record.request.Status != "pending" || now.Before(record.request.ExpiresAt) {
				continue
			}
			record.request.Status = "expired"
			state.requests[requestID] = record
			member := state.participants[record.participantID]
			if member != nil && !member.hasJoined {
				member.close()
				delete(state.participants, member.id)
			}
		}
	}
}

func (h *Hub) deleteRoomLocked(id string, state *roomState) {
	h.closeRoomRelaysLocked(id)
	for _, member := range state.participants {
		member.close()
	}
	delete(h.codes, state.codeHash)
	delete(h.rooms, id)
}

func connectedCountLocked(state *roomState) int {
	count := 0
	for _, member := range state.participants {
		if member.connected {
			count++
		}
	}
	return count
}

func (h *Hub) findParticipantLocked(state *roomState, token string) *participant {
	hash := capabilities.HashToken(token)
	for _, member := range state.participants {
		if member.tokenHash == hash {
			return member
		}
	}
	return nil
}

func (p *participant) enqueue(message Message) bool {
	select {
	case <-p.done:
		return false
	default:
	}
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

func cryptographicCode() (int, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		return 0, err
	}
	return int(n.Int64()) + 100000, nil
}

func trimCode(code string) string {
	if len(code) != 6 {
		return ""
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return code
}

func sanitizeDisplayName(raw string) string {
	cleaned := make([]rune, 0, 48)
	for _, r := range raw {
		if r < 32 || r == 127 {
			continue
		}
		cleaned = append(cleaned, r)
		if len(cleaned) >= 48 {
			break
		}
	}
	return strings.TrimSpace(string(cleaned))
}
