// Package address defines 5XB identifiers: the switch ID, subscriber
// UUIDs, VNs that join them, and account numbers. All are random, so none
// can be enumerated, and each has exactly one canonical text form.
package address

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"regexp"
	"strings"
)

// alphabet is lowercase Crockford base32: no i, l, o or u.
const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"

// IDLength is the length of a switch ID or an account number's suffix.
const IDLength = 13

// AccountPrefix marks an account number, which is never a VN.
const AccountPrefix = "acct-"

// encode64 writes a 64-bit value as exactly 13 base32 digits, most significant
// first. 13 digits hold 65 bits, so the first digit is always 0-f.
func encode64(v uint64) string {
	var b [IDLength]byte
	for i := IDLength - 1; i >= 0; i-- {
		b[i] = alphabet[v&31]
		v >>= 5
	}
	return string(b[:])
}

var idPattern = regexp.MustCompile(`^[0-9a-f][0-9a-hjkmnp-tv-z]{12}$`)

// ValidID reports whether s is a canonical 13-character switch ID.
func ValidID(s string) bool { return idPattern.MatchString(s) }

func random64() (uint64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(b[:]), nil
}

// NewSwitchID returns a fresh random switch ID.
func NewSwitchID() (string, error) {
	v, err := random64()
	if err != nil {
		return "", err
	}
	return encode64(v), nil
}

// NewAccountNumber returns a fresh random account number, acct-<13 chars>.
func NewAccountNumber() (string, error) {
	v, err := random64()
	if err != nil {
		return "", err
	}
	return AccountPrefix + encode64(v), nil
}

// ValidAccountNumber reports whether s is a canonical account number.
func ValidAccountNumber(s string) bool {
	id, ok := strings.CutPrefix(s, AccountPrefix)
	return ok && ValidID(id)
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// ValidSubscriber reports whether s is a lowercase canonical version 4 UUID.
func ValidSubscriber(s string) bool { return uuidPattern.MatchString(s) }

// NewSubscriber returns a fresh random version 4 UUID.
func NewSubscriber() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

// VN joins a switch ID and subscriber UUID.
func VN(switchID, subscriber string) string { return switchID + ":" + subscriber }

// ParseVN splits a canonical VN, reporting false for any other form.
func ParseVN(vn string) (switchID, subscriber string, ok bool) {
	switchID, subscriber, found := strings.Cut(vn, ":")
	if !found || !ValidID(switchID) || !ValidSubscriber(subscriber) {
		return "", "", false
	}
	return switchID, subscriber, true
}

// ValidVN reports whether vn is in canonical form.
func ValidVN(vn string) bool {
	_, _, ok := ParseVN(vn)
	return ok
}
