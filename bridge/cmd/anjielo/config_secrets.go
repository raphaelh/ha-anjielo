package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// secret returns the value of the environment variable name, or else the
// trimmed content of the file named by name+"_FILE". Neither set: "".
// A _FILE that cannot be read is an error (it was asked for explicitly).
func secret(name string) (string, error) {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v, nil
	}
	path := os.Getenv(name + "_FILE")
	if path == "" {
		return "", nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s_FILE: %w", name, err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// loadOrCreateToken reads the API token from path; if the file is missing or
// empty, it generates a random token and stores it there (mode 0600), so the
// API and RTSP server are never left open by default.
func loadOrCreateToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			return tok, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("API_TOKEN_FILE: %w", err)
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("cannot store the generated API token (set API_TOKEN or a writable API_TOKEN_FILE): %w", err)
	}
	slog.Info("API token generated", "file", path)
	return tok, nil
}
