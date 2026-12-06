// Package vphoneskill embeds the canonical portable package without a second copy.
package vphoneskill

import "embed"

//go:embed SKILL.md references/*.md prompts/*.md scripts/bootstrap.py
var Files embed.FS
