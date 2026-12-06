//go:build distributed

package main

import (
	"errors"
	"time"

	"github.com/alpenlogic/number-five/internal/license"
)

// distributedBuild marks the build that can check a license (§14).
const distributedBuild = true

// A distributed build with requireLicense runs under a license the owner signed.
// licensePublicKey is the owner's base64 Ed25519 verification key, set at
// build time: go build -tags distributed -ldflags "-X main.licensePublicKey=KEY".
var licensePublicKey string

func loadLicense(path string, now time.Time) (*license.License, error) {
	if licensePublicKey == "" {
		return nil, errors.New("this distributed build has no license verification key")
	}
	key, err := license.ParsePublicKey(licensePublicKey)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return nil, errors.New("set licenseFile: a distributed switch needs its license")
	}
	l, err := license.Load(path, key, now)
	if err != nil {
		return nil, err
	}
	return &l, nil
}
