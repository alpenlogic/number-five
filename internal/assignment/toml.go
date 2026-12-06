package assignment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/pelletier/go-toml/v2"
)

func fragmentKind(kind string) bool {
	return kind == KindJSONMember || kind == KindJSONElement || kind == KindTOMLTable
}

// Only a complete, separately delimited MCP table is owned. A real TOML
// parser checks collisions even with dotted/quoted keys or inline tables;
// user configuration is never reserialized.
func tomlBlock(f Fragment) ([]byte, error) {
	if len(f.Key) != 2 || f.Key[0] != "mcp_servers" || f.Key[1] == "" {
		return nil, errors.New("a TOML fragment must name one mcp_servers table")
	}
	var value map[string]any
	if err := json.Unmarshal(f.Value, &value); err != nil || value == nil {
		return nil, errors.New("a TOML table fragment needs a JSON object")
	}
	data, err := toml.Marshal(map[string]any{"mcp_servers": map[string]any{f.Key[1]: value}})
	if err != nil {
		return nil, err
	}
	// The encoder writes an empty parent header too. Omit it: an existing
	// project may already declare [mcp_servers] explicitly.
	data = bytes.TrimPrefix(data, []byte("[mcp_servers]\n"))
	hash, err := canonical(f.Value)
	if err != nil {
		return nil, err
	}
	decoded, err := tomlValue(data, f.Key)
	if err != nil {
		return nil, err
	}
	roundTrip, err := json.Marshal(decoded)
	if err != nil {
		return nil, err
	}
	if h, err := canonical(roundTrip); err != nil || h != hash {
		return nil, errors.New("fragment value cannot round-trip as a TOML table")
	}
	return []byte("\n# BEGIN vSwitch " + hash + "\n" + string(data) + "# END vSwitch " + hash + "\n"), nil
}

func readTOML(path string) ([]byte, os.FileMode, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, 0600, nil
	}
	if err != nil {
		return nil, 0, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	return raw, st.Mode().Perm(), nil
}

func tomlValue(raw []byte, key []string) (any, error) {
	var document map[string]any
	if err := toml.Unmarshal(raw, &document); err != nil {
		// Parser diagnostics can quote configuration values, including secrets.
		return nil, errors.New("configuration is not valid TOML; nothing was changed")
	}
	var cur any = document
	for _, k := range key {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, ErrCollision
		}
		cur, ok = obj[k]
		if !ok {
			return nil, nil
		}
	}
	return cur, nil
}

func tomlInsertion(f Fragment) (path string, out []byte, mode os.FileMode, err error) {
	path, err = target(f.Path)
	if err != nil {
		return
	}
	raw, mode, err := readTOML(path)
	if err != nil {
		return "", nil, 0, err
	}
	value, err := tomlValue(raw, f.Key)
	if err != nil {
		return "", nil, 0, err
	}
	if value != nil {
		return "", nil, 0, fmt.Errorf("%w: %s %v", ErrCollision, f.Path, f.Key)
	}
	block, err := tomlBlock(f)
	if err != nil {
		return "", nil, 0, err
	}
	out = append(raw, block...)
	// Also catches parents declared as immutable inline tables, strings that
	// would absorb the appended block, and conflicting user table structures.
	if inserted, e := tomlValue(out, f.Key); e != nil || inserted == nil {
		if e == nil {
			e = errors.New("the managed TOML table could not be inserted")
		}
		err = e
		return "", nil, 0, err
	}
	return path, out, mode, nil
}

func applyTOML(f Fragment) (committed, created bool, err error) {
	path, out, mode, err := tomlInsertion(f)
	if err != nil {
		return false, false, err
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		if created, err := publishNew(path, out, mode); created || err != nil {
			return created, created, err
		}
		// Another writer won exclusive creation. Recheck and preserve its bytes,
		// and never claim ownership of its file or directory.
		path, out, mode, err = tomlInsertion(f)
		if err != nil {
			return false, false, err
		}
	}
	committed, err = writeAtomic(path, out, mode)
	return committed, false, err
}

func removeTOML(f Fragment) (string, error) {
	path, err := target(f.Path)
	if err != nil {
		return "", err
	}
	raw, mode, err := readTOML(path)
	if err != nil {
		return "", err
	}
	value, err := tomlValue(raw, f.Key)
	if err != nil {
		return FragmentEdited, nil // malformed or structurally edited: preserve
	}
	if value == nil {
		return FragmentMissing, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return FragmentEdited, nil
	}
	hash, err := canonical(encoded)
	if err != nil || hash != f.SHA256 {
		return FragmentEdited, nil
	}
	block, err := tomlBlock(f)
	if err != nil {
		return "", err
	}
	if bytes.Count(raw, block) != 1 {
		return FragmentEdited, nil
	}
	out := bytes.Replace(raw, block, nil, 1)
	// Never leave malformed TOML or remove a table that is also defined by
	// dotted keys or descendants outside our exact owned block.
	if remaining, err := tomlValue(out, f.Key); err != nil || remaining != nil {
		return FragmentEdited, nil
	}
	if _, err := writeAtomic(path, out, mode); err != nil {
		return "", err
	}
	return FragmentRemoved, nil
}
