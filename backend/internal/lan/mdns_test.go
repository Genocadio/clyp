package lan

import (
	"encoding/binary"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"unicode/utf8"
)

func testResponder(addrs ...Address) *Responder {
	r := NewResponder("clyp", 8443, true, "/clyp", func() []Address { return addrs }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.instance = "Clyp on test"
	return r
}

func addr(name, prefix string) Address {
	return Address{Interface: name, Prefix: netip.MustParsePrefix(prefix)}
}

func query(id uint16, name string, qtype, qclass uint16) []byte {
	msg := make([]byte, 12)
	binary.BigEndian.PutUint16(msg[0:], id)
	binary.BigEndian.PutUint16(msg[4:], 1)
	msg = append(msg, encodeName(name)...)
	msg = binary.BigEndian.AppendUint16(msg, qtype)
	return binary.BigEndian.AppendUint16(msg, qclass)
}

type parsedRecord struct {
	name  string
	rtype uint16
	class uint16
	ttl   uint32
	data  []byte
}

func parseResponse(t *testing.T, msg []byte) (id uint16, questions int, answers, extra []parsedRecord) {
	t.Helper()
	if binary.BigEndian.Uint16(msg[2:])&0x8000 == 0 {
		t.Fatal("not a response")
	}
	id = binary.BigEndian.Uint16(msg)
	questions = int(binary.BigEndian.Uint16(msg[4:]))
	an := int(binary.BigEndian.Uint16(msg[6:]))
	ar := int(binary.BigEndian.Uint16(msg[10:]))
	off := 12
	for i := 0; i < questions; i++ {
		_, next, err := readName(msg, off)
		if err != nil {
			t.Fatal(err)
		}
		off = next + 4
	}
	read := func(count int) []parsedRecord {
		var out []parsedRecord
		for i := 0; i < count; i++ {
			name, next, err := readName(msg, off)
			if err != nil {
				t.Fatal(err)
			}
			rec := parsedRecord{
				name:  name,
				rtype: binary.BigEndian.Uint16(msg[next:]),
				class: binary.BigEndian.Uint16(msg[next+2:]),
				ttl:   binary.BigEndian.Uint32(msg[next+4:]),
			}
			length := int(binary.BigEndian.Uint16(msg[next+8:]))
			rec.data = msg[next+10 : next+10+length]
			off = next + 10 + length
			out = append(out, rec)
		}
		return out
	}
	answers = read(an)
	extra = read(ar)
	if off != len(msg) {
		t.Fatalf("trailing bytes: parsed %d of %d", off, len(msg))
	}
	return id, questions, answers, extra
}

func TestResponderAnswersHostWithAddressOnAskersSubnet(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"), addr("en1", "10.0.0.5/8"))
	msg, unicast := r.respond(query(7, "CLYP.local", dnsTypeA, dnsClassIN), netip.MustParseAddr("192.168.1.50"), mdnsPort)
	if msg == nil || unicast {
		t.Fatalf("msg nil=%v unicast=%v, want multicast answer", msg == nil, unicast)
	}
	id, questions, answers, _ := parseResponse(t, msg)
	if id != 0 || questions != 0 {
		t.Fatalf("multicast answer must have id 0 and no question, got id %d questions %d", id, questions)
	}
	if len(answers) != 1 || answers[0].rtype != dnsTypeA || netip.AddrFrom4([4]byte(answers[0].data)) != netip.MustParseAddr("192.168.1.23") {
		t.Fatalf("answers = %+v, want only 192.168.1.23", answers)
	}
	if answers[0].class != dnsClassIN|cacheFlush || answers[0].ttl != mdnsTTL {
		t.Fatalf("class/ttl = %#x/%d", answers[0].class, answers[0].ttl)
	}
}

func TestResponderFallsBackToAllAddresses(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"), addr("en1", "10.0.0.5/8"))
	// A link-local asker (no DHCP) matches no subnet: it gets every address.
	msg, _ := r.respond(query(0, "clyp.local", dnsTypeA, dnsClassIN), netip.MustParseAddr("169.254.10.20"), mdnsPort)
	_, _, answers, _ := parseResponse(t, msg)
	if len(answers) != 2 {
		t.Fatalf("answers = %d, want both addresses", len(answers))
	}
}

func TestResponderHonorsUnicastAndLegacyQueries(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"))
	if _, unicast := r.respond(query(0, "clyp.local", dnsTypeA, dnsClassIN|0x8000), netip.MustParseAddr("192.168.1.50"), mdnsPort); !unicast {
		t.Fatal("QU question must get a unicast answer")
	}
	msg, unicast := r.respond(query(4242, "clyp.local", dnsTypeA, dnsClassIN), netip.MustParseAddr("192.168.1.50"), 53000)
	if !unicast {
		t.Fatal("legacy query must get a unicast answer")
	}
	id, questions, answers, _ := parseResponse(t, msg)
	if id != 4242 || questions != 1 {
		t.Fatalf("legacy answer id %d questions %d, want echoed id and question", id, questions)
	}
	if answers[0].ttl != legacyUnicastTTL || answers[0].class&cacheFlush != 0 {
		t.Fatalf("legacy record ttl %d class %#x", answers[0].ttl, answers[0].class)
	}
}

func TestResponderAdvertisesService(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"))
	msg, _ := r.respond(query(0, "_https._tcp.local", dnsTypePTR, dnsClassIN), netip.MustParseAddr("192.168.1.50"), mdnsPort)
	_, _, answers, extra := parseResponse(t, msg)
	if len(answers) != 1 || answers[0].rtype != dnsTypePTR {
		t.Fatalf("answers = %+v", answers)
	}
	instance, _, err := readName(answers[0].data, 0)
	if err != nil || instance != "Clyp on test._https._tcp.local" {
		t.Fatalf("PTR target = %q (%v)", instance, err)
	}
	types := map[uint16]parsedRecord{}
	for _, rec := range extra {
		types[rec.rtype] = rec
	}
	srv, ok := types[dnsTypeSRV]
	if !ok || binary.BigEndian.Uint16(srv.data[4:]) != 8443 {
		t.Fatalf("missing SRV with port 8443: %+v", extra)
	}
	if target, _, _ := readName(srv.data, 6); target != "clyp.local" {
		t.Fatalf("SRV target = %q", target)
	}
	if txt, ok := types[dnsTypeTXT]; !ok || string(txt.data[1:]) != "path=/clyp/" {
		t.Fatalf("TXT = %+v", types[dnsTypeTXT])
	}
	if _, ok := types[dnsTypeA]; !ok {
		t.Fatal("missing A record in additional section")
	}
}

func TestResponderIgnoresOtherTraffic(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"))
	src := netip.MustParseAddr("192.168.1.50")
	if msg, _ := r.respond(query(0, "other.local", dnsTypeA, dnsClassIN), src, mdnsPort); msg != nil {
		t.Fatal("answered for another name")
	}
	if msg, _ := r.respond(query(0, "clyp.local", dnsTypeAAAA, dnsClassIN), src, mdnsPort); msg == nil {
		t.Fatal("expected NSEC negative answer for AAAA query")
	} else {
		_, _, answers, _ := parseResponse(t, msg)
		if len(answers) != 1 || answers[0].rtype != dnsTypeNSEC {
			t.Fatalf("AAAA answers = %+v, want single NSEC record", answers)
		}
		if len(answers[0].data) < 3 || answers[0].data[len(answers[0].data)-1] != 0x40 {
			t.Fatalf("NSEC bitmap = %x, want bit 1 (A = 0x40)", answers[0].data)
		}
	}
	response := query(0, "clyp.local", dnsTypeA, dnsClassIN)
	binary.BigEndian.PutUint16(response[2:], 0x8400)
	if msg, _ := r.respond(response, src, mdnsPort); msg != nil {
		t.Fatal("answered a response packet")
	}
	if msg, _ := r.respond([]byte{1, 2, 3}, src, mdnsPort); msg != nil {
		t.Fatal("answered a truncated packet")
	}
	// A compression pointer to itself must not loop forever.
	loop := query(0, "clyp.local", dnsTypeA, dnsClassIN)[:12]
	loop = append(loop, 0xC0, 12, 0, 1, 0, 1)
	if msg, _ := r.respond(loop, src, mdnsPort); msg != nil {
		t.Fatal("answered a malformed name")
	}
}

func TestAnnouncementAndGoodbye(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"))
	_, _, answers, _ := parseResponse(t, r.announcement(mdnsTTL))
	if len(answers) != 4 {
		t.Fatalf("announcement has %d records, want A, PTR, SRV, TXT", len(answers))
	}
	_, _, goodbye, _ := parseResponse(t, r.announcement(0))
	for _, rec := range goodbye {
		if rec.ttl != 0 {
			t.Fatalf("goodbye record %q has ttl %d", rec.name, rec.ttl)
		}
	}
	if testResponder().announcement(mdnsTTL) != nil {
		t.Fatal("announced without any address")
	}
}

func TestInstanceHost(t *testing.T) {
	for hostname, want := range map[string]string{
		"laptop.local":  "laptop",
		"laptop":        "laptop",
		"192.168.1.82":  "",
		"10-0-0-5.lan":  "10-0-0-5",
		"fe80::1":       "",
		"1234.home.lan": "",
	} {
		if got := instanceHost(hostname); got != want {
			t.Errorf("instanceHost(%q) = %q, want %q", hostname, got, want)
		}
	}
}

func TestResponderIgnoresOffLinkAndOversizedQueries(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"))
	if msg, _ := r.respond(query(0, "clyp.local", dnsTypeA, dnsClassIN), netip.MustParseAddr("203.0.113.9"), 53000); msg != nil {
		t.Fatal("answered an off-link asker: would leak addresses or reflect traffic")
	}
	if msg, _ := r.respond(query(0, "clyp.local", dnsTypeA, dnsClassIN), netip.Addr{}, mdnsPort); msg != nil {
		t.Fatal("answered an unknown source")
	}
	many := query(0, "clyp.local", dnsTypeA, dnsClassIN)
	binary.BigEndian.PutUint16(many[4:], maxQuestions+1)
	if msg, _ := r.respond(many, netip.MustParseAddr("192.168.1.50"), mdnsPort); msg != nil {
		t.Fatal("answered a query with too many questions")
	}
}

func TestTrimLabelKeepsValidUTF8(t *testing.T) {
	long := "Clyp on " + strings.Repeat("é", 40) // 8 + 80 bytes
	got := trimLabel(long)
	if len(got) > 63 || !utf8.ValidString(got) {
		t.Fatalf("trimLabel = %q (%d bytes)", got, len(got))
	}
	if trimLabel("Clyp") != "Clyp" {
		t.Fatal("short label changed")
	}
}

func TestProbeQueryAsksForBothNamesWithAuthority(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"))
	msg, ok := parseMessage(r.probeQuery())
	if !ok || msg.response {
		t.Fatalf("probe must parse as a query: ok=%v", ok)
	}
	var authority int
	for _, rec := range msg.records {
		if rec.authority {
			authority++
		}
	}
	if authority != 2 { // A + SRV
		t.Fatalf("authority records = %d, want 2", authority)
	}
}

func TestClaimsOurNameDetectsConflicts(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"))
	probe := r.probeQuery()

	other := testResponder(addr("en0", "192.168.1.99/24"))
	answer, _ := other.respond(query(0, "clyp.local", dnsTypeA, dnsClassIN), netip.MustParseAddr("192.168.1.23"), mdnsPort)
	if !r.claimsOurName(answer, probe) {
		t.Fatal("another device answering for clyp.local is a conflict")
	}

	if r.claimsOurName(other.announcement(0), probe) {
		t.Fatal("a goodbye (TTL 0) frees the name; it is no conflict")
	}
	if !r.claimsOurName(other.announcement(mdnsTTL), probe) {
		t.Fatal("another device announcing clyp.local is a conflict")
	}

	unrelated := testResponder(addr("en0", "192.168.1.99/24"))
	unrelated.host = "printer.local"
	unrelated.instance = "Printer"
	if r.claimsOurName(func() []byte {
		m, _ := unrelated.respond(query(0, "printer.local", dnsTypeA, dnsClassIN), netip.MustParseAddr("192.168.1.23"), mdnsPort)
		return m
	}(), probe) {
		t.Fatal("an answer for another name is no conflict")
	}

	// Simultaneous probes: the one with the greater data wins; the other renames.
	higher := testResponder(addr("en0", "192.168.1.200/24"))
	lower := testResponder(addr("en0", "192.168.1.10/24"))
	if !r.claimsOurName(higher.probeQuery(), probe) {
		t.Fatal("a simultaneous probe with greater data must win")
	}
	if r.claimsOurName(lower.probeQuery(), probe) {
		t.Fatal("a simultaneous probe with smaller data must lose")
	}
	if r.claimsOurName(query(0, "clyp.local", dnsTypeA, dnsClassIN), probe) {
		t.Fatal("a plain query is no conflict")
	}
}

func TestRenameAddsSuffix(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"))
	r.baseInst = "Clyp on test"
	r.rename(2)
	if r.Host() != "clyp-2.local" || r.instance != "Clyp on test (2)" {
		t.Fatalf("host %q instance %q", r.Host(), r.instance)
	}
	long := NewResponder(strings.Repeat("a", 63), 80, false, "", func() []Address { return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	long.rename(12)
	if label := strings.TrimSuffix(long.Host(), ".local"); len(label) > 63 || !strings.HasSuffix(label, "-12") {
		t.Fatalf("long rename = %q", label)
	}
}

func TestParseMessageRejectsTruncated(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"))
	probe := r.probeQuery()
	for cut := 1; cut < len(probe); cut += 7 {
		if _, ok := parseMessage(probe[:len(probe)-cut]); ok && cut > 0 {
			t.Fatalf("truncated by %d parsed", cut)
		}
	}
}

func TestInterfacesGroupsAddressesPerInterface(t *testing.T) {
	r := testResponder(addr("en0", "192.168.1.23/24"), addr("en0", "10.0.0.5/8"), addr("en1", "172.16.0.2/16"))
	got := r.interfaces()
	if len(got) != 2 || got["en0"] != "10.0.0.5/8,192.168.1.23/24" || got["en1"] != "172.16.0.2/16" {
		t.Fatalf("interfaces() = %v", got)
	}
}
