package rooms

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxRelaysPerRoom  = 6
	maxRelayFileBytes = 10 << 30 // 10 GiB
	relayJoinWait     = 20 * time.Second
	relayAppearWait   = 15 * time.Second
	relayStallTimeout = 15 * time.Second
	// relayWindowBytes is the memory a relay holds behind a slow reader. A
	// reader that drops can rejoin at any offset still inside this window.
	//
	// The window is also the most the sender may run ahead. A small window
	// stops the sender at every fill and caps throughput on a long link, so it
	// is sized to cover a slow round trip. Six relays per room bound the cost.
	relayWindowBytes  = 1 << 20
	relayCopyBufBytes = 256 << 10 // 256 KiB between the upload and the download
)

var (
	errRelayStalled      = errors.New("relay stalled: no bytes moved in time")
	errRelayOffsetGone   = errors.New("relay offset already sent")
	errRelayOffsetFuture = errors.New("relay offset is ahead of the sender")
	errRelayReaderBusy   = errors.New("relay reader already attached")
)

// RelayMeta is the relay offer the sender sends to the receiver.
type RelayMeta struct {
	TransferID  string `json:"transfer_id"`
	Name        string `json:"name,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	Offset      int64  `json:"offset,omitempty"`
	Status      string `json:"status,omitempty"`
	// Sealed holds name, content type and SHA-256 encrypted end to end; the
	// plain fields are then empty, so the server never learns them.
	Sealed string `json:"sealed,omitempty"`
}

// RelayStatus is the state of one live relay transfer. Both peers can read it
// before they resume, so they agree on one byte offset.
type RelayStatus struct {
	TransferID string `json:"transfer_id"`
	Status     string `json:"status"`
	Offset     int64  `json:"offset"`
	Read       int64  `json:"read"`
	Written    int64  `json:"written"`
	Size       int64  `json:"size"`
}

type TransferTelemetry struct {
	Event        string `json:"event"`
	Mode         string `json:"mode"`
	TransferID   string `json:"transfer_id,omitempty"`
	PeerID       string `json:"peer_id,omitempty"`
	Size         int64  `json:"size,omitempty"`
	Bytes        int64  `json:"bytes,omitempty"`
	ResumeOffset int64  `json:"resume_offset,omitempty"`
	DurationMs   int64  `json:"duration_ms,omitempty"`
	Reason       string `json:"reason,omitempty"`
	// Timings that are not part of DurationMs, so MB/s reflects the link:
	// the sender's whole-file hash before sending, and on the receiver the
	// final check and the time spent waiting on storage writes.
	HashMs   int64 `json:"hash_ms,omitempty"`
	VerifyMs int64 `json:"verify_ms,omitempty"`
	WriteMs  int64 `json:"write_ms,omitempty"`
	// Channels is how many DataChannels carried the file; ChunkBytes the
	// message size it ended with. Device is "mobile" or "desktop"; Cores the
	// browser's hardwareConcurrency. All for comparing routes and devices.
	Channels   int64  `json:"channels,omitempty"`
	ChunkBytes int64  `json:"chunk_bytes,omitempty"`
	Device     string `json:"device,omitempty"`
	Cores      int64  `json:"cores,omitempty"`
}

func mbPerSec(bytes int64, durationMs int64) float64 {
	if bytes <= 0 || durationMs <= 0 {
		return 0
	}
	mb := float64(bytes) / (1024 * 1024)
	secs := float64(durationMs) / 1000
	return math.Round((mb/secs)*100) / 100
}

func sanitizeLogField(raw string, maxLen int) string {
	cleaned := make([]rune, 0, min(len(raw), maxLen))
	for _, r := range raw {
		if r < 32 || r == 127 {
			continue
		}
		cleaned = append(cleaned, r)
		if len(cleaned) >= maxLen {
			break
		}
	}
	return strings.TrimSpace(string(cleaned))
}

func (h *Hub) logTransferTelemetry(p *peer, t *TransferTelemetry) {
	if p == nil || t == nil {
		return
	}
	event := sanitizeLogField(t.Event, 32)
	mode := sanitizeLogField(t.Mode, 32)
	if event == "" || mode == "" {
		return
	}
	attrs := []any{
		"source", "client",
		"event", event,
		"mode", mode,
		"room_id", p.roomID,
		"participant_id", p.participantID,
	}
	if t.PeerID != "" {
		attrs = append(attrs, "peer_id", sanitizeLogField(t.PeerID, 64))
	}
	if t.TransferID != "" {
		attrs = append(attrs, "transfer_id", sanitizeLogField(t.TransferID, 128))
	}
	if t.Size > 0 {
		attrs = append(attrs, "size", t.Size)
	}
	if t.Bytes > 0 {
		attrs = append(attrs, "bytes", t.Bytes)
	}
	if t.ResumeOffset > 0 {
		attrs = append(attrs, "resume_offset", t.ResumeOffset)
	}
	if t.DurationMs > 0 {
		attrs = append(attrs, "duration_ms", t.DurationMs)
		if speed := mbPerSec(t.Bytes, t.DurationMs); speed > 0 {
			attrs = append(attrs, "mb_per_sec", speed)
		}
	}
	if t.Reason != "" {
		attrs = append(attrs, "reason", sanitizeLogField(t.Reason, 160))
	}
	for _, field := range []struct {
		name  string
		value int64
		max   int64
	}{
		{"hash_ms", t.HashMs, 24 * 3600 * 1000},
		{"verify_ms", t.VerifyMs, 24 * 3600 * 1000},
		{"write_ms", t.WriteMs, 24 * 3600 * 1000},
		{"channels", t.Channels, 64},
		{"chunk_bytes", t.ChunkBytes, 16 << 20},
		{"cores", t.Cores, 1024},
	} {
		if field.value > 0 && field.value <= field.max {
			attrs = append(attrs, field.name, field.value)
		}
	}
	if device := sanitizeLogField(t.Device, 16); device == "mobile" || device == "desktop" {
		attrs = append(attrs, "device", device)
	}

	switch event {
	case "failed":
		slog.Error("transfer_event", attrs...)
	case "fallback", "paused":
		slog.Warn("transfer_event", attrs...)
	default:
		slog.Info("transfer_event", attrs...)
	}
}

// relayStream keeps the tail of one upload in a fixed-size ring buffer. The
// sender never has to wait for a receiver to exist, and a receiver that drops
// can rejoin at any offset that is still in the window. Nothing touches disk.
type relayStream struct {
	key        string
	roomID     string
	transferID string
	senderID   string
	targetID   string
	// offset is the sender's resume point. The stream carries only bytes after it.
	offset int64
	// size is the number of bytes the sender will send after offset.
	size int64

	mu      sync.Mutex
	changed chan struct{}
	buf     []byte
	// start is the absolute file offset of the next unread byte.
	start    int64
	fill     int
	written  int64
	readerOn bool
	// discardAll is set when the receiver already holds the whole file.
	discardAll bool
	closed     bool
	err        error
	handlers   int

	readerJoined chan struct{}
	readerOnce   sync.Once
	done         chan struct{}
	closeOnce    sync.Once
}

func newRelayStream(key, roomID, transferID, senderID, targetID string, offset, size int64) *relayStream {
	return &relayStream{
		key:          key,
		roomID:       roomID,
		transferID:   transferID,
		senderID:     senderID,
		targetID:     targetID,
		offset:       offset,
		size:         size,
		changed:      make(chan struct{}),
		buf:          make([]byte, relayWindowBytes),
		start:        offset,
		written:      offset,
		readerJoined: make(chan struct{}),
		done:         make(chan struct{}),
	}
}

// total returns the full file size when the sender declared one.
func (s *relayStream) total() int64 {
	if s.size <= 0 {
		return 0
	}
	return s.offset + s.size
}

func (s *relayStream) signalLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *relayStream) abort(err error) {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		if s.err == nil {
			s.err = err
		}
		s.closed = true
		s.signalLocked()
		s.mu.Unlock()
		close(s.done)
	})
}

func (s *relayStream) finish() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.signalLocked()
		s.mu.Unlock()
		close(s.done)
	})
}

// attach registers one active HTTP handler. It fails when the stream is gone.
func (s *relayStream) attach() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed && s.fill == 0 {
		return false
	}
	s.handlers++
	return true
}

// detach removes one active handler and reports whether the stream is unused.
func (s *relayStream) detach() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers--
	return s.handlers <= 0
}

// append copies p into the window. It blocks while the window is full, so the
// sender can never run more than relayWindowBytes ahead of the receiver.
func (s *relayStream) append(p []byte) error {
	for len(p) > 0 {
		s.mu.Lock()
		for !s.closed && !s.discardAll && s.fill == len(s.buf) {
			changed := s.changed
			s.mu.Unlock()
			if !waitNotify(changed, relayStallTimeout) {
				s.abort(errRelayStalled)
				return errRelayStalled
			}
			s.mu.Lock()
		}
		if s.closed {
			err := s.err
			s.mu.Unlock()
			if err == nil {
				err = io.ErrClosedPipe
			}
			return err
		}
		if s.discardAll {
			s.written += int64(len(p))
			s.signalLocked()
			s.mu.Unlock()
			return nil
		}
		off := int((s.start + int64(s.fill)) % int64(len(s.buf)))
		n := len(s.buf) - s.fill
		if n > len(p) {
			n = len(p)
		}
		if room := len(s.buf) - off; n > room {
			n = room
		}
		copy(s.buf[off:off+n], p[:n])
		s.fill += n
		s.written += int64(n)
		s.signalLocked()
		s.mu.Unlock()
		p = p[n:]
	}
	return nil
}

// next returns buffered bytes in order. It fails after relayStallTimeout with
// no bytes, so a dead sender cannot hang the receiver.
func (s *relayStream) next(p []byte) (int, error) {
	s.mu.Lock()
	for s.fill == 0 && !s.closed {
		changed := s.changed
		s.mu.Unlock()
		ok := waitNotify(changed, relayStallTimeout)
		s.mu.Lock()
		if !ok && s.fill == 0 && !s.closed {
			s.mu.Unlock()
			return 0, errRelayStalled
		}
	}
	if s.fill == 0 {
		err := s.err
		s.mu.Unlock()
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	off := int(s.start % int64(len(s.buf)))
	n := s.fill
	if n > len(p) {
		n = len(p)
	}
	if room := len(s.buf) - off; n > room {
		n = room
	}
	copy(p[:n], s.buf[off:off+n])
	s.start += int64(n)
	s.fill -= n
	s.signalLocked()
	s.mu.Unlock()
	return n, nil
}

// startRead attaches the receiver at from. A forward jump inside the window is
// allowed: those bytes already reached the receiver. It returns the offset the
// stream will really serve from.
func (s *relayStream) startRead(from int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed && s.fill == 0 {
		return s.start, io.EOF
	}
	if s.readerOn {
		return s.start, errRelayReaderBusy
	}
	total := s.total()
	if total > 0 && from >= total {
		// The receiver already holds the whole file. Drain the upload without
		// keeping any bytes, so the sender finishes fast.
		s.discardAll = true
		s.fill = 0
		s.start = total
		s.written = total
	} else if from < s.start {
		return s.start, errRelayOffsetGone
	} else if from > s.written {
		return s.start, errRelayOffsetFuture
	} else if from > s.start {
		skip := from - s.start
		if skip > int64(s.fill) {
			return s.start, errRelayOffsetFuture
		}
		s.fill -= int(skip)
		s.start = from
	}
	s.readerOn = true
	s.readerOnce.Do(func() { close(s.readerJoined) })
	s.signalLocked()
	return s.start, nil
}

func (s *relayStream) endRead() {
	s.mu.Lock()
	s.readerOn = false
	s.signalLocked()
	s.mu.Unlock()
}

func (s *relayStream) snapshot() RelayStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := "streaming"
	switch {
	case s.closed && s.err != nil:
		status = "failed"
	case s.closed && s.fill == 0:
		status = "done"
	case !s.readerOn:
		status = "waiting"
	}
	return RelayStatus{
		TransferID: s.transferID,
		Status:     status,
		Offset:     s.start,
		Read:       s.start - s.offset,
		Written:    s.written - s.offset,
		Size:       s.size,
	}
}

func waitNotify(ch <-chan struct{}, d time.Duration) bool {
	if d <= 0 {
		<-ch
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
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

// releaseRelay drops one handler and removes the stream when nobody holds it.
func (h *Hub) releaseRelay(key string, stream *relayStream) {
	if !stream.detach() {
		return
	}
	h.removeRelay(key, stream)
}

func clearHTTPDeadlines(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
}

// parseRelayOffset reads a non-negative byte offset from a query parameter.
func parseRelayOffset(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, true
	}
	parsed, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || parsed < 0 {
		return 0, false
	}
	return parsed, true
}

// ServeRelayUpload accepts a streaming PUT body from an authenticated room
// participant and feeds it to a target participant's ServeRelayDownload
// response. The body is buffered in memory, never on disk.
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
	// offset is the resume point: the body holds only bytes after it.
	offset, ok := parseRelayOffset(r.URL.Query().Get("offset"))
	if !ok {
		http.Error(w, "invalid offset", http.StatusBadRequest)
		return
	}

	declaredSize := r.ContentLength
	if rawSize := strings.TrimSpace(r.URL.Query().Get("size")); rawSize != "" {
		if parsed, err := strconv.ParseInt(rawSize, 10, 64); err == nil && parsed >= 0 {
			declaredSize = parsed
		}
	}
	if declaredSize > maxRelayFileBytes || offset+declaredSize > maxRelayFileBytes {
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

	stream := newRelayStream(key, roomID, transferID, sender.id, target.id, offset, declaredSize)
	stream.handlers = 1
	h.relays[key] = stream
	if waiter, ok := h.relayWaiters[key]; ok {
		close(waiter)
		delete(h.relayWaiters, key)
	}
	h.mu.Unlock()

	// A finished upload keeps its buffered tail for a late receiver, so only a
	// failed upload aborts and drops the stream here. The linger goroutine
	// below releases a finished stream once its window is drained or expires.
	completed := false
	defer func() {
		if completed {
			stream.detach()
			return
		}
		stream.abort(errors.New("relay upload ended"))
		h.releaseRelay(key, stream)
	}()
	clearHTTPDeadlines(w)

	// A receiver that never appears must not pin memory forever.
	noReader := time.NewTimer(relayJoinWait)
	defer noReader.Stop()
	go func() {
		select {
		case <-stream.readerJoined:
		case <-stream.done:
		case <-noReader.C:
			stream.abort(errors.New("receiver did not connect in time"))
		}
	}()

	startedAt := time.Now()
	slog.Info("transfer_event",
		"source", "server",
		"event", "relay_started",
		"mode", "http_relay",
		"room_id", roomID,
		"transfer_id", transferID,
		"from", sender.id,
		"to", target.id,
		"size", declaredSize,
		"offset", offset,
	)

	// Cancel the buffer if the upload context drops.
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
	written, copyErr := io.CopyBuffer(relayWriter{stream}, limitedBody, buf)
	close(ctxDone)
	durationMs := time.Since(startedAt).Milliseconds()

	if copyErr != nil {
		stream.abort(copyErr)
		slog.Warn("transfer_event",
			"source", "server",
			"event", "relay_interrupted",
			"mode", "http_relay",
			"room_id", roomID,
			"transfer_id", transferID,
			"from", sender.id,
			"to", target.id,
			"size", declaredSize,
			"bytes", written,
			"duration_ms", durationMs,
			"mb_per_sec", mbPerSec(written, durationMs),
			"reason", copyErr.Error(),
		)
		if r.Context().Err() == nil {
			http.Error(w, "relay stream interrupted", http.StatusBadGateway)
		}
		return
	}
	if written > maxRelayFileBytes {
		stream.abort(errors.New("relay exceeded size limit"))
		slog.Error("transfer_event",
			"source", "server",
			"event", "relay_failed",
			"mode", "http_relay",
			"room_id", roomID,
			"transfer_id", transferID,
			"from", sender.id,
			"to", target.id,
			"bytes", written,
			"reason", "size_limit_exceeded",
		)
		http.Error(w, "file exceeds relay size limit", http.StatusRequestEntityTooLarge)
		return
	}

	stream.finish()
	completed = true
	slog.Info("transfer_event",
		"source", "server",
		"event", "relay_completed",
		"mode", "http_relay",
		"room_id", roomID,
		"transfer_id", transferID,
		"from", sender.id,
		"to", target.id,
		"bytes", written,
		"duration_ms", durationMs,
		"mb_per_sec", mbPerSec(written, durationMs),
	)
	// Keep the buffered tail for a late receiver. A receiver that joins owns the
	// stream and removes it when it finishes draining; otherwise the stream
	// expires after the join window.
	go func() {
		linger := time.NewTimer(relayJoinWait)
		defer linger.Stop()
		select {
		case <-stream.readerJoined:
		case <-linger.C:
			stream.abort(errors.New("relay expired"))
			h.releaseRelay(key, stream)
		}
	}()
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// relayWriter adapts the ring buffer to io.Writer for io.CopyBuffer.
type relayWriter struct{ stream *relayStream }

func (w relayWriter) Write(p []byte) (int, error) {
	if err := w.stream.append(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// ServeRelayStatus reports the live offset of one relay transfer so both peers
// can resume from the same byte.
func (h *Hub) ServeRelayStatus(w http.ResponseWriter, r *http.Request, roomID, transferID, participantToken string) {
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
	caller := h.findParticipantLocked(state, participantToken)
	if caller == nil || !caller.approved {
		h.mu.Unlock()
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	stream := h.relays[relayKey(roomID, transferID)]
	h.mu.Unlock()

	if stream == nil {
		http.Error(w, "relay transfer not found", http.StatusNotFound)
		return
	}
	if stream.senderID != caller.id && stream.targetID != caller.id {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(stream.snapshot()); err != nil {
		slog.Warn("relay status write failed", "room_id", roomID, "transfer_id", transferID, "error", err)
	}
}

// ServeRelayDownload streams the buffered bytes from ServeRelayUpload to the
// intended room participant. A receiver can attach at any offset that is still
// inside the memory window.
func (h *Hub) ServeRelayDownload(w http.ResponseWriter, r *http.Request, roomID, transferID, participantToken string) {
	if !validTransferID(transferID) {
		http.Error(w, "invalid transfer id", http.StatusBadRequest)
		return
	}
	// The receiver asks to resume at an offset. The server serves from it when
	// those bytes are still buffered.
	requestedOffset, ok := parseRelayOffset(r.URL.Query().Get("offset"))
	if !ok {
		http.Error(w, "invalid offset", http.StatusBadRequest)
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
	if !stream.attach() {
		h.mu.Unlock()
		http.Error(w, "relay transfer not found", http.StatusNotFound)
		return
	}
	h.mu.Unlock()

	ownsRead := false
	defer func() {
		if ownsRead {
			stream.endRead()
		}
		h.releaseRelay(key, stream)
	}()

	startAt, err := stream.startRead(requestedOffset)
	if err != nil {
		status := http.StatusConflict
		w.Header().Set("X-Relay-Offset", strconv.FormatInt(startAt, 10))
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, err.Error(), status)
		return
	}
	ownsRead = true

	clearHTTPDeadlines(w)

	total := stream.total()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("X-Relay-Offset", strconv.FormatInt(startAt, 10))
	status := http.StatusOK
	if total > 0 {
		remaining := total - startAt
		if remaining < 0 {
			remaining = 0
		}
		w.Header().Set("Content-Length", strconv.FormatInt(remaining, 10))
		if remaining > 0 && startAt > 0 {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", startAt, total-1, total))
			status = http.StatusPartialContent
		}
	}
	w.WriteHeader(status)

	flusher, canFlush := w.(http.Flusher)
	if canFlush {
		flusher.Flush()
	}

	buf := make([]byte, relayCopyBufBytes)
	for {
		n, readErr := stream.next(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				// The receiver left. Keep the stream: it can rejoin inside the
				// window, and the sender waits for it instead of failing.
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
			stream.abort(readErr)
			return
		}
	}
}
