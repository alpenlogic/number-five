//go:build !(production && privateaudit)

package main

// trunkBuild reports whether this build may trunk (§12): every build but
// the private-audit one.
const trunkBuild = true
