package rooms

// Push delivery of join-request changes, replacing HTTP polling:
//   - connected, approved members get the room's pending list ("join_requests")
//     on their signaling socket whenever it changes, and once when they attach;
//   - a joiner waiting for approval watches its own request over a separate
//     socket (ServeJoinEvents), authenticated with the request's status token.
// Every status write goes through putRequestLocked, so no change is missed.

import (
	"time"

	"clyp.app/backend/internal/capabilities"
)

// joinEvent is one update for a watcher: the request's new state, or Gone when
// the room (and with it the request) no longer exists.
type joinEvent struct {
	Request JoinRequest
	Gone    bool
}

type joinWatcher struct {
	events chan joinEvent
}

// pendingEvent is the room's current pending list, or Gone when the room was removed.
type pendingEvent struct {
	Requests []JoinRequest
	Gone     bool
}

type pendingWatcher struct {
	events chan pendingEvent
}

// putRequestLocked stores a join record and, when its status changed, tells
// the request's watchers and pushes the room's pending list to its members.
func (h *Hub) putRequestLocked(state *roomState, requestID string, record joinRecord) {
	previous, existed := state.requests[requestID]
	state.requests[requestID] = record
	if existed && previous.request.Status == record.request.Status {
		return
	}
	h.notifyWatchersLocked(requestID, joinEvent{Request: requestForClient(state, record)})
	h.broadcastPendingLocked(state)
}

func requestForClient(state *roomState, record joinRecord) JoinRequest {
	request := record.request
	if state.mode != "" {
		request.Mode = state.mode
	}
	return request
}

func (h *Hub) notifyWatchersLocked(requestID string, event joinEvent) {
	for watcher := range h.joinWatchers[requestID] {
		// Keep only the newest event: a slow reader needs the current state, not history.
		select {
		case <-watcher.events:
		default:
		}
		watcher.events <- event
	}
}

// pendingLocked lists the requests still waiting for a decision.
func pendingLocked(state *roomState, now time.Time) []JoinRequest {
	pending := make([]JoinRequest, 0)
	for _, record := range state.requests {
		if record.request.Status == "pending" && now.Before(record.request.ExpiresAt) {
			pending = append(pending, record.request)
		}
	}
	return pending
}

// broadcastPendingLocked pushes the pending list to every member who may
// decide on it (approved and connected, as ListPending requires).
func (h *Hub) broadcastPendingLocked(state *roomState) {
	pending := pendingLocked(state, h.now().UTC())
	for _, member := range state.participants {
		if member.approved && member.connected {
			member.enqueue(Message{Type: "join_requests", Requests: pending})
		}
	}
	h.notifyPendingWatchersLocked(state.room.ID, pendingEvent{Requests: pending})
}

func (h *Hub) notifyPendingWatchersLocked(roomID string, event pendingEvent) {
	for watcher := range h.pendingWatchers[roomID] {
		select {
		case <-watcher.events:
		default:
		}
		watcher.events <- event
	}
}

// roomGoneLocked tells watchers of a removed room's requests that it is gone.
func (h *Hub) roomGoneLocked(state *roomState) {
	for requestID := range state.requests {
		h.notifyWatchersLocked(requestID, joinEvent{Gone: true})
	}
	h.notifyPendingWatchersLocked(state.room.ID, pendingEvent{Gone: true})
}

// scheduleJoinExpiry makes an unanswered request expire on time even when no
// other activity would run pruneLocked, so watchers and approvers hear of it.
func (h *Hub) scheduleJoinExpiry(roomID string, expiresAt time.Time) {
	delay := time.Until(expiresAt) + 50*time.Millisecond
	time.AfterFunc(delay, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.rooms[roomID]; ok {
			h.pruneLocked(h.now().UTC())
		}
	})
}

// watchJoin authenticates a watcher with the status token and returns the
// request's current state and a channel for later changes.
func (h *Hub) watchJoin(requestID, statusToken string) (JoinRequest, *joinWatcher, error) {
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
			return JoinRequest{}, nil, ErrUnauthenticated
		}
		if record.request.Status == "pending" && !now.Before(record.request.ExpiresAt) {
			record.request.Status = "expired"
			h.putRequestLocked(state, requestID, record)
		}
		watchers := h.joinWatchers[requestID]
		if len(watchers) >= maxWatchersPerJoin {
			return JoinRequest{}, nil, ErrCapacity
		}
		if watchers == nil {
			watchers = map[*joinWatcher]struct{}{}
			h.joinWatchers[requestID] = watchers
		}
		watcher := &joinWatcher{events: make(chan joinEvent, 1)}
		watchers[watcher] = struct{}{}
		return requestForClient(state, record), watcher, nil
	}
	return JoinRequest{}, nil, ErrJoinNotFound
}

// watchPending authorizes like ListPending (the host before activation, an
// approved connected member after) and returns the pending list and a channel
// for later changes. It also arranges for the room's expiry to be noticed on
// time, since nothing else may touch the hub while a reservation sits idle.
func (h *Hub) watchPending(roomID, participantToken string) ([]JoinRequest, *pendingWatcher, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil {
		return nil, nil, ErrNotFound
	}
	approver := h.findParticipantLocked(state, participantToken)
	if approver == nil || !approver.approved || (state.active && !approver.connected) ||
		(!state.active && approver.id != state.hostID) {
		return nil, nil, ErrUnauthenticated
	}
	watchers := h.pendingWatchers[roomID]
	if len(watchers) >= maxWatchersPerJoin {
		return nil, nil, ErrCapacity
	}
	if watchers == nil {
		watchers = map[*pendingWatcher]struct{}{}
		h.pendingWatchers[roomID] = watchers
	}
	watcher := &pendingWatcher{events: make(chan pendingEvent, 1)}
	watchers[watcher] = struct{}{}
	h.scheduleRoomExpiry(roomID, state.room.ExpiresAt)
	return pendingLocked(state, now), watcher, nil
}

// scheduleRoomExpiry prunes the room when it expires, and re-arms itself if
// the room's lifetime was extended while someone still watches it.
func (h *Hub) scheduleRoomExpiry(roomID string, expiresAt time.Time) {
	time.AfterFunc(time.Until(expiresAt)+50*time.Millisecond, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		state := h.rooms[roomID]
		if state == nil {
			return
		}
		h.pruneLocked(h.now().UTC())
		if state = h.rooms[roomID]; state != nil && len(h.pendingWatchers[roomID]) > 0 {
			h.scheduleRoomExpiry(roomID, state.room.ExpiresAt)
		}
	})
}

func (h *Hub) unwatchPending(roomID string, watcher *pendingWatcher) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.pendingWatchers[roomID], watcher)
	if len(h.pendingWatchers[roomID]) == 0 {
		delete(h.pendingWatchers, roomID)
	}
}

func (h *Hub) unwatchJoin(requestID string, watcher *joinWatcher) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.joinWatchers[requestID], watcher)
	if len(h.joinWatchers[requestID]) == 0 {
		delete(h.joinWatchers, requestID)
	}
}

// maxWatchersPerJoin bounds sockets per request (one tab, plus reconnect overlap).
const maxWatchersPerJoin = 4

func terminalJoinStatus(status string) bool {
	return status == "approved" || status == "rejected" || status == "expired"
}
