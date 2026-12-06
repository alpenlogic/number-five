package assignment

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"slices"
)

// ReplaceFragment swaps the installed fragment old for one with key and
// value, in the same file and, for an array element, at the same position.
// It is how 5xb-migrate moves a project to the new names without
// reinstalling it.
//
// It replaces only content that still matches old's recorded hash; a rerun
// that finds the replacement already there reports FragmentApplied. It
// reports FragmentEdited when the place holds something else and
// FragmentMissing when it is empty, and changes nothing then. With write
// false it only reports. The returned fragment is old with the new key,
// value and hash.
func ReplaceFragment(old Fragment, key []string, value json.RawMessage, write bool) (Fragment, string, error) {
	next := old
	next.Key, next.Value = slices.Clone(key), value
	var err error
	if next.SHA256, err = canonical(value); err != nil {
		return old, "", err
	}
	if old.State != FragmentApplied || len(key) != len(old.Key) {
		return old, "", errors.New("only an applied fragment can be replaced, at the same depth")
	}
	if old.Kind == KindTOMLTable {
		outcome, err := replaceTOML(old, next, write)
		return next, outcome, err
	}
	if old.Kind == KindJSONElement && !slices.Equal(key, old.Key) {
		return old, "", errors.New("an array element is replaced within the same array")
	}
	path, err := target(old.Path)
	if err != nil {
		return old, "", err
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return next, FragmentMissing, nil
	}
	if err != nil {
		return old, "", err
	}
	st, err := os.Stat(path)
	if err != nil {
		return old, "", err
	}
	var out []byte
	outcome := FragmentMissing
	switch old.Kind {
	case KindJSONMember:
		if cur := valueAt(raw, next.Key); cur != nil {
			if h, err := canonical(cur); err == nil && h == next.SHA256 {
				return next, FragmentApplied, nil
			}
			if !slices.Equal(key, old.Key) {
				return next, FragmentEdited, nil // the new name is taken
			}
		}
		cur := valueAt(raw, old.Key)
		if cur == nil {
			return next, FragmentMissing, nil
		}
		if h, err := canonical(cur); err != nil || h != old.SHA256 {
			return next, FragmentEdited, nil
		}
		if out, err = edit(raw, old.Key, false, func(json.RawMessage) (json.RawMessage, error) { return nil, nil }); err != nil {
			return old, "", err
		}
		if out, err = edit(out, next.Key, true, func(json.RawMessage) (json.RawMessage, error) { return value, nil }); err != nil {
			return old, "", err
		}
	case KindJSONElement:
		out, err = edit(raw, old.Key, false, func(cur json.RawMessage) (json.RawMessage, error) {
			var arr []json.RawMessage
			if cur == nil || json.Unmarshal(cur, &arr) != nil {
				outcome = FragmentEdited
				return cur, nil
			}
			at := -1
			for i, el := range arr {
				h, err := canonical(el)
				if err != nil {
					continue
				}
				if h == next.SHA256 {
					outcome = FragmentApplied
					return cur, nil
				}
				if h == old.SHA256 && at < 0 {
					at = i
				}
			}
			if at < 0 {
				return cur, nil
			}
			arr[at] = value
			outcome = "replace"
			return json.Marshal(arr)
		})
		if errors.Is(err, errNotFound) {
			return next, FragmentMissing, nil
		}
		if err != nil {
			return old, "", err
		}
		if outcome != "replace" {
			return next, outcome, nil
		}
	default:
		return old, "", errors.New("unknown fragment kind")
	}
	if write {
		if _, err := writeConfig(path, out, st.Mode().Perm()); err != nil {
			return old, "", err
		}
	}
	return next, FragmentApplied, nil
}

// valueAt is the value at key in a JSON object, or nil.
func valueAt(raw []byte, key []string) json.RawMessage {
	var found json.RawMessage
	_, err := edit(raw, key, false, func(cur json.RawMessage) (json.RawMessage, error) {
		found = cur
		return cur, nil
	})
	if err != nil {
		return nil
	}
	return found
}

func replaceTOML(old, next Fragment, write bool) (string, error) {
	path, err := target(old.Path)
	if err != nil {
		return "", err
	}
	raw, mode, err := readTOML(path)
	if err != nil {
		return "", err
	}
	if raw == nil {
		return FragmentMissing, nil
	}
	newBlock, err := tomlBlock(next)
	if err != nil {
		return "", err
	}
	if bytes.Count(raw, newBlock) == 1 {
		return FragmentApplied, nil
	}
	value, err := tomlValue(raw, old.Key)
	if err != nil {
		return FragmentEdited, nil
	}
	if value == nil {
		return FragmentMissing, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return FragmentEdited, nil
	}
	if h, err := canonical(encoded); err != nil || h != old.SHA256 {
		return FragmentEdited, nil
	}
	oldBlock, err := tomlBlock(old)
	if err != nil {
		return "", err
	}
	if bytes.Count(raw, oldBlock) != 1 {
		return FragmentEdited, nil
	}
	if !slices.Equal(old.Key, next.Key) {
		if v, err := tomlValue(raw, next.Key); err != nil || v != nil {
			return FragmentEdited, nil // the new name is taken
		}
	}
	out := bytes.Replace(raw, oldBlock, newBlock, 1)
	if v, err := tomlValue(out, next.Key); err != nil || v == nil {
		return FragmentEdited, nil
	}
	if !slices.Equal(old.Key, next.Key) {
		if v, err := tomlValue(out, old.Key); err != nil || v != nil {
			return FragmentEdited, nil
		}
	}
	if write {
		if _, err := writeAtomic(path, out, mode); err != nil {
			return "", err
		}
	}
	return FragmentApplied, nil
}

// SaveManifest writes m as root's manifest after checking it, without the
// assignment lock: only for a directory no program uses yet, such as
// 5xb-migrate's private copy.
func SaveManifest(root string, m Manifest) error {
	if err := m.check(); err != nil {
		return err
	}
	return (&Store{root: root}).save(m)
}
