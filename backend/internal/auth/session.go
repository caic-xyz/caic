// Instance roles distinguish configured super administration; JWT validation binds credentials to persistent sessions.

// Package auth manages caic user sessions, instance roles, and OAuth login identity.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"
)

// StateCookieName is the name of the CSRF state cookie.
const StateCookieName = "caic_oauth_state"

// jwtHeader is the fixed base64url-encoded JWT header for HS256.
var jwtHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

// jwtPayload is the JSON structure for the JWT payload.
type jwtPayload struct {
	SessionID string `json:"sid"`
	UserID    string `json:"uid"`
	Provider  string `json:"prv"`
	Username  string `json:"usr"`
	IssuedAt  int64  `json:"iat"`
	Expiry    int64  `json:"exp"`
}

// validateToken parses and verifies a JWT. Returns Claims or an error.
func validateToken(token string, secret []byte) (*claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != jwtHeader {
		return nil, errors.New("invalid jwt format")
	}
	sigInput := parts[0] + "." + parts[1]
	expectedSig := hmacSHA256(secret, sigInput)
	if !hmac.Equal([]byte(expectedSig), []byte(parts[2])) {
		return nil, errors.New("invalid jwt signature")
	}
	payloadJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode jwt payload: %w", err)
	}
	var payload jwtPayload
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		return nil, fmt.Errorf("parse jwt payload: %w", err)
	}
	if payload.SessionID == "" || payload.UserID == "" || payload.IssuedAt <= 0 || payload.Expiry <= payload.IssuedAt || time.Now().Unix() >= payload.Expiry {
		return nil, errors.New("jwt expired")
	}
	return &claims{
		SessionID: payload.SessionID,
		UserID:    payload.UserID,
		Provider:  Provider(payload.Provider),
		Username:  payload.Username,
		IssuedAt:  time.Unix(payload.IssuedAt, 0),
		Expiry:    time.Unix(payload.Expiry, 0),
	}, nil
}

func hmacSHA256(secret []byte, data string) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(data))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// User represents an authenticated caic user.
type User struct {
	ID           string // "usr_<ksid>"
	Role         Role   // instance authority, independent of provider tokens
	Disabled     bool
	AccountEpoch int      // invalidates sessions permanently when an account is disabled
	Provider     Provider // "github" | "gitlab" | "google"
	ProviderID   string   // provider's stable user ID as string
	GitLabURL    string   // instance of a GitLab user, set by the Store; ProviderID is unique only within it
	Username     string
	AvatarURL    string
	AccessToken  string    // OAuth access token for provider/forge API calls
	RefreshToken string    // empty for GitHub; set for GitLab and Google
	TokenExpiry  time.Time // zero value means no expiry
	CreatedAt    time.Time
	LastSeenAt   time.Time
}

// selector returns the provider:account-id of u on a server whose GitLab instance
// is gitLabURL, or "" for a user of another instance, who cannot sign in there.
func (u *User) selector(gitLabURL string) string {
	if u.Provider == ProviderGitLab && u.GitLabURL != gitLabURL {
		return ""
	}
	return string(u.Provider) + ":" + u.ProviderID
}

// Role identifies effective instance authority. Super administration is derived
// only from startup configuration; an absent stored application role means member.
type Role string

// IsAdmin reports routine instance administration authority.
func (r Role) IsAdmin() bool { return r == RoleAdmin || r == RoleSuperAdmin }

// Instance roles do not grant task or credential access on their own.
const (
	RoleAdmin      Role = "admin"
	RoleMember     Role = "member"
	RoleSuperAdmin Role = "super_admin"
)

// ValidateSuperAdmin checks an optional stable provider account selector.
func ValidateSuperAdmin(value string) error {
	if value == "" {
		return nil
	}
	provider, id, ok := strings.Cut(value, ":")
	if !ok || id == "" || strings.ContainsAny(id, ": \t\r\n") {
		return errors.New("super_admin must be provider:stable-account-id")
	}
	switch Provider(provider) {
	case ProviderGitHub, ProviderGitLab, ProviderGoogle:
		return nil
	default:
		return errors.New("super_admin provider must be github, gitlab, or google")
	}
}

// claims are the fields embedded in the JWT payload.
type claims struct {
	SessionID string
	UserID    string
	Provider  Provider
	Username  string
	IssuedAt  time.Time
	Expiry    time.Time
}
