package address

import (
	"crypto/rand"
	"fmt"
	"math/big"
)

// Generated display names are readable and local: two short words and four
// digits, such as "quiet-harbor-4821". They are presentation only, not
// unique and never proof of identity.
var adjectives = []string{
	"amber", "brave", "bright", "calm", "clever", "coral", "crisp", "deep",
	"eager", "early", "fair", "fast", "gentle", "glad", "golden", "green",
	"happy", "hidden", "jolly", "keen", "kind", "lively", "lucky", "mellow",
	"misty", "noble", "patient", "plain", "proud", "quick", "quiet", "rapid",
	"rare", "ready", "silent", "silver", "simple", "smooth", "solid", "steady",
	"still", "sunny", "swift", "tidy", "true", "vivid", "warm", "wise",
}

var nouns = []string{
	"anchor", "aspen", "beacon", "birch", "brook", "canyon", "cedar", "cloud",
	"comet", "delta", "ember", "falcon", "fern", "field", "fjord", "forest",
	"garden", "glacier", "grove", "harbor", "heron", "island", "lake", "lantern",
	"maple", "meadow", "mesa", "orchard", "otter", "pebble", "pine", "prairie",
	"quarry", "raven", "reef", "ridge", "river", "sparrow", "spruce", "summit",
	"thicket", "tide", "trail", "valley", "willow", "wren", "yarrow", "zephyr",
}

func pick(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0, err
	}
	return int(v.Int64()), nil
}

// GenerateName returns a random readable display name.
func GenerateName() (string, error) {
	a, err := pick(len(adjectives))
	if err != nil {
		return "", err
	}
	n, err := pick(len(nouns))
	if err != nil {
		return "", err
	}
	d, err := pick(10000)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%s-%04d", adjectives[a], nouns[n], d), nil
}
