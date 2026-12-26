package nearby

import (
	"bytes"
	"clyp.app/backend/internal/damm"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"clyp.app/backend/internal/id"
)

const (
	maxMessageSize    = 4 << 10
	readTimeout       = 60 * time.Second
	writeTimeout      = 10 * time.Second
	pingInterval      = 25 * time.Second
	outboundBuffer    = 32
	maxPeersPerGroup  = 24
	maxTotalConnected = 2000
	remotePeerTTL     = 90 * time.Second
	brokerHeartbeat   = 30 * time.Second
	brokerPublishWait = 3 * time.Second
)

var (
	adjectives = []string{
		"Amber", "Azure", "Cedar", "Coral", "Crisp", "Cyan",
		"Dusk", "Ember", "Fern", "Frost", "Gold", "Indigo",
		"Jade", "Linen", "Maple", "Mint", "Misty", "Ochre",
		"Opal", "Pine", "Plum", "River", "Sage", "Silver",
		"Slate", "Solar", "Stone", "Teal", "Velvet", "Warm",
	}
	nouns = []string{
		"Badger", "Bear", "Crane", "Deer", "Dove", "Falcon",
		"Finch", "Fox", "Hawk", "Heron", "Koala", "Lark",
		"Lynx", "Mink", "Newt", "Otter", "Owl", "Panda",
		"Puffin", "Quail", "Raven", "Robin", "Seal", "Swan",
		"Swift", "Tiger", "Turtle", "Whale", "Wolf", "Wren",
	}
)

type DeviceInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	DeviceType string `json:"device_type"`
	Browser    string `json:"browser"`
	Status     string `json:"status"`
	RoomCode   string `json:"room_code,omitempty"`
	Scope      string `json:"scope"`
}

type ServerMessage struct {
	Type           string       `json:"type"`
	Self           *DeviceInfo  `json:"self,omitempty"`
	Peers          []DeviceInfo `json:"peers,omitempty"`
	From           string       `json:"from,omitempty"`
	FromName       string       `json:"from_name,omitempty"`
	FromDeviceType string       `json:"from_device_type,omitempty"`
	To             string       `json:"to,omitempty"`
	Mode           string       `json:"mode,omitempty"`
	Code           string       `json:"code,omitempty"`
	FileCount      int          `json:"file_count,omitempty"`
	Accepted       *bool        `json:"accepted,omitempty"`
	Message        string       `json:"message,omitempty"`
}

type ClientMessage struct {
	Type      string `json:"type"`
	Status    string `json:"status,omitempty"`
	RoomCode  string `json:"room_code,omitempty"`
	To        string `json:"to,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Code      string `json:"code,omitempty"`
	FileCount int    `json:"file_count,omitempty"`
	Accepted  bool   `json:"accepted,omitempty"`
}

type client struct {
	info      DeviceInfo
	groupKey  string
	outbound  chan ServerMessage
	done      chan struct{}
	closeOnce sync.Once
}

func (c *client) enqueue(msg ServerMessage) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.outbound <- msg:
		return true
	default:
		return false
	}
}

func (c *client) close() {
	c.closeOnce.Do(func() { close(c.done) })
}

type remotePeer struct {
	info       DeviceInfo
	instanceID string
	seenAt     time.Time
}

type Option func(*Hub)

// WithLocalMode unifies loopback, private IPv4, and private/link-local IPv6
// clients into one LAN group so dual-stack devices and the host browser see
// each other when running Clyp Local.
func WithLocalMode(enabled bool) Option {
	return func(h *Hub) {
		h.localMode = enabled
	}
}

type Hub struct {
	mu           sync.Mutex
	now          func() time.Time
	trustProxy   bool
	localMode    bool
	instanceID   string
	groups       map[string]map[string]*client
	remoteGroups map[string]map[string]*remotePeer
	total        int
	broker       Broker
	brokerCancel context.CancelFunc
	stopBg       context.CancelFunc
}

func NewHub(trustProxy bool, options ...Option) *Hub {
	instID, err := id.New("nbi")
	if err != nil {
		instID = "nbi_local"
	}
	h := &Hub{
		now:          time.Now,
		trustProxy:   trustProxy,
		instanceID:   instID,
		groups:       make(map[string]map[string]*client),
		remoteGroups: make(map[string]map[string]*remotePeer),
	}
	for _, opt := range options {
		opt(h)
	}
	return h
}

// SetBroker attaches a multi-instance broker (used in cloud mode) and starts
// periodic heartbeats and stale-peer reaping.
func (h *Hub) SetBroker(broker Broker) error {
	if broker == nil {
		return nil
	}
	bgCtx, stopBg := context.WithCancel(context.Background())
	cancelSub, err := broker.Subscribe(bgCtx, h.handleBrokerEvent)
	if err != nil {
		stopBg()
		return err
	}
	h.mu.Lock()
	if h.stopBg != nil {
		h.stopBg()
	}
	if h.brokerCancel != nil {
		h.brokerCancel()
	}
	h.broker = broker
	h.brokerCancel = cancelSub
	h.stopBg = stopBg
	h.mu.Unlock()

	h.publishAsync(BrokerEvent{Type: "sync_request"})
	go h.runBrokerLoop(bgCtx)
	return nil
}

// Close stops any background broker subscription and heartbeat loop.
func (h *Hub) Close() {
	h.mu.Lock()
	stopBg := h.stopBg
	cancelSub := h.brokerCancel
	h.stopBg = nil
	h.brokerCancel = nil
	h.broker = nil
	h.mu.Unlock()
	if stopBg != nil {
		stopBg()
	}
	if cancelSub != nil {
		cancelSub()
	}
}

func (h *Hub) runBrokerLoop(ctx context.Context) {
	ticker := time.NewTicker(brokerHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.reapStaleRemotePeers()
			h.broadcastLocalSnapshot()
		}
	}
}

func (h *Hub) publishAsync(event BrokerEvent) {
	h.mu.Lock()
	broker := h.broker
	event.OriginInstance = h.instanceID
	h.mu.Unlock()
	if broker == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), brokerPublishWait)
		defer cancel()
		_ = broker.Publish(ctx, event)
	}()
}

func (h *Hub) broadcastLocalSnapshot() {
	h.mu.Lock()
	if h.broker == nil {
		h.mu.Unlock()
		return
	}
	var events []BrokerEvent
	for groupKey, group := range h.groups {
		for _, member := range group {
			info := member.info
			events = append(events, BrokerEvent{
				Type:     "upsert",
				GroupKey: groupKey,
				Device:   &info,
			})
		}
	}
	h.mu.Unlock()
	for _, ev := range events {
		h.publishAsync(ev)
	}
}

func (h *Hub) reapStaleRemotePeers() {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for groupKey, remotes := range h.remoteGroups {
		changed := false
		for devID, peer := range remotes {
			if now.Sub(peer.seenAt) > remotePeerTTL {
				delete(remotes, devID)
				changed = true
			}
		}
		if len(remotes) == 0 {
			delete(h.remoteGroups, groupKey)
		}
		if changed {
			h.broadcastPeersLocked(groupKey, "")
		}
	}
}

func (h *Hub) handleBrokerEvent(event BrokerEvent) {
	if event.OriginInstance == h.instanceID {
		return
	}
	switch event.Type {
	case "sync_request":
		h.broadcastLocalSnapshot()
	case "upsert":
		if event.GroupKey == "" || event.Device == nil || event.Device.ID == "" {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		remotes := h.remoteGroups[event.GroupKey]
		if remotes == nil {
			remotes = make(map[string]*remotePeer)
			h.remoteGroups[event.GroupKey] = remotes
		}
		if len(remotes) >= maxPeersPerGroup && remotes[event.Device.ID] == nil {
			return
		}
		prev := remotes[event.Device.ID]
		info := *event.Device
		changed := prev == nil || prev.info != info
		remotes[info.ID] = &remotePeer{
			info:       info,
			instanceID: event.OriginInstance,
			seenAt:     h.now(),
		}
		if changed {
			h.broadcastPeersLocked(event.GroupKey, "")
		}
	case "remove":
		if event.GroupKey == "" || event.DeviceID == "" {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		remotes := h.remoteGroups[event.GroupKey]
		if remotes == nil || remotes[event.DeviceID] == nil {
			return
		}
		delete(remotes, event.DeviceID)
		if len(remotes) == 0 {
			delete(h.remoteGroups, event.GroupKey)
		}
		h.broadcastPeersLocked(event.GroupKey, "")
	case "invite":
		if event.GroupKey == "" || event.TargetID == "" || event.DeviceID == "" {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		group := h.groups[event.GroupKey]
		target := group[event.TargetID]
		if target == nil || target.info.Status != "available" {
			return
		}
		target.enqueue(ServerMessage{
			Type:           "invite",
			From:           event.DeviceID,
			FromName:       event.FromName,
			FromDeviceType: event.FromDeviceType,
			Mode:           event.Mode,
			Code:           event.Code,
			FileCount:      event.FileCount,
		})
	case "invite_response":
		if event.GroupKey == "" || event.TargetID == "" || event.DeviceID == "" || event.Accepted == nil {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		group := h.groups[event.GroupKey]
		target := group[event.TargetID]
		if target == nil {
			return
		}
		accepted := *event.Accepted
		target.enqueue(ServerMessage{
			Type:     "invite_response",
			From:     event.DeviceID,
			FromName: event.FromName,
			Accepted: &accepted,
		})
	}
}

var upgrader = websocket.Upgrader{
	HandshakeTimeout: 5 * time.Second,
	ReadBufferSize:   2048,
	WriteBufferSize:  2048,
	CheckOrigin:      checkOrigin,
}

func checkOrigin(r *http.Request) bool {
	rawOrigin := r.Header.Get("Origin")
	if rawOrigin == "" {
		return true
	}
	origin, err := url.Parse(rawOrigin)
	if err != nil || origin.Hostname() == "" {
		return false
	}
	requestHost, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		requestHost = r.Host
	}
	if strings.EqualFold(origin.Hostname(), requestHost) {
		return true
	}
	originIP := net.ParseIP(origin.Hostname())
	requestIP := net.ParseIP(requestHost)
	return (strings.EqualFold(origin.Hostname(), "localhost") || originIP != nil && originIP.IsLoopback()) &&
		(strings.EqualFold(requestHost, "localhost") || requestIP != nil && requestIP.IsLoopback())
}

func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	groupKey, scope := groupForRequestMode(r, h.trustProxy, h.localMode)
	deviceType, browser := parseUserAgent(r.UserAgent())
	preferredName := sanitizeDeviceName(r.URL.Query().Get("name"))
	c, err := h.register(groupKey, scope, deviceType, browser, preferredName)
	if err != nil {
		_ = conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "nearby capacity reached"),
			time.Now().Add(writeTimeout),
		)
		return
	}
	defer h.unregister(c)

	conn.SetReadLimit(maxMessageSize)
	if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
		return
	}
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(readTimeout))
	})

	writerDone := make(chan struct{})
	go func() {
		select {
		case <-r.Context().Done():
			_ = conn.Close()
		case <-writerDone:
		}
	}()
	go func() {
		defer close(writerDone)
		defer conn.Close()
		writePump(r.Context(), conn, c)
	}()
	defer func() {
		c.close()
		<-writerDone
	}()

	for {
		msgType, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if msgType != websocket.TextMessage {
			continue
		}
		var msg ClientMessage
		if err := decodeJSON(payload, &msg); err != nil {
			continue
		}
		h.handleMessage(c, msg)
	}
}

func writePump(ctx context.Context, conn *websocket.Conn, c *client) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.done:
			return
		case msg := <-c.outbound:
			if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
				return
			}
			if err := conn.WriteJSON(msg); err != nil {
				return
			}
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
				return
			}
		}
	}
}

func (h *Hub) register(groupKey, scope, deviceType, browser, preferredName string) (*client, error) {
	devID, err := id.New("dev")
	if err != nil {
		return nil, err
	}
	name := preferredName
	if name == "" {
		name = randomDeviceName()
	}

	h.mu.Lock()
	if h.total >= maxTotalConnected {
		h.mu.Unlock()
		return nil, errors.New("nearby: global capacity reached")
	}
	group := h.groups[groupKey]
	if group == nil {
		group = make(map[string]*client)
		h.groups[groupKey] = group
	}
	if len(group) >= maxPeersPerGroup {
		h.mu.Unlock()
		return nil, errors.New("nearby: group capacity reached")
	}

	c := &client{
		info: DeviceInfo{
			ID:         devID,
			Name:       name,
			DeviceType: deviceType,
			Browser:    browser,
			Status:     "available",
			Scope:      scope,
		},
		groupKey: groupKey,
		outbound: make(chan ServerMessage, outboundBuffer),
		done:     make(chan struct{}),
	}
	group[devID] = c
	h.total++

	selfCopy := c.info
	c.enqueue(ServerMessage{
		Type:  "welcome",
		Self:  &selfCopy,
		Peers: h.peersForLocked(groupKey, devID),
	})
	h.broadcastPeersLocked(groupKey, devID)
	h.mu.Unlock()

	h.publishAsync(BrokerEvent{Type: "upsert", GroupKey: groupKey, Device: &selfCopy})
	return c, nil
}

func (h *Hub) unregister(c *client) {
	h.mu.Lock()
	group := h.groups[c.groupKey]
	if group == nil {
		h.mu.Unlock()
		return
	}
	if _, exists := group[c.info.ID]; !exists {
		h.mu.Unlock()
		return
	}
	delete(group, c.info.ID)
	h.total--
	if len(group) == 0 {
		delete(h.groups, c.groupKey)
	} else {
		h.broadcastPeersLocked(c.groupKey, "")
	}
	h.mu.Unlock()

	h.publishAsync(BrokerEvent{Type: "remove", GroupKey: c.groupKey, DeviceID: c.info.ID})
}

func (h *Hub) handleMessage(sender *client, msg ClientMessage) {
	var publishEvent *BrokerEvent
	h.mu.Lock()
	group := h.groups[sender.groupKey]
	if group == nil || group[sender.info.ID] != sender {
		h.mu.Unlock()
		return
	}

	switch msg.Type {
	case "status":
		if msg.Status != "available" && msg.Status != "busy" && msg.Status != "in_room" {
			h.mu.Unlock()
			return
		}
		roomCode := ""
		if msg.Status == "in_room" {
			if !validCode(msg.RoomCode) {
				h.mu.Unlock()
				return
			}
			roomCode = msg.RoomCode
		}
		if sender.info.Status == msg.Status && sender.info.RoomCode == roomCode {
			h.mu.Unlock()
			return
		}
		sender.info.Status = msg.Status
		sender.info.RoomCode = roomCode
		h.broadcastPeersLocked(sender.groupKey, sender.info.ID)
		infoCopy := sender.info
		publishEvent = &BrokerEvent{Type: "upsert", GroupKey: sender.groupKey, Device: &infoCopy}

	case "invite":
		if msg.To == "" || msg.To == sender.info.ID || !validCode(msg.Code) {
			h.mu.Unlock()
			return
		}
		if msg.Mode != "quick_send" && msg.Mode != "session" {
			h.mu.Unlock()
			return
		}
		fileCount := msg.FileCount
		if fileCount < 0 {
			fileCount = 0
		}
		target := group[msg.To]
		if target != nil {
			if target.info.Status != "available" {
				sender.enqueue(ServerMessage{
					Type:    "invite_error",
					To:      msg.To,
					Message: target.info.Name + " is busy right now.",
				})
				h.mu.Unlock()
				return
			}
			target.enqueue(ServerMessage{
				Type:           "invite",
				From:           sender.info.ID,
				FromName:       sender.info.Name,
				FromDeviceType: sender.info.DeviceType,
				Mode:           msg.Mode,
				Code:           msg.Code,
				FileCount:      fileCount,
			})
			h.mu.Unlock()
			return
		}
		remote := h.remoteGroups[sender.groupKey][msg.To]
		if remote == nil || h.now().Sub(remote.seenAt) > remotePeerTTL {
			sender.enqueue(ServerMessage{
				Type:    "invite_error",
				To:      msg.To,
				Message: "That device is no longer nearby.",
			})
			h.mu.Unlock()
			return
		}
		if remote.info.Status != "available" {
			sender.enqueue(ServerMessage{
				Type:    "invite_error",
				To:      msg.To,
				Message: remote.info.Name + " is busy right now.",
			})
			h.mu.Unlock()
			return
		}
		publishEvent = &BrokerEvent{
			Type:           "invite",
			GroupKey:       sender.groupKey,
			DeviceID:       sender.info.ID,
			TargetID:       msg.To,
			FromName:       sender.info.Name,
			FromDeviceType: sender.info.DeviceType,
			Mode:           msg.Mode,
			Code:           msg.Code,
			FileCount:      fileCount,
		}

	case "invite_response":
		if msg.To == "" || msg.To == sender.info.ID {
			h.mu.Unlock()
			return
		}
		accepted := msg.Accepted
		if target := group[msg.To]; target != nil {
			target.enqueue(ServerMessage{
				Type:     "invite_response",
				From:     sender.info.ID,
				FromName: sender.info.Name,
				Accepted: &accepted,
			})
			h.mu.Unlock()
			return
		}
		if h.broker != nil {
			publishEvent = &BrokerEvent{
				Type:     "invite_response",
				GroupKey: sender.groupKey,
				DeviceID: sender.info.ID,
				TargetID: msg.To,
				FromName: sender.info.Name,
				Accepted: &accepted,
			}
		}
	}
	h.mu.Unlock()
	if publishEvent != nil {
		h.publishAsync(*publishEvent)
	}
}

func (h *Hub) broadcastPeersLocked(groupKey, skipID string) {
	group := h.groups[groupKey]
	for id, member := range group {
		if id == skipID {
			continue
		}
		member.enqueue(ServerMessage{
			Type:  "peers",
			Peers: h.peersForLocked(groupKey, id),
		})
	}
}

func (h *Hub) peersForLocked(groupKey, excludeID string) []DeviceInfo {
	group := h.groups[groupKey]
	remotes := h.remoteGroups[groupKey]
	now := h.now()
	peers := make([]DeviceInfo, 0, len(group)+len(remotes))
	for id, member := range group {
		if id == excludeID {
			continue
		}
		peers = append(peers, member.info)
	}
	for id, remote := range remotes {
		if id == excludeID || group[id] != nil || now.Sub(remote.seenAt) > remotePeerTTL {
			continue
		}
		peers = append(peers, remote.info)
	}
	sort.Slice(peers, func(i, j int) bool {
		rank := func(s string) int {
			switch s {
			case "available":
				return 0
			case "in_room":
				return 1
			default:
				return 2
			}
		}
		if rank(peers[i].Status) != rank(peers[j].Status) {
			return rank(peers[i].Status) < rank(peers[j].Status)
		}
		return peers[i].ID < peers[j].ID
	})
	return peers
}

func groupForRequest(r *http.Request, trustProxy bool) (string, string) {
	return groupForRequestMode(r, trustProxy, false)
}

func groupForRequestMode(r *http.Request, trustProxy, localMode bool) (string, string) {
	raw := extractClientIP(r, trustProxy)
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "unknown:" + raw, "network"
	}
	addr = addr.Unmap()
	if localMode && (addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast()) {
		return "lan:local", "lan"
	}
	if addr.IsLoopback() {
		return "lan:loopback", "lan"
	}
	if addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		if addr.Is4() {
			prefix := netip.PrefixFrom(addr, 24).Masked()
			return "lan:" + prefix.String(), "lan"
		}
		prefix := netip.PrefixFrom(addr, 64).Masked()
		return "lan:" + prefix.String(), "lan"
	}
	return "pub:" + addr.String(), "network"
}

func extractClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); forwarded != "" {
			first := strings.TrimSpace(strings.Split(forwarded, ",")[0])
			if first != "" {
				return first
			}
		}
		if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
			return realIP
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func parseUserAgent(ua string) (deviceType, browser string) {
	lower := strings.ToLower(ua)
	switch {
	case strings.Contains(lower, "ipad") || strings.Contains(lower, "tablet"):
		deviceType = "tablet"
	case strings.Contains(lower, "mobile") || strings.Contains(lower, "android") || strings.Contains(lower, "iphone"):
		deviceType = "phone"
	default:
		deviceType = "desktop"
	}
	switch {
	case strings.Contains(lower, "edg/") || strings.Contains(lower, "edge"):
		browser = "Edge"
	case strings.Contains(lower, "firefox") || strings.Contains(lower, "fxios"):
		browser = "Firefox"
	case strings.Contains(lower, "chrome") || strings.Contains(lower, "crios"):
		browser = "Chrome"
	case strings.Contains(lower, "safari"):
		browser = "Safari"
	default:
		browser = "Browser"
	}
	return deviceType, browser
}

func sanitizeDeviceName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	lastSpace := false
	count := 0
	for _, r := range trimmed {
		if r == ' ' || r == '\t' {
			if !lastSpace && count > 0 {
				b.WriteRune(' ')
				lastSpace = true
				count++
			}
		} else if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
			lastSpace = false
			count++
		}
		if count >= 32 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func randomDeviceName() string {
	a := randIndex(len(adjectives))
	n := randIndex(len(nouns))
	return adjectives[a] + " " + nouns[n]
}

func randIndex(limit int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(limit)))
	if err != nil {
		return 0
	}
	return int(v.Int64())
}

// validCode accepts a room code: six digits plus a Damm check digit.
func validCode(code string) bool {
	return len(code) == 7 && damm.Valid(code)
}

func decodeJSON(payload []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var trailing any
	if !errors.Is(dec.Decode(&trailing), io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}
