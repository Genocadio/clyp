package lan

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Multicast DNS (RFC 6762) and DNS-SD (RFC 6763) responder. It answers:
//   - A queries for <name>.local with this machine's LAN address on the
//     asker's subnet, so phones and laptops can open http(s)://<name>.local;
//   - PTR queries for _http._tcp.local (or _https._tcp.local) with a "Clyp"
//     service instance plus its SRV, TXT and A records, so Bonjour/Avahi
//     browsers list the server.
// Before announcing it probes (RFC 6762 section 8.1): if another device on the
// network already answers for <name>.local, it takes <name>-2.local, then -3,
// and so on. It follows interfaces that come and go (Wi-Fi joining, a hotspot
// turning on) by re-checking them every few seconds.

const (
	dnsTypeA    = 1
	dnsTypePTR  = 12
	dnsTypeTXT  = 16
	dnsTypeAAAA = 28
	dnsTypeSRV  = 33
	dnsTypeNSEC = 47
	dnsTypeANY  = 255
	dnsClassIN  = 1

	mdnsPort         = 5353
	mdnsTTL          = 120
	legacyUnicastTTL = 10
	cacheFlush       = 0x8000
	maxQuestions     = 16

	probeCount       = 3
	probeInterval    = 250 * time.Millisecond
	maxRenames       = 20
	interfacePoll    = 5 * time.Second
	readErrorBackoff = 250 * time.Millisecond
)

var mdnsGroup = netip.MustParseAddr("224.0.0.251")

// Responder answers mDNS queries for one host name and one HTTP service.
type Responder struct {
	baseName    string // "clyp"
	baseInst    string
	host        string // "clyp.local", or "clyp-2.local" after a conflict
	instance    string // "Clyp on laptop"
	serviceType string // "_http._tcp.local"
	port        uint16
	path        string
	addrs       func() []Address
	logger      *slog.Logger
}

// NewResponder prepares a responder for name.local on the given port. addrs is
// called for every answer, so address changes (Wi-Fi roaming) are picked up.
func NewResponder(name string, port int, secure bool, basePath string, addrs func() []Address, logger *slog.Logger) *Responder {
	service := "_http._tcp.local"
	if secure {
		service = "_https._tcp.local"
	}
	instance := "Clyp"
	if hostname, err := os.Hostname(); err == nil {
		if short := instanceHost(hostname); short != "" {
			instance = "Clyp on " + short
		}
	}
	instance = trimLabel(instance)
	path := "/" + strings.Trim(basePath, "/")
	if path != "/" {
		path += "/"
	}
	return &Responder{
		baseName:    strings.ToLower(name),
		baseInst:    instance,
		host:        strings.ToLower(name) + ".local",
		instance:    instance,
		serviceType: service,
		port:        uint16(port),
		path:        path,
		addrs:       addrs,
		logger:      logger,
	}
}

// Host is the advertised host name, e.g. "clyp.local".
func (r *Responder) Host() string { return r.host }

// Start joins the mDNS group on every LAN interface, probes for a free name,
// announces it and answers queries until ctx ends. It returns once the name is
// settled, so Host() is final and a failure is known before the .local URL is
// shown. done closes after the goodbye has been sent.
func (r *Responder) Start(ctx context.Context) (done <-chan struct{}, err error) {
	group := &net.UDPAddr{IP: net.IP(mdnsGroup.AsSlice()), Port: mdnsPort}
	set := &connSet{conns: map[string]*net.UDPConn{}}
	if err := set.sync(r.interfaces(), group); err != nil && set.len() == 0 {
		// No interface could join; fall back to the OS default one.
		conn, fallbackErr := net.ListenMulticastUDP("udp4", nil, group)
		if fallbackErr != nil {
			return nil, errors.Join(fallbackErr, err)
		}
		_ = enableLoopback(conn)
		set.conns[""] = conn
	}
	if err := r.probe(ctx, set, group); err != nil {
		set.closeAll()
		return nil, err
	}

	var wg sync.WaitGroup
	serving := map[*net.UDPConn]bool{}
	startServing := func() {
		for _, conn := range set.list() {
			if serving[conn] {
				continue
			}
			serving[conn] = true
			wg.Add(1)
			go func() {
				defer wg.Done()
				r.serve(ctx, conn, group)
			}()
			go r.announce(ctx, conn, group)
		}
	}
	startServing()

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(interfacePoll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				goodbye := r.announcement(0)
				for _, conn := range set.list() {
					if goodbye != nil {
						_, _ = conn.WriteToUDP(goodbye, group)
					}
				}
				set.closeAll()
				wg.Wait()
				return
			case <-ticker.C:
				// Interfaces that appeared (or changed) get a socket and an announcement,
				// which claims the name there; gone ones are closed. They are not probed
				// again: renaming while serving would change the URL people already have.
				if set.has("") {
					continue // running on the OS default interface only
				}
				if err := set.sync(r.interfaces(), group); err != nil {
					r.logger.Debug("mdns interface update failed", "error", err)
				}
				for conn := range serving {
					if !set.contains(conn) {
						delete(serving, conn)
					}
				}
				startServing()
			}
		}
	}()
	return finished, nil
}

// announce sends two unsolicited announcements, one second apart (RFC 6762 section 8.3).
func (r *Responder) announce(ctx context.Context, conn *net.UDPConn, group *net.UDPAddr) {
	for i := 0; i < 2; i++ {
		if message := r.announcement(mdnsTTL); message != nil {
			_, _ = conn.WriteToUDP(message, group)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// interfaces maps each LAN interface to its addresses. A change of addresses
// (a new DHCP lease, a hotspot restarting) gets the interface a fresh socket.
func (r *Responder) interfaces() map[string]string {
	prefixes := map[string][]string{}
	for _, addr := range r.addrs() {
		prefixes[addr.Interface] = append(prefixes[addr.Interface], addr.Prefix.String())
	}
	out := make(map[string]string, len(prefixes))
	for name, list := range prefixes {
		slices.Sort(list)
		out[name] = strings.Join(list, ",")
	}
	return out
}

// connSet holds one multicast socket per interface, so queries arriving on
// Wi-Fi, Ethernet or a hotspot are all heard, and answers leave on the same
// interface.
type connSet struct {
	mu    sync.Mutex
	conns map[string]*net.UDPConn
	// sigs records what each socket was opened for (interface index and
	// addresses). An interface that went down and came back, even under the same
	// name, may have lost its group membership, so it gets a new socket.
	sigs map[string]string
}

func (c *connSet) sync(want map[string]string, group *net.UDPAddr) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sigs == nil {
		c.sigs = map[string]string{}
	}
	var errs []error
	for name, addrs := range want {
		iface, err := net.InterfaceByName(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		sig := strconv.Itoa(iface.Index) + "|" + addrs
		if c.conns[name] != nil {
			if c.sigs[name] == sig {
				continue
			}
			_ = c.conns[name].Close()
			delete(c.conns, name)
		}
		conn, err := net.ListenMulticastUDP("udp4", iface, group)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		_ = enableLoopback(conn) // best effort: only same-machine discovery needs it
		c.conns[name] = conn
		c.sigs[name] = sig
	}
	for name, conn := range c.conns {
		if _, ok := want[name]; !ok && name != "" {
			_ = conn.Close()
			delete(c.conns, name)
			delete(c.sigs, name)
		}
	}
	return errors.Join(errs...)
}

func (c *connSet) list() []*net.UDPConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*net.UDPConn, 0, len(c.conns))
	for _, conn := range c.conns {
		out = append(out, conn)
	}
	return out
}

func (c *connSet) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.conns)
}

func (c *connSet) has(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conns[name] != nil
}

func (c *connSet) contains(conn *net.UDPConn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, existing := range c.conns {
		if existing == conn {
			return true
		}
	}
	return false
}

func (c *connSet) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, conn := range c.conns {
		_ = conn.Close()
		delete(c.conns, name)
	}
}

// probe asks the network whether anyone already uses the host or instance
// name, three times 250 ms apart, and picks the next suffix when someone does.
func (r *Responder) probe(ctx context.Context, set *connSet, group *net.UDPAddr) error {
	for attempt := 0; attempt <= maxRenames; attempt++ {
		if attempt > 0 {
			r.rename(attempt + 1)
		}
		conflict, err := r.probeOnce(ctx, set, group)
		if err != nil {
			return err
		}
		if !conflict {
			if attempt > 0 {
				r.logger.Info("mDNS name already taken on this network; using another", "host", r.host)
			}
			return nil
		}
	}
	return errors.New("lan: no free mDNS name found")
}

func (r *Responder) rename(n int) {
	suffix := "-" + strconv.Itoa(n)
	name := r.baseName
	if len(name)+len(suffix) > 63 {
		name = name[:63-len(suffix)]
	}
	r.host = strings.TrimSuffix(name, "-") + suffix + ".local"
	r.instance = trimLabel(r.baseInst + " (" + strconv.Itoa(n) + ")")
}

func (r *Responder) probeOnce(ctx context.Context, set *connSet, group *net.UDPAddr) (bool, error) {
	conns := set.list()
	query := r.probeQuery()
	conflict := make(chan struct{}, 1)
	deadline := time.Now().Add(probeCount * probeInterval)
	var wg sync.WaitGroup
	for _, conn := range conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 9000)
			_ = conn.SetReadDeadline(deadline)
			defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
			for {
				n, _, err := conn.ReadFromUDP(buf)
				if err != nil {
					return // deadline reached or closed
				}
				// Our own probe comes back through multicast loopback. Match it by its
				// bytes, not its source: another Clyp on this machine shares our addresses.
				if bytes.Equal(buf[:n], query) {
					continue
				}
				if r.claimsOurName(buf[:n], query) {
					select {
					case conflict <- struct{}{}:
					default:
					}
					return
				}
			}
		}()
	}
	for i := 0; i < probeCount; i++ {
		for _, conn := range conns {
			_, _ = conn.WriteToUDP(query, group)
		}
		select {
		case <-ctx.Done():
			for _, conn := range conns {
				_ = conn.SetReadDeadline(time.Now())
			}
			wg.Wait()
			return false, ctx.Err()
		case <-conflict:
			for _, conn := range conns {
				_ = conn.SetReadDeadline(time.Now())
			}
			wg.Wait()
			return true, nil
		case <-time.After(probeInterval):
		}
	}
	wg.Wait()
	select {
	case <-conflict:
		return true, nil
	default:
		return false, nil
	}
}

// probeQuery asks for every record type of the host and instance names (QU),
// and lists the records we intend to use in the authority section so another
// prober can break a tie (RFC 6762 section 8.2).
func (r *Responder) probeQuery() []byte {
	var question []byte
	for _, name := range []string{r.host, r.instanceName()} {
		question = append(question, encodeName(name)...)
		question = binary.BigEndian.AppendUint16(question, dnsTypeANY)
		question = binary.BigEndian.AppendUint16(question, dnsClassIN|0x8000) // unicast response wanted
	}
	authority := append(r.aRecords(netip.Addr{}, mdnsTTL), r.srvRecord(mdnsTTL))
	for i := range authority {
		authority[i].flush = false
	}
	msg := buildMessage(0, 2, question, nil, nil)
	binary.BigEndian.PutUint16(msg[2:], 0) // a query, not a response
	binary.BigEndian.PutUint16(msg[8:], uint16(len(authority)))
	return appendRecords(msg, authority)
}

// claimsOurName reports whether a packet from another device shows it uses
// our host or instance name: an answer for it, or a simultaneous probe that
// wins the tie-break (its authority data sorts after ours).
func (r *Responder) claimsOurName(msg []byte, ourProbe []byte) bool {
	parsed, ok := parseMessage(msg)
	if !ok {
		return false
	}
	ours := map[string]bool{strings.ToLower(r.host): true, strings.ToLower(r.instanceName()): true}
	if parsed.response {
		for _, rec := range parsed.records {
			// TTL 0 is a goodbye (e.g. our own previous run shutting down): the name is being freed.
			if rec.ttl > 0 && ours[strings.ToLower(rec.name)] {
				return true
			}
		}
		return false
	}
	// A query: only another prober's authority records matter.
	theirs := parsed.authorityData(ours)
	if theirs == nil {
		return false
	}
	ourParsed, _ := parseMessage(ourProbe)
	mine := ourParsed.authorityData(ours)
	return compareBytes(theirs, mine) > 0
}

func compareBytes(a, b []byte) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return int(a[i]) - int(b[i])
		}
	}
	return len(a) - len(b)
}

type wireRecord struct {
	name      string
	rtype     uint16
	ttl       uint32
	data      []byte
	authority bool
}

type wireMessage struct {
	response bool
	records  []wireRecord // answers, authority and additional records
}

// authorityData concatenates the authority records for our names, sorted the
// way RFC 6762 section 8.2 compares them (type, then data).
func (m wireMessage) authorityData(names map[string]bool) []byte {
	var recs []wireRecord
	for _, rec := range m.records {
		if rec.authority && names[strings.ToLower(rec.name)] {
			recs = append(recs, rec)
		}
	}
	if len(recs) == 0 {
		return nil
	}
	slices.SortFunc(recs, func(a, b wireRecord) int {
		if a.rtype != b.rtype {
			return int(a.rtype) - int(b.rtype)
		}
		return compareBytes(a.data, b.data)
	})
	var out []byte
	for _, rec := range recs {
		out = binary.BigEndian.AppendUint16(out, rec.rtype)
		out = append(out, rec.data...)
	}
	return out
}

func parseMessage(msg []byte) (wireMessage, bool) {
	if len(msg) < 12 {
		return wireMessage{}, false
	}
	out := wireMessage{response: binary.BigEndian.Uint16(msg[2:])&0x8000 != 0}
	questions := int(binary.BigEndian.Uint16(msg[4:]))
	answers := int(binary.BigEndian.Uint16(msg[6:]))
	authority := int(binary.BigEndian.Uint16(msg[8:]))
	additional := int(binary.BigEndian.Uint16(msg[10:]))
	if questions > maxQuestions || answers+authority+additional > 256 {
		return wireMessage{}, false
	}
	off := 12
	for i := 0; i < questions; i++ {
		_, next, err := readName(msg, off)
		if err != nil || next+4 > len(msg) {
			return wireMessage{}, false
		}
		off = next + 4
	}
	for i := 0; i < answers+authority+additional; i++ {
		name, next, err := readName(msg, off)
		if err != nil || next+10 > len(msg) {
			return wireMessage{}, false
		}
		rtype := binary.BigEndian.Uint16(msg[next:])
		length := int(binary.BigEndian.Uint16(msg[next+8:]))
		start := next + 10
		if start+length > len(msg) {
			return wireMessage{}, false
		}
		out.records = append(out.records, wireRecord{
			name:      name,
			rtype:     rtype,
			ttl:       binary.BigEndian.Uint32(msg[next+4:]),
			data:      msg[start : start+length],
			authority: i >= answers && i < answers+authority,
		})
		off = start + length
	}
	return out, true
}

func (r *Responder) serve(ctx context.Context, conn *net.UDPConn, group *net.UDPAddr) {
	buf := make([]byte, 9000)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			r.logger.Debug("mdns read failed", "error", err)
			// A persistent error (interface going down) must not spin the CPU.
			select {
			case <-ctx.Done():
				return
			case <-time.After(readErrorBackoff):
			}
			continue
		}
		srcAddr, _ := netip.AddrFromSlice(src.IP)
		response, unicast := r.respond(buf[:n], srcAddr.Unmap(), src.Port)
		if response == nil {
			continue
		}
		dst := group
		if unicast {
			dst = src
		}
		if _, err := conn.WriteToUDP(response, dst); err != nil {
			r.logger.Debug("mdns write failed", "error", err)
		}
	}
}

// onLink reports whether a query comes from this machine's networks. Answering
// anything else would leak LAN addresses to, or reflect traffic at, off-link
// hosts (RFC 6762 section 11).
func (r *Responder) onLink(src netip.Addr) bool {
	if !src.IsValid() {
		return false
	}
	if src.IsLinkLocalUnicast() {
		return true
	}
	for _, addr := range r.addrs() {
		if addr.Prefix.Masked().Contains(src) {
			return true
		}
	}
	return false
}

type dnsRecord struct {
	name  string
	rtype uint16
	flush bool
	ttl   uint32
	data  []byte
}

// respond builds the answer to one query packet, or nil when there is nothing
// to say. unicast reports whether the answer goes back to the sender only.
func (r *Responder) respond(msg []byte, src netip.Addr, srcPort int) ([]byte, bool) {
	if len(msg) < 12 || !r.onLink(src) {
		return nil, false
	}
	flags := binary.BigEndian.Uint16(msg[2:])
	if flags&0x8000 != 0 || (flags>>11)&0xF != 0 {
		return nil, false // a response, or not a standard query
	}
	questions := int(binary.BigEndian.Uint16(msg[4:]))
	if questions > maxQuestions {
		return nil, false
	}
	legacy := srcPort != mdnsPort // a plain DNS client asking 224.0.0.251 directly
	unicast := legacy
	off := 12
	var answers, extra []dnsRecord
	seen := map[string]bool{}
	add := func(list *[]dnsRecord, records ...dnsRecord) {
		for _, rec := range records {
			key := rec.name + "/" + strconv.Itoa(int(rec.rtype)) + "/" + string(rec.data)
			if !seen[key] {
				seen[key] = true
				*list = append(*list, rec)
			}
		}
	}
	for i := 0; i < questions; i++ {
		name, next, err := readName(msg, off)
		if err != nil || next+4 > len(msg) {
			return nil, false
		}
		qtype := binary.BigEndian.Uint16(msg[next:])
		qclass := binary.BigEndian.Uint16(msg[next+2:])
		off = next + 4
		if qclass&0x8000 != 0 {
			unicast = true // QU bit
		}
		if class := qclass &^ 0x8000; class != dnsClassIN && class != dnsTypeANY {
			continue
		}
		name = strings.ToLower(strings.TrimSuffix(name, "."))
		isAny := qtype == dnsTypeANY
		switch name {
		case r.host:
			if qtype == dnsTypeA || isAny {
				add(&answers, r.aRecords(src, mdnsTTL)...)
				if len(answers) > 0 {
					// RFC 6762 section 6.1: NSEC tells Avahi/macOS/Windows that only A
					// exists for this host, avoiding 1-5s AAAA negative timeouts.
					add(&extra, r.hostNsecRecord(mdnsTTL))
				}
			} else if qtype == dnsTypeAAAA && len(r.aRecords(src, mdnsTTL)) > 0 {
				add(&answers, r.hostNsecRecord(mdnsTTL))
			}
		case r.serviceType:
			if qtype == dnsTypePTR || isAny {
				add(&answers, r.ptrRecord(mdnsTTL))
				add(&extra, r.srvRecord(mdnsTTL), r.txtRecord(mdnsTTL))
				add(&extra, r.aRecords(src, mdnsTTL)...)
			}
		case strings.ToLower(r.instanceName()):
			if qtype == dnsTypeSRV || isAny {
				add(&answers, r.srvRecord(mdnsTTL))
				add(&extra, r.aRecords(src, mdnsTTL)...)
			}
			if qtype == dnsTypeTXT || isAny {
				add(&answers, r.txtRecord(mdnsTTL))
			}
		case "_services._dns-sd._udp.local":
			if qtype == dnsTypePTR || isAny {
				add(&answers, dnsRecord{name: "_services._dns-sd._udp.local", rtype: dnsTypePTR, ttl: mdnsTTL, data: encodeName(r.serviceType)})
			}
		}
	}
	if len(answers) == 0 {
		return nil, false
	}
	var id uint16
	var question []byte
	if legacy {
		// Legacy unicast replies echo the ID and question, use short TTLs and no
		// cache-flush bits (RFC 6762 section 6.7).
		id = binary.BigEndian.Uint16(msg)
		question = msg[12:off]
		for i := range answers {
			answers[i].ttl, answers[i].flush = legacyUnicastTTL, false
		}
		for i := range extra {
			extra[i].ttl, extra[i].flush = legacyUnicastTTL, false
		}
	} else {
		questions = 0
	}
	return buildMessage(id, uint16(questions), question, answers, extra), unicast
}

// trimLabel shortens a DNS label to 63 bytes on a character boundary, since a
// DNS-SD instance label is UTF-8.
func trimLabel(label string) string {
	for len(label) > 63 {
		_, size := utf8.DecodeLastRuneInString(label)
		label = label[:len(label)-size]
	}
	return label
}

// instanceHost returns the short machine name for the service label, or ""
// when the host name is only an IP address (common on macOS with DHCP).
func instanceHost(hostname string) string {
	if _, err := netip.ParseAddr(hostname); err == nil {
		return ""
	}
	short := strings.Split(hostname, ".")[0]
	if _, err := strconv.Atoi(short); err == nil {
		return ""
	}
	return short
}

func (r *Responder) instanceName() string {
	return r.instance + "." + r.serviceType
}

// aRecords returns the address on the asker's subnet, or all LAN addresses
// when none matches (e.g. an announcement).
func (r *Responder) aRecords(src netip.Addr, ttl uint32) []dnsRecord {
	addrs := r.addrs()
	var matching []Address
	if src.IsValid() {
		for _, addr := range addrs {
			if addr.Prefix.Masked().Contains(src) {
				matching = append(matching, addr)
			}
		}
	}
	if len(matching) == 0 {
		matching = addrs
	}
	records := make([]dnsRecord, 0, len(matching))
	for _, addr := range matching {
		ip := addr.IP().As4()
		records = append(records, dnsRecord{name: r.host, rtype: dnsTypeA, flush: true, ttl: ttl, data: ip[:]})
	}
	return records
}

func (r *Responder) ptrRecord(ttl uint32) dnsRecord {
	return dnsRecord{name: r.serviceType, rtype: dnsTypePTR, ttl: ttl, data: encodeName(r.instanceName())}
}

func (r *Responder) srvRecord(ttl uint32) dnsRecord {
	data := make([]byte, 6)
	binary.BigEndian.PutUint16(data[4:], r.port)
	return dnsRecord{name: r.instanceName(), rtype: dnsTypeSRV, flush: true, ttl: ttl, data: append(data, encodeName(r.host)...)}
}

func (r *Responder) txtRecord(ttl uint32) dnsRecord {
	entry := "path=" + r.path
	return dnsRecord{name: r.instanceName(), rtype: dnsTypeTXT, flush: true, ttl: ttl, data: append([]byte{byte(len(entry))}, entry...)}
}

// hostNsecRecord asserts (RFC 6762 section 6.1) that only A records exist for
// r.host, so dual-stack resolvers do not wait for an AAAA timeout.
func (r *Responder) hostNsecRecord(ttl uint32) dnsRecord {
	// Next domain name is the owner itself; bitmap window 0, length 1, bit 1 (A = 0x40).
	data := append(encodeName(r.host), 0x00, 0x01, 0x40)
	return dnsRecord{name: r.host, rtype: dnsTypeNSEC, flush: true, ttl: ttl, data: data}
}

// announcement is an unsolicited response with every record; ttl 0 is a goodbye.
func (r *Responder) announcement(ttl uint32) []byte {
	answers := r.aRecords(netip.Addr{}, ttl)
	if len(answers) == 0 {
		return nil
	}
	answers = append(answers, r.ptrRecord(ttl), r.srvRecord(ttl), r.txtRecord(ttl))
	return buildMessage(0, 0, nil, answers, nil)
}

func buildMessage(id, questions uint16, question []byte, answers, extra []dnsRecord) []byte {
	msg := make([]byte, 12, 512)
	binary.BigEndian.PutUint16(msg[0:], id)
	binary.BigEndian.PutUint16(msg[2:], 0x8400) // response, authoritative
	binary.BigEndian.PutUint16(msg[4:], questions)
	binary.BigEndian.PutUint16(msg[6:], uint16(len(answers)))
	binary.BigEndian.PutUint16(msg[10:], uint16(len(extra)))
	msg = append(msg, question...)
	msg = appendRecords(msg, answers)
	return appendRecords(msg, extra)
}

func appendRecords(msg []byte, records []dnsRecord) []byte {
	for _, rec := range records {
		msg = append(msg, encodeName(rec.name)...)
		class := uint16(dnsClassIN)
		if rec.flush {
			class |= cacheFlush
		}
		msg = binary.BigEndian.AppendUint16(msg, rec.rtype)
		msg = binary.BigEndian.AppendUint16(msg, class)
		msg = binary.BigEndian.AppendUint32(msg, rec.ttl)
		msg = binary.BigEndian.AppendUint16(msg, uint16(len(rec.data)))
		msg = append(msg, rec.data...)
	}
	return msg
}

// encodeName writes a DNS name as length-prefixed labels. The first label of a
// DNS-SD instance name may hold free text such as spaces (but no dots).
func encodeName(name string) []byte {
	var out []byte
	for _, label := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		if label == "" {
			continue
		}
		out = append(out, byte(len(label)))
		out = append(out, label...)
	}
	return append(out, 0)
}

var errBadName = errors.New("lan: malformed DNS name")

// readName decodes a possibly compressed name starting at off and returns the
// offset just after it in the original position.
func readName(msg []byte, off int) (string, int, error) {
	var labels []string
	next := -1
	for jumps := 0; ; {
		if off >= len(msg) {
			return "", 0, errBadName
		}
		length := int(msg[off])
		switch {
		case length == 0:
			if next < 0 {
				next = off + 1
			}
			return strings.Join(labels, "."), next, nil
		case length&0xC0 == 0xC0:
			if off+1 >= len(msg) || jumps > 16 {
				return "", 0, errBadName
			}
			if next < 0 {
				next = off + 2
			}
			off = int(binary.BigEndian.Uint16(msg[off:]) & 0x3FFF)
			jumps++
		case length&0xC0 != 0:
			return "", 0, errBadName
		default:
			if off+1+length > len(msg) {
				return "", 0, errBadName
			}
			labels = append(labels, string(msg[off+1:off+1+length]))
			off += 1 + length
		}
	}
}
