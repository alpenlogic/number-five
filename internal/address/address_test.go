package address

import (
	"math"
	"regexp"
	"strings"
	"testing"
)

func TestEncodingIsCanonicalAndCoversTheRange(t *testing.T) {
	for v, want := range map[uint64]string{0: "0000000000000", 1: "0000000000001", 31: "000000000000z", 32: "0000000000010", math.MaxUint64: "fzzzzzzzzzzzz"} {
		if got := encode64(v); got != want || !ValidID(got) {
			t.Errorf("encode64(%d) = %q, valid %v; want %q", v, got, ValidID(got), want)
		}
	}
	for _, bad := range []string{"", "000000000000", "00000000000000", "g000000000000", "D7Q2M9X4D1F8A", "k7q2m9x4d1f8i", "k7q2m9x4d1f8l", "k7q2m9x4d1f8o", "k7q2m9x4d1f8u", "k7q2-m9x4d1f8"} {
		if ValidID(bad) {
			t.Errorf("ValidID(%q) = true", bad)
		}
	}
}

func TestGeneratedIdentifiersAreValidAndDistinct(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id, _ := NewSwitchID()
		acct, _ := NewAccountNumber()
		sub, _ := NewSubscriber()
		vn := VN(id, sub)
		if !ValidID(id) || !ValidAccountNumber(acct) || !ValidSubscriber(sub) || !ValidVN(vn) || ValidVN(acct) {
			t.Fatalf("invalid generated identifiers %q %q %q", id, acct, vn)
		}
		if seen[id] || seen[sub] {
			t.Fatal("repeated random identifier")
		}
		seen[id], seen[sub] = true, true
	}
}

func TestVNParsingIsStrict(t *testing.T) {
	good := "d7q2m9x4d1f8a:7a1e4c92-3b5f-4d6a-8e20-9f1c7b3a5d48"
	if s, u, ok := ParseVN(good); !ok || s != "d7q2m9x4d1f8a" || u != "7a1e4c92-3b5f-4d6a-8e20-9f1c7b3a5d48" {
		t.Fatalf("ParseVN(%q) = %q %q %v", good, s, u, ok)
	}
	for _, bad := range []string{
		"001-0001",
		"d7q2m9x4d1f8a",
		"d7q2m9x4d1f8a:",
		"D7Q2M9X4D1F8A:7a1e4c92-3b5f-4d6a-8e20-9f1c7b3a5d48",
		"d7q2m9x4d1f8a:7A1E4C92-3B5F-4D6A-8E20-9F1C7B3A5D48", // uppercase UUID
		"d7q2m9x4d1f8a:7a1e4c92-3b5f-1d6a-8e20-9f1c7b3a5d48", // version 1
		"d7q2m9x4d1f8a:7a1e4c92-3b5f-4d6a-ce20-9f1c7b3a5d48", // wrong variant
		"d7q2m9x4d1f8a:7a1e4c923b5f4d6a8e209f1c7b3a5d48",     // no hyphens
		"d7q2m9x4d1f8a:7a1e4c92-3b5f-4d6a-8e20-9f1c7b3a5d48:x",
		" d7q2m9x4d1f8a:7a1e4c92-3b5f-4d6a-8e20-9f1c7b3a5d48",
		"acct-d7q2m9x4d1f8a",
	} {
		if ValidVN(bad) {
			t.Errorf("ValidVN(%q) = true", bad)
		}
	}
}

func TestGeneratedNamesAreReadable(t *testing.T) {
	pattern := regexp.MustCompile(`^[a-z]+-[a-z]+-[0-9]{4}$`)
	for range 200 {
		n, err := GenerateName()
		if err != nil || !pattern.MatchString(n) || strings.TrimSpace(n) == "" {
			t.Fatalf("GenerateName() = %q, %v", n, err)
		}
	}
}
