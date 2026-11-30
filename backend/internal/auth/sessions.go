// Persistent host sessions bind credentials to users and expiry with individual revocation.

package auth

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	v1 "github.com/caic-xyz/caic/backend/internal/auth/data/v1"
	v2 "github.com/caic-xyz/caic/backend/internal/auth/data/v2"
	"github.com/maruel/apisdkgen/apitime"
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

func loadSessions(path string) (out []Session, retErr error) {
	f, err := os.Open(path) //nolint:gosec // Startup-owned path beside the users file.
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open sessions: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, f.Close()) }()
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read sessions: %w", err)
	}
	data, err := decodeSessionsFile(raw)
	if err != nil {
		return nil, err
	}
	out = make([]Session, len(data.Sessions))
	for i := range data.Sessions {
		r := &data.Sessions[i]
		out[i] = Session{ID: r.ID, UserID: r.UserID, AccountEpoch: r.AccountEpoch, CreatedAt: r.CreatedAt.AsTime(), ExpiresAt: r.ExpiresAt.AsTime(), Source: r.Source, IP: r.IP, UserAgent: r.UserAgent, TokenHash: r.TokenHash}
	}
	return out, nil
}

// decodeSessionsFile reads the sessions file and migrates version 1, which
// stored times as RFC 3339 strings.
func decodeSessionsFile(raw []byte) (*v2.SessionsFile, error) {
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, fmt.Errorf("read sessions: %w", err)
	}
	switch head.Version {
	case v2.Version:
		var data v2.SessionsFile
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, fmt.Errorf("read sessions: %w", err)
		}
		return &data, nil
	case v1.Version:
		// TODO(2026-12-07): delete v1 once this date has passed and two release tags contain v2.
		var data v1.SessionsFile
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, fmt.Errorf("read sessions: %w", err)
		}
		out := &v2.SessionsFile{Version: v2.Version}
		if data.Sessions != nil {
			out.Sessions = make([]v2.Session, len(data.Sessions))
		}
		for i := range data.Sessions {
			r := &data.Sessions[i]
			out.Sessions[i] = v2.Session{ID: r.ID, UserID: r.UserID, AccountEpoch: r.AccountEpoch, CreatedAt: apitime.FromTime(r.CreatedAt), ExpiresAt: apitime.FromTime(r.ExpiresAt), Source: r.Source, IP: r.IP, UserAgent: r.UserAgent}
			for j, b := range r.TokenHash {
				out.Sessions[i].TokenHash[j] = byte(b)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported sessions version %d", head.Version)
	}
}

func saveSessions(path string, sessions []Session) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".sessions-*")
	if err != nil {
		return fmt.Errorf("create sessions: %w", err)
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	records := make([]v2.Session, len(sessions))
	for i := range sessions {
		r := &sessions[i]
		records[i] = v2.Session{ID: r.ID, UserID: r.UserID, AccountEpoch: r.AccountEpoch, CreatedAt: apitime.FromTime(r.CreatedAt), ExpiresAt: apitime.FromTime(r.ExpiresAt), Source: r.Source, IP: r.IP, UserAgent: r.UserAgent, TokenHash: r.TokenHash}
	}
	data, err := json.Marshal(v2.SessionsFile{Version: v2.Version, Sessions: records})
	if err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return fmt.Errorf("write sessions: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("replace sessions: %w", err)
	}
	return nil
}
