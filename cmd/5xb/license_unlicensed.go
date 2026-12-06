//go:build !distributed

package main

import (
	"github.com/alpenlogic/number-five/internal/license"
	"time"
)

// distributedBuild marks the build that can check a license (§14).
const distributedBuild = false

// Developer builds run unlicensed: no license is read, and nothing expires.
func loadLicense(string, time.Time) (*license.License, error) { return nil, nil }
