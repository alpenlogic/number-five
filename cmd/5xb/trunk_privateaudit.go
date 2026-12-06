//go:build production && privateaudit

package main

// The first trunk increment does not carry calls through a switch that
// contains the private audit recorder (§12).
const trunkBuild = false
