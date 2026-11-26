// Package runid creates and checks run IDs. A run ID is 26 characters of lowercase
// Crockford base32: 48 bits of millisecond time, then 80 random bits, so IDs sort by
// creation time. The runner checks the format before using an ID in a blob key.
package runid

import (
	"crypto/rand"
	"time"
)

const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"

// Len is the length of a run ID.
const Len = 26

// New returns a new run ID for time t.
func New(t time.Time) string {
	var b [16]byte
	ms := uint64(t.UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	_, _ = rand.Read(b[6:]) // crypto/rand.Read never fails
	// 128 bits as 26 five-bit groups, the first group holding the top 3 bits.
	out := make([]byte, Len)
	var acc uint64
	var bits uint
	pos := Len - 1
	for i := 15; i >= 0; i-- {
		acc |= uint64(b[i]) << bits
		bits += 8
		for bits >= 5 && pos >= 0 {
			out[pos] = alphabet[acc&31]
			acc >>= 5
			bits -= 5
			pos--
		}
	}
	if pos >= 0 {
		out[pos] = alphabet[acc&31]
	}
	return string(out)
}

// Valid reports whether s is a well-formed run ID.
func Valid(s string) bool {
	if len(s) != Len || s[0] > '7' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := false
		for j := 0; j < len(alphabet); j++ {
			if alphabet[j] == c {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}
