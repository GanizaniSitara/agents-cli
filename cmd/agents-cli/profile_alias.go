//go:build windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

func profileKey(path string) string {
	return strings.ToLower(filepath.Clean(path))
}

func readProfileAliases(tool string) map[string]string {
	raw, err := os.ReadFile(filepath.Join(dataDir(), tool+"-profiles.json"))
	var profiles map[string]string
	if err != nil || json.Unmarshal(raw, &profiles) != nil {
		return nil
	}
	aliases := make(map[string]string, len(profiles))
	for path, label := range profiles {
		if filepath.IsAbs(path) {
			aliases[profileKey(path)] = strings.TrimSpace(label)
		}
	}
	return aliases
}

func (s Session) displayTool() string {
	if s.Tool == "codex" || s.Tool == "vibe" {
		return firstNonEmpty(s.Variant, s.Tool)
	}
	return s.Tool
}
