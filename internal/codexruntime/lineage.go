package codexruntime

import (
	"errors"
	"fmt"
)

// lineage refuses a request that the qualified host does not mark as coming
// from a root chat: only root chats are supported until forks and subagents
// are proven (§11).
var lineage = qualifiedRoot

// Qualified host versions. Each one's encoding was read from its source; a
// different version is refused until it is read again.
var qualifiedVersions = map[string]bool{"0.167.1": true}

// lineageKeys mark a fork or a spawned subagent in the turn metadata. A root
// omits them; present in any form, even null or empty, they refuse.
var lineageKeys = []string{"forked_from_thread_id", "forked_from_ordinal_exclusive", "parent_thread_id", "subagent_kind"}

// rootSource is the one thread_source value a root chat may carry
// (protocol.rs ThreadSource::User); the key may also be omitted.
const rootSource = "user"

var errNotRoot = errors.New("only a root Codex chat can use the number; forks, subagents and other thread sources are not supported yet")

// qualifiedRoot reads Codex 0.167.1's encoding (core/mcp_tool_call.rs,
// core/turn_metadata.rs): _meta.threadId and _meta.sessionId, and the
// x-codex-turn-metadata object inside _meta, whose thread_id, session_id and
// turn_id must agree with them.
func qualifiedRoot(meta map[string]any) error {
	tm, ok := meta["x-codex-turn-metadata"].(map[string]any)
	if !ok {
		return errors.New("the host's turn metadata is missing or malformed")
	}
	version, _ := tm["codex_version"].(string)
	if !qualifiedVersions[version] {
		return fmt.Errorf("Codex %q is not a qualified host version", version)
	}
	for _, pair := range [][2]string{{"threadId", "thread_id"}, {"sessionId", "session_id"}} {
		a, okA := meta[pair[0]].(string)
		b, okB := tm[pair[1]].(string)
		if !okA || !okB || a == "" || a != b {
			return fmt.Errorf("the host's %s and turn metadata %s disagree or are malformed", pair[0], pair[1])
		}
	}
	if turn, ok := tm["turn_id"].(string); !ok || turn == "" {
		return errors.New("the host's turn metadata has no turn_id")
	}
	for _, k := range lineageKeys {
		if _, present := tm[k]; present {
			return errNotRoot
		}
	}
	if source, present := tm["thread_source"]; present && source != rootSource {
		return errNotRoot
	}
	return nil
}
