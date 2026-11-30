// Version 1 of the persisted host sessions file stored beside users.json.

package v1

import "time"

// Session is the on-disk JSON representation of a host login.
type Session struct {
	ID           string       `json:"id"`
	UserID       string       `json:"userID"`
	AccountEpoch int          `json:"accountEpoch,omitzero"`
	CreatedAt    time.Time    `json:"createdAt"`
	ExpiresAt    time.Time    `json:"expiresAt"`
	Source       string       `json:"source"`
	IP           string       `json:"ip"`
	UserAgent    string       `json:"userAgent"`
	TokenHash    [32]HashByte `json:"tokenHash"`
}

// HashByte is one byte of a SHA-256 token hash. encoding/json/v2 writes an
// array of a named byte type as an array of numbers, the form encoding/json v1
// wrote for [32]byte, while it writes [32]byte itself as a base64 string.
type HashByte uint8

// SessionsFile is the on-disk JSON structure of the host sessions file.
type SessionsFile struct {
	Version  int       `json:"version"`
	Sessions []Session `json:"sessions"`
}
