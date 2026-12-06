//go:build !codexruntime

package main

// codexRuntimeBuilt is false in every ordinary build: an assigned Codex
// number keeps the configuration-only refusal (§11). Build with
// -tags codexruntime only to stage the experimental runtime.
const codexRuntimeBuilt = false
