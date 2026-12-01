// Version 2 of the persisted host sessions file stored beside users.json.

package v2

import "github.com/maruel/apisdkgen/apidto"

// Session is the on-disk JSON representation of a host login.
type Session struct {
	ID           string      `json:"id"`
	UserID       string      `json:"userID"`
	AccountEpoch int         `json:"accountEpoch,omitzero"`
	CreatedAt    apidto.Time `json:"createdAt"`
	ExpiresAt    apidto.Time `json:"expiresAt"`
	Source       string      `json:"source"`
	IP           string      `json:"ip"`
	UserAgent    string      `json:"userAgent"`
	TokenHash    [32]byte    `json:"tokenHash"` // SHA-256 of the token, base64.
}

// SessionsFile is the on-disk JSON structure of the host sessions file.
type SessionsFile struct {
	Version  int       `json:"version"`
	Sessions []Session `json:"sessions"`
}
