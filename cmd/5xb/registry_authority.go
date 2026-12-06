package main

import (
	"encoding/json"
	"errors"
	"github.com/alpenlogic/number-five/internal/address"
	"io"
	"os"
	"path/filepath"
)

type registryAuthority struct {
	Version  int    `json:"version"`
	SwitchID string `json:"switchId"`
}

func authorityPath(database string) string { return database + ".authority" }

func readAuthority(path string) (*registryAuthority, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return nil, errors.New("administrative authority marker is invalid or unavailable")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot read administrative authority marker")
	}
	defer f.Close()
	var authority registryAuthority
	decoder := json.NewDecoder(io.LimitReader(f, 4097))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&authority) != nil || authority.Version != 2 || !address.ValidID(authority.SwitchID) {
		return nil, errors.New("invalid administrative authority marker")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return nil, errors.New("invalid administrative authority marker")
	}
	return &authority, nil
}

func rememberAuthority(path, id string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return errors.New("cannot create administrative authority directory")
	}
	data, err := json.Marshal(registryAuthority{Version: 2, SwitchID: id})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".registry-authority-*")
	if err != nil {
		return errors.New("cannot prepare administrative authority marker")
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(append(data, '\n'))
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err != nil {
		return errors.New("cannot persist administrative authority marker")
	}
	// Publish complete bytes without replacing another opener's claim. A reader
	// never sees a half-written marker, including during concurrent first opens.
	if err := os.Link(f.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return errors.New("cannot publish administrative authority marker")
	}
	authority, err := readAuthority(path)
	if err != nil || authority == nil || authority.SwitchID != id {
		return errors.New("administrative registry authority conflicts; explicit migration required")
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return errors.New("cannot sync administrative authority directory")
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return errors.New("cannot sync administrative authority marker")
	}
	return nil
}
