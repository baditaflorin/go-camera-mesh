package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

// The room id is the capability to join, so it is remembered in a private file:
// `camhub up` tomorrow gives the same room, and links already shown keep working.

type savedState struct {
	Room string `json:"room"`
}

// statePath is $CAMHUB_STATE, or camhub/state.json in the user config directory.
func statePath() (string, error) {
	if p := os.Getenv("CAMHUB_STATE"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "camhub", "state.json"), nil
}

// loadRoom returns the saved room id, or "" when there is none (or it is not valid).
func loadRoom() string {
	p, err := statePath()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	var st savedState
	if json.Unmarshal(b, &st) != nil || !protocol.ValidRoomID(st.Room) {
		return ""
	}
	return st.Room
}

func saveRoom(id string) error {
	p, err := statePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(savedState{Room: id})
	return os.WriteFile(p, b, 0o600)
}

// resolveRoom picks the room to use. An explicit id wins and is not saved. Otherwise the
// saved room is reused, and a new one is created and saved when there is none or fresh is set.
func resolveRoom(explicit string, fresh bool) (id string, created bool, err error) {
	if explicit != "" {
		if !protocol.ValidRoomID(explicit) {
			return "", false, errors.New("-room is not a valid room id")
		}
		return explicit, false, nil
	}
	if !fresh {
		if id = loadRoom(); id != "" {
			return id, false, nil
		}
	}
	if id, err = protocol.NewRoomID(); err != nil {
		return "", false, err
	}
	if err = saveRoom(id); err != nil {
		return "", false, err
	}
	return id, true, nil
}
