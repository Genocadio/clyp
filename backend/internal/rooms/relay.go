package rooms

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxRelaysPerRoom  = 6
	maxRelayFileBytes = 10 << 30 // 10 GiB
	relayJoinWait     = 35 * time.Second
	relayAppearWait   = 15 * time.Second
	relayCopyBufBytes = 64 << 10 // 64 KiB
)

type RelayMeta struct {
	TransferID  string `json:"transfer_id"`
	Name        string `json:"name,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	Offset      int64  `json:"offset,omitempty"`
	Status      string `json:"status,omitempty"`
}

type relayStream struct {
	key           string
	roomID        string
	transferID    string
	senderID      string
	targetID      string
	size          int64
	pr            *io.PipeReader
	pw            *io.PipeWriter
	readerJoined  chan struct{}
	readerClaimed bool
	done          chan struct{}
	closeOnce     sync.Once
}

func (s *relayStream) abort(err error) {
	s.closeOnce.Do(func() {
		_ = s.pw.CloseWithError(err)
		_ = s.pr.CloseWithError(err)
		close(s.done)
	})
}

func (s *relayStream) finish() {
	s.closeOnce.Do(func() {
		_ = s.pw.Close()
		close(s.done)
	})
}

func relayKey(roomID, transferID string) string {
	return roomID + ":" + transferID
}

func validTransferID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func (h *Hub) closeRoomRelaysLocked(roomID string) {
	for key, stream := range h.relays {
		if stream.roomID == roomID {
			stream.abort(ErrInactive)
			delete(h.relays, key)
		}
	}
	for key, waiter := range h.relayWaiters {
		if strings.HasPrefix(key, roomID+":") {
			close(waiter)
			delete(h.relayWaiters, key)
		}
	}
}

func (h *Hub) removeRelay(key string, stream *relayStream) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if current, ok := h.relays[key]; ok && current == stream {
		delete(h.relays, key)
	}
}

func clearHTTPDeadlines(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
}

// ServeRelayUpload accepts a streaming PUT body from an authenticated room
// participant and pipes it directly (zero-disk) to the target participant's
// ServeRelayDownload HTTP/2 response.
func (h *Hub) ServeRelayUpload(w http.ResponseWriter, r *http.Request, roomID, transferID, participantToken string) {
	if !validTransferID(transferID) {
		http.Error(w, "invalid transfer id", http.StatusBadRequest)
		return
	}
	targetID := strings.TrimSpace(r.URL.Query().Get("to"))
	if targetID == "" {
		http.Error(w, "missing target participant", http.StatusBadRequest)
		return
	}

	declaredSize := r.ContentLength
	if rawSize := strings.TrimSpace(r.URL.Query().Get("size")); rawSize != "" {
		if parsed, err := strconv.ParseInt(rawSize, 10, 64); err == nil && parsed >= 0 {
			declaredSize = parsed
		}
	}
	if declaredSize > maxRelayFileBytes {
		http.Error(w, "file exceeds relay size limit", http.StatusRequestEntityTooLarge)
		return
	}

	now := h.now().UTC()
	h.mu.Lock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		h.mu.Unlock()
		http.Error(w, "room unavailable", http.StatusNotFound)
		return
	}
	if !state.active {
		h.mu.Unlock()
		http.Error(w, "room inactive", http.StatusGone)
		return
	}
	sender := h.findParticipantLocked(state, participantToken)
	if sender == nil || !sender.approved {
		h.mu.Unlock()
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	target := state.participants[targetID]
	if target == nil || !target.approved || target.id == sender.id {
		h.mu.Unlock()
		http.Error(w, "target unavailable", http.StatusConflict)
		return
	}

	activeForRoom := 0
	for _, existing := range h.relays {
		if existing.roomID == roomID {
			activeForRoom++
		}
	}
	key := relayKey(roomID, transferID)
	if activeForRoom >= maxRelaysPerRoom {
		h.mu.Unlock()
		http.Error(w, "too many active relays", http.StatusTooManyRequests)
		return
	}
	if _, exists := h.relays[key]; exists {
		h.mu.Unlock()
		http.Error(w, "transfer already active", http.StatusConflict)
		return
	}

	pr, pw := io.Pipe()
	stream := &relayStream{
		key:          key,
		roomID:       roomID,
		transferID:   transferID,
		senderID:     sender.id,
		targetID:     target.id,
		size:         declaredSize,
		pr:           pr,
		pw:           pw,
		readerJoined: make(chan struct{}),
		done:         make(chan struct{}),
	}
	h.relays[key] = stream
	if waiter, ok := h.relayWaiters[key]; ok {
		close(waiter)
		delete(h.relayWaiters, key)
	}
	h.mu.Unlock()

	defer h.removeRelay(key, stream)
	clearHTTPDeadlines(w)

	// Wait for the receiver to attach to GET /relay/{transferID}.
	joinTimer := time.NewTimer(relayJoinWait)
	select {
	case <-stream.readerJoined:
		joinTimer.Stop()
	case <-r.Context().Done():
		joinTimer.Stop()
		stream.abort(r.Context().Err())
		return
	case <-stream.done:
		joinTimer.Stop()
		http.Error(w, "relay closed", http.StatusGone)
		return
	case <-joinTimer.C:
		stream.abort(errors.New("receiver did not connect in time"))
		http.Error(w, "receiver timeout", http.StatusGatewayTimeout)
		return
	}

	// Cancel the pipe if the upload context drops.
	ctxDone := make(chan struct{})
	go func() {
		select {
		case <-r.Context().Done():
			stream.abort(r.Context().Err())
		case <-ctxDone:
		}
	}()

	limitedBody := io.LimitReader(r.Body, maxRelayFileBytes+1)
	buf := make([]byte, relayCopyBufBytes)
	written, copyErr := io.CopyBuffer(stream.pw, limitedBody, buf)
	close(ctxDone)

	if copyErr != nil {
		stream.abort(copyErr)
		if r.Context().Err() == nil {
			http.Error(w, "relay stream interrupted", http.StatusBadGateway)
		}
		return
	}
	if written > maxRelayFileBytes {
		stream.abort(errors.New("relay exceeded size limit"))
		http.Error(w, "file exceeds relay size limit", http.StatusRequestEntityTooLarge)
		return
	}

	stream.finish()
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// ServeRelayDownload streams the piped bytes from ServeRelayUpload directly to
// the intended room participant without buffering to disk.
func (h *Hub) ServeRelayDownload(w http.ResponseWriter, r *http.Request, roomID, transferID, participantToken string) {
	if !validTransferID(transferID) {
		http.Error(w, "invalid transfer id", http.StatusBadRequest)
		return
	}

	now := h.now().UTC()
	h.mu.Lock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		h.mu.Unlock()
		http.Error(w, "room unavailable", http.StatusNotFound)
		return
	}
	if !state.active {
		h.mu.Unlock()
		http.Error(w, "room inactive", http.StatusGone)
		return
	}
	caller := h.findParticipantLocked(state, participantToken)
	if caller == nil || !caller.approved {
		h.mu.Unlock()
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	key := relayKey(roomID, transferID)
	stream := h.relays[key]
	if stream == nil {
		waiter, ok := h.relayWaiters[key]
		if !ok {
			waiter = make(chan struct{})
			h.relayWaiters[key] = waiter
		}
		h.mu.Unlock()

		appearTimer := time.NewTimer(relayAppearWait)
		select {
		case <-waiter:
			appearTimer.Stop()
		case <-r.Context().Done():
			appearTimer.Stop()
			return
		case <-appearTimer.C:
			h.mu.Lock()
			if current, ok := h.relayWaiters[key]; ok && current == waiter {
				delete(h.relayWaiters, key)
			}
			h.mu.Unlock()
			http.Error(w, "relay transfer not found", http.StatusNotFound)
			return
		}

		h.mu.Lock()
		stream = h.relays[key]
	}

	if stream == nil {
		h.mu.Unlock()
		http.Error(w, "relay transfer not found", http.StatusNotFound)
		return
	}
	if stream.targetID != caller.id {
		h.mu.Unlock()
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if stream.readerClaimed {
		h.mu.Unlock()
		http.Error(w, "relay already claimed", http.StatusConflict)
		return
	}
	stream.readerClaimed = true
	close(stream.readerJoined)
	h.mu.Unlock()

	defer func() {
		_ = stream.pr.Close()
		h.removeRelay(key, stream)
	}()
	clearHTTPDeadlines(w)

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	if stream.size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(stream.size, 10))
	}
	w.WriteHeader(http.StatusOK)

	flusher, canFlush := w.(http.Flusher)
	if canFlush {
		flusher.Flush()
	}

	buf := make([]byte, relayCopyBufBytes)
	for {
		n, readErr := stream.pr.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				stream.abort(writeErr)
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr == io.EOF {
			return
		}
		if readErr != nil {
			return
		}
	}
}
