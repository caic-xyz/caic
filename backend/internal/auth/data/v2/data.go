// Package v2 defines version 2 of the persisted users, account fences, and host sessions schemas.
package v2

import "github.com/maruel/apisdkgen/apitime"

// Version is the version field value of every file in this schema.
const Version = 2

// Role is a persisted application role. An absent role means RoleMember.
type Role string

// Persisted application roles.
const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// Provider identifies the stored login identity provider.
type Provider string

// User is the on-disk JSON representation of a user.
type User struct {
	ID           string       `json:"id"`
	Role         Role         `json:"role,omitempty"`
	Disabled     bool         `json:"disabled,omitzero"`
	AccountEpoch int          `json:"accountEpoch,omitzero"`
	Provider     Provider     `json:"provider"`
	ProviderID   string       `json:"providerID"`
	Username     string       `json:"username"`
	AvatarURL    string       `json:"avatarURL,omitempty"`
	AccessToken  string       `json:"accessToken"`
	RefreshToken string       `json:"refreshToken,omitempty"`
	TokenExpiry  apitime.Time `json:"tokenExpiry,omitzero"` // Zero means no expiry.
	CreatedAt    apitime.Time `json:"createdAt"`
	LastSeenAt   apitime.Time `json:"lastSeenAt"`
}

// UsersFile is the on-disk JSON structure.
type UsersFile struct {
	Version int    `json:"version"`
	Users   []User `json:"users"`
}
