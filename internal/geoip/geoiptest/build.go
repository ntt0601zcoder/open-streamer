// Package geoiptest writes small MaxMind DB files (the MMDB format, version
// 2.0) of country data for tests.
//
// It is the project's own minimal writer: an IPv6 tree of 24-bit records,
// IPv4 nets under ::/96, and one record {"country": {"iso_code": "VN"}} per
// country. MaxMind's companion writer (github.com/maxmind/mmdbwriter) is not
// an approved dependency, and a test needs a handful of nets, which do not
// justify one; no downloaded database is ever committed either, since the
// free ones come with a licence of their own. The reader that the server
// uses, github.com/oschwald/maxminddb-golang/v2, verifies every file this
// package writes (its own tests run Verify).
package geoiptest

import (
	"cmp"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The fixed parts of every file: 24-bit records, so 6 bytes a node, and the
// marker that starts the metadata.
const (
	recordBytes    = 3
	maxRecord      = 1<<24 - 1
	separatorBytes = 16
	metadataMarker = "\xAB\xCD\xEFMaxMind.com"
	// buildEpoch is a fixed build time, so that the same nets always give
	// the same bytes.
	buildEpoch = 1_700_000_000
	// maxShortSize is the largest size a control byte holds by itself;
	// this writer never needs a longer one.
	maxShortSize = 28
)

// The MMDB data types this writer uses.
const (
	typeString = 2
	typeUint16 = 5
	typeUint32 = 6
	typeMap    = 7
	typeUint64 = 9
	typeArray  = 11
)

// Options changes what BuildRaw writes.
type Options struct {
	// Field is the key of each record's map; "" is "country". Another
	// name, such as "registered_country" or "city", makes a DB whose
	// records hold no country field.
	Field string
	// DatabaseType is the metadata's database_type; "" is
	// "OS-Test-Country".
	DatabaseType string
}

// Build returns the bytes of a DB that maps each net of nets, a CIDR (IPv4
// or IPv6, with no bit set past its length), to its country code (two ASCII
// letters). A net inside another one wins over it. With no nets, the DB
// has one node and finds nothing. A net or a code that is refused fails tb.
func Build(tb testing.TB, nets map[string]string) []byte {
	tb.Helper()
	return BuildRaw(tb, nets, Options{})
}

// Write writes Build's bytes to dir/test.mmdb and returns that path.
func Write(tb testing.TB, dir string, nets map[string]string) string {
	tb.Helper()
	b := Build(tb, nets)
	if b == nil {
		return ""
	}
	path := filepath.Join(dir, "test.mmdb")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		tb.Fatalf("geoiptest: write: %v", err)
		return ""
	}
	return path
}

// net is one entry of the tree: its bits as an IPv6 address, its length
// in the IPv6 tree, and its code.
type net struct {
	addr [16]byte
	bits int
	code string
}

// node is one node of the tree being built. A leaf holds a code; a node
// that is no leaf has children, and a missing child finds nothing.
type node struct {
	kids  [2]*node
	leaf  bool
	code  string
	index int
}

// BuildRaw is Build with Options.
func BuildRaw(tb testing.TB, nets map[string]string, opt Options) []byte {
	tb.Helper()
	if opt.Field == "" {
		opt.Field = "country"
	}
	if opt.DatabaseType == "" {
		opt.DatabaseType = "OS-Test-Country"
	}
	if len(opt.Field) > maxShortSize || len(opt.DatabaseType) > maxShortSize {
		tb.Fatalf("geoiptest: build: a field name or database type over %d bytes", maxShortSize)
		return nil
	}
	list := make([]net, 0, len(nets))
	for cidr, code := range nets {
		n, ok := parseNet(cidr, code)
		if !ok {
			tb.Fatalf("geoiptest: build: %q → %q is no CIDR with a two-letter code", cidr, code)
			return nil
		}
		list = append(list, n)
	}
	// Shorter nets first, so that one inside another is written over it.
	slices.SortFunc(list, func(a, b net) int {
		return cmp.Or(cmp.Compare(a.bits, b.bits), slices.Compare(a.addr[:], b.addr[:]))
	})
	root := &node{}
	for _, n := range list {
		insert(root, n)
	}
	if root.leaf {
		split(root) // ::/0: the root must stay a node
	}
	// The nodes in breadth-first order, numbered; the leaves' codes in
	// the order first met.
	nodes := []*node{root}
	var codes []string
	for i := 0; i < len(nodes); i++ {
		nodes[i].index = i
		for _, k := range nodes[i].kids {
			switch {
			case k == nil:
			case k.leaf:
				if !slices.Contains(codes, k.code) {
					codes = append(codes, k.code)
				}
			default:
				nodes = append(nodes, k)
			}
		}
	}
	data, offsets := dataSection(codes, opt.Field)
	count := len(nodes)
	if count+separatorBytes+len(data) > maxRecord {
		tb.Fatalf("geoiptest: build: %d nets do not fit 24-bit records", len(list))
		return nil
	}
	out := make([]byte, 0, count*2*recordBytes+separatorBytes+len(data)+256)
	for _, n := range nodes {
		for _, k := range n.kids {
			rec := count // not found
			switch {
			case k == nil:
			case k.leaf:
				rec = count + separatorBytes + offsets[k.code]
			default:
				rec = k.index
			}
			out = append(out, byte(rec>>16), byte(rec>>8), byte(rec))
		}
	}
	out = append(out, make([]byte, separatorBytes)...)
	out = append(out, data...)
	out = append(out, metadataMarker...)
	return appendMetadata(out, opt.DatabaseType, count)
}

// parseNet parses one entry of nets.
func parseNet(cidr, code string) (net, bool) {
	p, err := netip.ParsePrefix(cidr)
	if err != nil || p != p.Masked() || p.Addr().Is4In6() || !twoLetters(code) {
		return net{}, false
	}
	n := net{bits: p.Bits(), code: code}
	if p.Addr().Is4() {
		n.bits += 96
		a := p.Addr().As4()
		copy(n.addr[12:], a[:])
		return n, true
	}
	n.addr = p.Addr().As16()
	return n, true
}

// twoLetters reports whether s is two ASCII letters.
func twoLetters(s string) bool {
	if len(s) != 2 {
		return false
	}
	for i := range 2 {
		if c := s[i] | 0x20; c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

// insert writes n into the tree under root, splitting a leaf on its way
// so that the rest of the leaf's range keeps its code.
func insert(root *node, n net) {
	cur := root
	for i := range n.bits {
		if cur.leaf {
			split(cur)
		}
		b := n.addr[i/8] >> (7 - i%8) & 1
		if cur.kids[b] == nil {
			cur.kids[b] = &node{}
		}
		cur = cur.kids[b]
	}
	*cur = node{leaf: true, code: n.code}
}

// split turns the leaf l into a node whose two children are leaves of its
// code.
func split(l *node) {
	l.kids = [2]*node{{leaf: true, code: l.code}, {leaf: true, code: l.code}}
	l.leaf, l.code = false, ""
}

// dataSection returns one record per code, {field: {"iso_code": code}},
// and each code's offset in it.
func dataSection(codes []string, field string) ([]byte, map[string]int) {
	var b []byte
	offsets := make(map[string]int, len(codes))
	for _, c := range codes {
		offsets[c] = len(b)
		b = appendCtrl(b, typeMap, 1)
		b = appendString(b, field)
		b = appendCtrl(b, typeMap, 1)
		b = appendString(b, "iso_code")
		b = appendString(b, c)
	}
	return b, offsets
}

// appendMetadata appends the metadata map.
func appendMetadata(b []byte, dbType string, nodeCount int) []byte {
	b = appendCtrl(b, typeMap, 9)
	b = appendString(b, "binary_format_major_version")
	b = appendUint(b, typeUint16, 2)
	b = appendString(b, "binary_format_minor_version")
	b = appendUint(b, typeUint16, 0)
	b = appendString(b, "build_epoch")
	b = appendUint(b, typeUint64, buildEpoch)
	b = appendString(b, "database_type")
	b = appendString(b, dbType)
	b = appendString(b, "description")
	b = appendCtrl(b, typeMap, 1)
	b = appendString(b, "en")
	b = appendString(b, "test")
	b = appendString(b, "ip_version")
	b = appendUint(b, typeUint16, 6)
	b = appendString(b, "languages")
	b = appendCtrl(b, typeArray, 1)
	b = appendString(b, "en")
	b = appendString(b, "node_count")
	b = appendUint(b, typeUint32, uint64(nodeCount))
	b = appendString(b, "record_size")
	return appendUint(b, typeUint16, recordBytes*8)
}

// appendCtrl appends the control byte (or two, for an extended type) of a
// value of type typ and size size, which is at most maxShortSize: BuildRaw
// refuses a longer field name or database type, and no other value of
// this writer comes near it.
func appendCtrl(b []byte, typ, size int) []byte {
	if typ <= typeMap {
		return append(b, byte(typ<<5|size))
	}
	return append(b, byte(size), byte(typ-typeMap))
}

// appendString appends a UTF-8 string value.
func appendString(b []byte, s string) []byte {
	return append(appendCtrl(b, typeString, len(s)), s...)
}

// appendUint appends an unsigned integer value of type typ in the fewest
// bytes, none for zero.
func appendUint(b []byte, typ int, v uint64) []byte {
	var be []byte
	for ; v > 0; v >>= 8 {
		be = append([]byte{byte(v)}, be...)
	}
	return append(appendCtrl(b, typ, len(be)), be...)
}
