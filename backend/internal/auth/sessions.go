// Persistent host sessions bind credentials to users and expiry with individual revocation.

package auth

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	v1 "github.com/caic-xyz/caic/backend/internal/auth/data/v1"
	v2 "github.com/caic-xyz/caic/backend/internal/auth/data/v2"
	"github.com/maruel/apisdkgen/apidto"
)

// SessionInfo describes the device that receives a normal host session.
type SessionInfo struct {
	Source    string
	IP        string
	UserAgent string
}

// Session is a persisted host login, independent of MCP authorization grants.
type Session struct {
	ID           string
	UserID       string
	AccountEpoch int
	CreatedAt    time.Time
	ExpiresAt    time.Time
	Source       string
	IP           string
	UserAgent    string
	TokenHash    [32]byte
}

// loadSessions reads path and reports whether it holds an older version.
func loadSessions(path string) (out []Session, old bool, retErr error) {
	f, err := os.Open(path) //nolint:gosec // Startup-owned path beside the users file.
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("open sessions: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, f.Close()) }()
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, false, fmt.Errorf("read sessions: %w", err)
	}
	data, old, err := decodeSessionsFile(raw)
	if err != nil {
		return nil, false, err
	}
	out = make([]Session, len(data.Sessions))
	for i := range data.Sessions {
		r := &data.Sessions[i]
		out[i] = Session{ID: r.ID, UserID: r.UserID, AccountEpoch: r.AccountEpoch, CreatedAt: r.CreatedAt.AsTime(), ExpiresAt: r.ExpiresAt.AsTime(), Source: r.Source, IP: r.IP, UserAgent: r.UserAgent, TokenHash: r.TokenHash}
	}
	return out, old, nil
}

// decodeSessionsFile reads the sessions file, migrates version 1, which stored
// times as RFC 3339 strings, and reports whether raw held an older version.
func decodeSessionsFile(raw []byte) (*v2.SessionsFile, bool, error) {
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, false, fmt.Errorf("read sessions: %w", err)
	}
	switch head.Version {
	case v2.Version:
		var data v2.SessionsFile
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, false, fmt.Errorf("read sessions: %w", err)
		}
		return &data, false, nil
	case v1.Version:
		// TODO: delete v1 once the first release tag that writes v2 is more than 90 days old.
		var data v1.SessionsFile
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, false, fmt.Errorf("read sessions: %w", err)
		}
		out := &v2.SessionsFile{Version: v2.Version}
		if data.Sessions != nil {
			out.Sessions = make([]v2.Session, len(data.Sessions))
		}
		for i := range data.Sessions {
			r := &data.Sessions[i]
			out.Sessions[i] = v2.Session{ID: r.ID, UserID: r.UserID, AccountEpoch: r.AccountEpoch, CreatedAt: apidto.FromTime(r.CreatedAt), ExpiresAt: apidto.FromTime(r.ExpiresAt), Source: r.Source, IP: r.IP, UserAgent: r.UserAgent}
			for j, b := range r.TokenHash {
				out.Sessions[i].TokenHash[j] = byte(b)
			}
		}
		return out, true, nil
	default:
		return nil, false, fmt.Errorf("unsupported sessions version %d", head.Version)
	}
}
