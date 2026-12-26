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

type Hub struct {
	mu         sync.Mutex
	trustProxy bool
	groups     map[string]map[string]*client
	total      int
}

func NewHub(trustProxy bool) *Hub {
	return &Hub{
		trustProxy: trustProxy,
		groups:     make(map[string]map[string]*client),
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

	groupKey, scope := groupForRequest(r, h.trustProxy)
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
	defer h.mu.Unlock()
	if h.total >= maxTotalConnected {
		return nil, errors.New("nearby: global capacity reached")
	}
	group := h.groups[groupKey]
	if group == nil {
		group = make(map[string]*client)
		h.groups[groupKey] = group
	}
	if len(group) >= maxPeersPerGroup {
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
		Peers: peersForLocked(group, devID),
	})
	h.broadcastPeersLocked(group, devID)
	return c, nil
}

func (h *Hub) unregister(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	group := h.groups[c.groupKey]
	if group == nil {
		return
	}
	if _, exists := group[c.info.ID]; !exists {
		return
	}
	delete(group, c.info.ID)
	h.total--
	if len(group) == 0 {
		delete(h.groups, c.groupKey)
		return
	}
	h.broadcastPeersLocked(group, "")
}

func (h *Hub) handleMessage(sender *client, msg ClientMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	group := h.groups[sender.groupKey]
	if group == nil || group[sender.info.ID] != sender {
		return
	}

	switch msg.Type {
	case "status":
		if msg.Status != "available" && msg.Status != "busy" && msg.Status != "in_room" {
			return
		}
		roomCode := ""
		if msg.Status == "in_room" {
			if !validCode(msg.RoomCode) {
				return
			}
			roomCode = msg.RoomCode
		}
		if sender.info.Status == msg.Status && sender.info.RoomCode == roomCode {
			return
		}
		sender.info.Status = msg.Status
		sender.info.RoomCode = roomCode
		h.broadcastPeersLocked(group, sender.info.ID)

	case "invite":
		if msg.To == "" || msg.To == sender.info.ID || !validCode(msg.Code) {
			return
		}
		if msg.Mode != "quick_send" && msg.Mode != "session" {
			return
		}
		target := group[msg.To]
		if target == nil {
			sender.enqueue(ServerMessage{
				Type:    "invite_error",
				To:      msg.To,
				Message: "That device is no longer nearby.",
			})
			return
		}
		if target.info.Status != "available" {
			sender.enqueue(ServerMessage{
				Type:    "invite_error",
				To:      msg.To,
				Message: target.info.Name + " is busy right now.",
			})
			return
		}
		fileCount := msg.FileCount
		if fileCount < 0 {
			fileCount = 0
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

	case "invite_response":
		if msg.To == "" || msg.To == sender.info.ID {
			return
		}
		target := group[msg.To]
		if target == nil {
			return
		}
		accepted := msg.Accepted
		target.enqueue(ServerMessage{
			Type:     "invite_response",
			From:     sender.info.ID,
			FromName: sender.info.Name,
			Accepted: &accepted,
		})
	}
}

func (h *Hub) broadcastPeersLocked(group map[string]*client, skipID string) {
	for id, member := range group {
		if id == skipID {
			continue
		}
		member.enqueue(ServerMessage{
			Type:  "peers",
			Peers: peersForLocked(group, id),
		})
	}
}

func peersForLocked(group map[string]*client, excludeID string) []DeviceInfo {
	peers := make([]DeviceInfo, 0, len(group))
	for id, member := range group {
		if id == excludeID {
			continue
		}
		peers = append(peers, member.info)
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
	raw := extractClientIP(r, trustProxy)
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "unknown:" + raw, "network"
	}
	addr = addr.Unmap()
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
