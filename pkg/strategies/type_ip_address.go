package strategies

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// TypeIPAddress is for ip-address values (eg "1.2.3.4" or "10.0.0.0/16"):
const TypeIPAddress = "IP_ADDRESS"

// IPAddress matches an IP_ADDRESS attribute (rollout-strategies.yaml matchers.IP_ADDRESS, as the netmask npm
// package 2.0.2 does): IPv4 only. Each option is a block, in CIDR (10.0.0.0/8) or dotted-mask
// (172.16.0.0/255.240.0.0) form, or a single address (a /32); the supplied value is an address or a block, which is
// in a block if its first and last addresses are. Addresses are dotted quads or the short long / class A / class B
// forms, each part decimal, octal (leading 0) or hex (leading 0x). EQUALS and INCLUDES: any option's block contains
// it, whatever the others are; NOT_EQUALS and EXCLUDES: none does, and all are valid, as an address can't be said to be
// outside a block that can't be read. Any other conditional, or an invalid or IPv6 supplied value, never matches. It
// never returns an error.
func IPAddress(conditional string, options []interface{}, value interface{}) (bool, error) {
	first, last, err := parseSuppliedIP(JSToString(value))
	if err != nil {
		return false, nil
	}
	in, valid := false, true
	for _, option := range stringValues(options) {
		block, err := parseNetmask(option)
		if err != nil {
			valid = false
		} else if block.contains(first) && block.contains(last) {
			in = true
		}
	}
	switch conditional {
	case ConditionalEquals, ConditionalIncludes:
		return in, nil
	case ConditionalNotEquals, ConditionalExcludes:
		return valid && !in, nil
	}
	return false, nil
}

var errInvalidIP = errors.New("invalid IPv4 address or block")

// netmask is an IPv4 block (the netmask npm package's Netmask):
type netmask struct {
	net, mask uint32
	bitmask   int
}

var leadingInteger = regexp.MustCompile(`^\s*([+-]?\d+)`)

func parseNetmask(text string) (*netmask, error) {
	address, mask, _ := strings.Cut(text, "/")
	// the npm package splits on "/" at most twice, dropping anything after a second "/"
	mask, _, _ = strings.Cut(mask, "/")

	block := &netmask{}
	switch {
	case mask == "":
		block.bitmask, block.mask = 32, 0xffffffff
	case strings.Contains(mask, "."):
		long, err := ip2long(mask)
		if err != nil {
			return nil, err
		}
		block.bitmask = -1
		for i := 32; i >= 0; i-- {
			if long == jsShiftLeft(0xffffffff, 32-i) {
				block.bitmask = i
				break
			}
		}
		if block.bitmask < 0 {
			return nil, errInvalidIP
		}
		block.mask = long
	default:
		parts := leadingInteger.FindStringSubmatch(mask)
		if parts == nil {
			return nil, errInvalidIP
		}
		bits, err := strconv.Atoi(parts[1])
		if err != nil || bits < 0 || bits > 32 {
			return nil, errInvalidIP
		}
		block.bitmask = bits
		if bits > 0 {
			block.mask = jsShiftLeft(0xffffffff, 32-bits)
		}
	}
	long, err := ip2long(address)
	if err != nil {
		return nil, err
	}
	block.net = long & block.mask
	return block, nil
}

// first and last are the block's base address and its broadcast address (for a /31 or /32, its last address):
func (n *netmask) first() uint32 { return n.net }
func (n *netmask) last() uint32 {
	return uint32(uint64(n.net) + uint64(1)<<(32-n.bitmask) - 1)
}

// contains reports whether an address is in the block:
func (n *netmask) contains(long uint32) bool {
	return long&n.mask == n.net&n.mask
}

// parseSuppliedIP is the first and last addresses of a supplied address (the same one twice) or block:
func parseSuppliedIP(address string) (first, last uint32, err error) {
	if strings.Index(address, "/") > 0 || len(strings.Split(address, ".")) != 4 {
		block, err := parseNetmask(address)
		if err != nil {
			return 0, 0, err
		}
		return block.first(), block.last(), nil
	}
	long, err := ip2long(address)
	return long, long, err
}

// ip2long is an IPv4 address's 32-bit value: a dotted quad, or the short forms a.b.c (c 16 bits), a.b (b 24 bits)
// and a (32 bits), each part decimal, octal (a leading 0) or hex (a leading 0x).
func ip2long(address string) (uint32, error) {
	var parts []uint64
	rest := address
	for i := 0; i <= 3 && rest != ""; i++ {
		if i > 0 {
			if rest[0] != '.' {
				return 0, errInvalidIP
			}
			rest = rest[1:]
		}
		n, consumed, err := atob(rest)
		if err != nil {
			return 0, err
		}
		rest = rest[consumed:]
		parts = append(parts, n)
	}
	if rest != "" {
		return 0, errInvalidIP
	}
	limits := map[int][]uint64{
		1: {0xffffffff},
		2: {0xff, 0xffffff},
		3: {0xff, 0xff, 0xffff},
		4: {0xff, 0xff, 0xff, 0xff},
	}[len(parts)]
	if limits == nil {
		return 0, errInvalidIP
	}
	for i, part := range parts {
		if part > limits[i] {
			return 0, errInvalidIP
		}
	}
	switch len(parts) {
	case 1:
		return uint32(parts[0]), nil
	case 2:
		return uint32(parts[0]<<24 | parts[1]), nil
	case 3:
		return uint32(parts[0]<<24 | parts[1]<<16 | parts[2]), nil
	}
	return uint32(parts[0]<<24 | parts[1]<<16 | parts[2]<<8 | parts[3]), nil
}

// atob reads one number from the start of s (decimal, octal with a leading 0, or hex with a leading 0x): its
// value and the characters it took.
func atob(s string) (uint64, int, error) {
	var n uint64
	base, maxDigit, i := uint64(10), byte('9'), 0
	if len(s) > 1 && s[0] == '0' {
		if s[1] == 'x' || s[1] == 'X' {
			i, base = 2, 16
		} else if s[1] >= '0' && s[1] <= '9' {
			i, base, maxDigit = 1, 8, '7'
		}
	}
	start := i
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= maxDigit:
			n = n*base + uint64(c-'0')
		case base == 16 && c >= 'a' && c <= 'f':
			n = n*base + uint64(10+c-'a')
		case base == 16 && c >= 'A' && c <= 'F':
			n = n*base + uint64(10+c-'A')
		default:
			if i == start {
				return 0, 0, errInvalidIP
			}
			return n, i, nil
		}
		if n > 0xffffffff {
			return 0, 0, errInvalidIP
		}
	}
	if i == start {
		return 0, 0, errInvalidIP
	}
	return n, i, nil
}

// jsShiftLeft is JavaScript's (value << count) >>> 0: the count is taken modulo 32.
func jsShiftLeft(value uint32, count int) uint32 {
	return value << (uint(count) & 31)
}
