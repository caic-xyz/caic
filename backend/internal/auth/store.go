// Resolves account authority, persists roles, fences, and sessions, migrates old files; holds the local operator.

package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	v1 "github.com/caic-xyz/caic/backend/internal/auth/data/v1"
	v2 "github.com/caic-xyz/caic/backend/internal/auth/data/v2"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"
)

type usersFile struct {
	Users []User
}

// ErrAccountDisabled rejects new authority while an account is disabled.
var ErrAccountDisabled = errors.New("account is disabled")

type accountBinding struct {
	cancel context.CancelFunc
	done   chan struct{}
	work   bool
}
type ownerGenerationKey struct{}
type ownerGeneration struct {
	id    string
	epoch int
}

// LocalOperatorID identifies the implicit operator of an auth-free server. It
// is a stable contract: task ownership may persist it for auth-free work.
// Generated account IDs carry the "usr_" prefix and Open rejects a users file
// that claims this ID, so it never names a persisted account.
const LocalOperatorID = "local"

// CanAccessOwner reports whether the user may access work owned by ownerID. The
// local operator may access all work, a user their own and legacy unowned work.
func CanAccessOwner(userID, ownerID string) bool {
	return userID == LocalOperatorID || (userID != "" && (ownerID == "" || ownerID == userID))
}

var errLocalStore = errors.New("auth-free mode has no account or session files")

// Store manages the users.json file with in-memory caching, or the in-memory
// local operator of an auth-free server.
// All methods are safe for concurrent use.
type Store struct {
	path string // Immutable; empty for the local store

	mu         sync.Mutex
	file       usersFile
	sessions   []Session
	bindings   map[string]map[*accountBinding]struct{}
	superAdmin string
	gitLabURL  string // Instance that signs GitLab users in.
}

// Open loads identities and resolves superAdmin from an optional provider:account-id
// selector. A disabled configured account requires operator recovery, not implicit re-enablement.
// gitLabURL is the GitLab instance that signs users in. The accounts of another one
// stay, without their tokens, and no user of gitLabURL gets them.
//
// Open records gitLabURL in the GitLab accounts that do not tell their instance.
// Open rewrites a users or sessions file of an older version in the current
// one, so released data does not keep the old version on disk until the next
// change. A failed rewrite keeps the old file, which stays readable; Open logs
// the failure to log and still returns the store.
func Open(ctx context.Context, log *slog.Logger, path, superAdmin, gitLabURL string) (*Store, error) {
	if log == nil {
		return nil, errors.New("logger is required")
	}
	if path == "" {
		return nil, errors.New("users path is required")
	}
	if err := ValidateSuperAdmin(superAdmin); err != nil {
		return nil, err
	}
	f, rewriteUsers, err := loadUsersFile(path, gitLabURL)
	if err != nil {
		return nil, err
	}
	for i := range f.Users {
		u := &f.Users[i]
		if u.ID == LocalOperatorID {
			return nil, fmt.Errorf("user ID %q is reserved for the auth-free local operator", LocalOperatorID)
		}
		if u.Disabled && superAdmin != "" && u.selector(gitLabURL) == superAdmin {
			return nil, errors.New("configured super_admin is disabled; configure another identity and restart to recover through account administration")
		}
	}
	sessions, oldSessions, err := loadSessions(path + ".sessions")
	if err != nil {
		return nil, err
	}
	s := &Store{path: path, file: *f, sessions: sessions, bindings: make(map[string]map[*accountBinding]struct{}), superAdmin: superAdmin, gitLabURL: gitLabURL}
	if rewriteUsers {
		if err := s.saveUsersLocked(&s.file); err != nil {
			log.WarnContext(ctx, "cannot save the migrated users file; do not change gitlab.url until a start succeeds without this warning", "path", path, "err", err)
		}
	}
	if oldSessions {
		if err := s.saveSessionsLocked(s.sessions); err != nil {
			log.WarnContext(ctx, "cannot rewrite sessions file in the current version; keeping the old one", "path", path+".sessions", "err", err)
		}
	}
	return s, nil
}

// NewLocalStore returns the account store of an auth-free server. It holds one
// enabled administrator, [LocalOperatorID], without a provider identity, and never
// reads or writes files. Any change that would persist an account or session
// fails, so login and account administration are unavailable. Owner bindings
// work and admit every owner: no account can be disabled, and tasks recorded
// under an earlier authenticated configuration keep running.
func NewLocalStore() *Store {
	operator := User{ID: LocalOperatorID, Role: RoleAdmin, Username: LocalOperatorID}
	return &Store{file: usersFile{Users: []User{operator}}, bindings: make(map[string]map[*accountBinding]struct{})}
}

// Local reports whether s is the store of an auth-free server.
func (s *Store) Local() bool {
	return s.path == ""
}

// UpsertUser creates or updates a user matched by (Provider, ProviderID) and, for
// GitLab, the instance of the server.
// On create: generates a new "usr_<ksid>" ID and sets CreatedAt.
// On update: updates tokens, AvatarURL, Username, LastSeenAt.
// Returns the upserted User.
func (s *Store) UpsertUser(u *User) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	idx := slices.IndexFunc(s.file.Users, func(r User) bool {
		return r.selector(s.gitLabURL) == string(u.Provider)+":"+u.ProviderID
	})

	var rec User
	next := usersFile{Users: slices.Clone(s.file.Users)}
	if idx >= 0 {
		// Update existing.
		rec = s.file.Users[idx]
		if rec.Disabled {
			return User{}, ErrAccountDisabled
		}
		rec.Username = u.Username
		rec.AvatarURL = u.AvatarURL
		rec.AccessToken = u.AccessToken
		rec.RefreshToken = u.RefreshToken
		rec.TokenExpiry = u.TokenExpiry
		rec.LastSeenAt = now
		next.Users[idx] = rec
	} else {
		// Create new.
		rec = User{
			ID:           "usr_" + ksid.NewID().String(),
			Role:         RoleMember,
			Provider:     u.Provider,
			ProviderID:   u.ProviderID,
			Username:     u.Username,
			AvatarURL:    u.AvatarURL,
			AccessToken:  u.AccessToken,
			RefreshToken: u.RefreshToken,
			TokenExpiry:  u.TokenExpiry,
			CreatedAt:    now,
			LastSeenAt:   now,
		}
		if rec.Provider == ProviderGitLab {
			rec.GitLabURL = s.gitLabURL
		}
		next.Users = append(next.Users, rec)
	}

	if err := s.saveUsersLocked(&next); err != nil {
		return User{}, err
	}
	s.file = next
	return s.effectiveUser(&rec), nil
}

// Users returns account records with configuration-owned authority resolved.
func (s *Store) Users() []User {
	s.mu.Lock()
	defer s.mu.Unlock()
	users := slices.Clone(s.file.Users)
	for i := range users {
		users[i] = s.effectiveUser(&users[i])
	}
	return users
}

// SetRole persists an application-owned role before publishing it to readers.
// Configuration-owned super administrators cannot be changed. The final administrator
// cannot be demoted. Login and provider token refresh never assign roles.
func (s *Store) SetRole(id string, role Role) error {
	if role != RoleAdmin && role != RoleMember {
		return errors.New("role must be admin or member")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == id })
	if i < 0 {
		return os.ErrNotExist
	}
	if s.effectiveUser(&s.file.Users[i]).Role == RoleSuperAdmin {
		return errors.New("super_admin is owned by server configuration")
	}
	if s.file.Users[i].Role == role {
		return nil
	}
	if s.file.Users[i].Role == RoleAdmin && !s.file.Users[i].Disabled && role != RoleAdmin {
		n := 0
		for j := range s.file.Users {
			if s.effectiveUser(&s.file.Users[j]).Role.IsAdmin() && !s.file.Users[j].Disabled {
				n++
			}
		}
		if n == 1 {
			return errors.New("cannot demote the last administrator")
		}
	}
	next := usersFile{Users: slices.Clone(s.file.Users)}
	next.Users[i].Role = role
	if err := s.saveUsersLocked(&next); err != nil {
		return err
	}
	s.file = next
	return nil
}

// FindByID returns the user with the given internal ID, or false.
func (s *Store) FindByID(id string) (User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.file.Users {
		if s.file.Users[i].ID == id {
			return s.effectiveUser(&s.file.Users[i]), true
		}
	}
	return User{}, false
}

// IssueToken creates and persists a session before returning its signed credential and session metadata.
func (s *Store) IssueToken(u *User, secret []byte, ttl time.Duration, info SessionInfo) (credential string, recorded Session, retErr error) {
	return s.issueToken(u, secret, ttl, info, "")
}

// SessionUser resolves the active account and generation behind an approving session.
func (s *Store) SessionUser(userID, sid string) (User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionUserLocked(userID, sid)
}

// IssuePairedToken persists a derived session only while its approving session
// still has authority. Approval revocation and new session publication share a lock.
func (s *Store) IssuePairedToken(userID, sid string, secret []byte, ttl time.Duration, info SessionInfo) (credential string, recorded Session, retErr error) {
	u, ok := s.SessionUser(userID, sid)
	if !ok {
		return "", Session{}, ErrAccountDisabled
	}
	return s.issueToken(&u, secret, ttl, info, sid)
}

// Sessions lists the user's unexpired sessions, newest first.
func (s *Store) Sessions(userID string) []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Session{}
	u := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == userID })
	if u < 0 || s.file.Users[u].Disabled {
		return out
	}
	epoch := s.file.Users[u].AccountEpoch
	now := time.Now()
	for i := range s.sessions {
		p := &s.sessions[i]
		if p.UserID == userID && p.AccountEpoch == epoch && now.Before(p.ExpiresAt) {
			out = append(out, *p)
		}
	}
	slices.SortFunc(out, func(a, b Session) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out
}

// RevokeSession removes one owned session, persisting before returning success.
func (s *Store) RevokeSession(userID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.Clone(s.sessions)
	for i := range next {
		if next[i].ID == id && next[i].UserID == userID {
			next = slices.Delete(next, i, i+1)
			if err := s.saveSessionsLocked(next); err != nil {
				return err
			}
			s.sessions = next
			return nil
		}
	}
	return os.ErrNotExist
}

// ActiveUser returns the current identity only while it can authenticate.
func (s *Store) ActiveUser(id string) (User, bool) {
	u, ok := s.FindByID(id)
	return u, ok && !u.Disabled
}

// ActingUser returns the account for which ctx works: the request's user or,
// without one, the owner to which [Store.BindOwner] bound it. It returns false
// for an account that can no longer authenticate.
func (s *Store) ActingUser(ctx context.Context) (User, bool) {
	if u, ok := UserFromContext(ctx); ok {
		return s.ActiveUser(u.ID)
	}
	if owner, ok := ctx.Value(ownerGenerationKey{}).(ownerGeneration); ok {
		return s.ActiveUser(owner.id)
	}
	return User{}, false
}

// BindOwner binds work to the current account lifetime. Disablement cancels
// existing bindings. Re-enablement requires new bindings and new login sessions.
// An empty owner denotes existing operator work pending ownership migration.
func (s *Store) BindOwner(ctx context.Context, id string) (context.Context, context.CancelFunc, error) {
	return s.bindOwner(ctx, id, nil)
}

// BindUser attaches an authenticated request only to its original account generation.
func (s *Store) BindUser(ctx context.Context, u *User) (context.Context, context.CancelFunc, error) {
	return s.bindOwner(ctx, u.ID, &u.AccountEpoch)
}

// SetDisabled persists the account fence before cancelling its bound work.
// Disabled state is authoritative even if a caller cannot stop a runtime or
// revoke an external grant afterwards. Those side effects must finish before
// the caller reports suspension or allows re-enablement.
func (s *Store) SetDisabled(id string, disabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == id })
	if i < 0 {
		return os.ErrNotExist
	}
	if s.effectiveUser(&s.file.Users[i]).Role == RoleSuperAdmin {
		return errors.New("super_admin is owned by server configuration")
	}
	if s.file.Users[i].Disabled == disabled {
		return nil
	}
	if disabled && s.file.Users[i].Role == RoleAdmin {
		n := 0
		for j := range s.file.Users {
			if s.effectiveUser(&s.file.Users[j]).Role.IsAdmin() && !s.file.Users[j].Disabled {
				n++
			}
		}
		if n == 1 {
			return errors.New("cannot disable the last administrator")
		}
	}
	next := usersFile{Users: slices.Clone(s.file.Users)}
	next.Users[i].Disabled = disabled
	if disabled {
		next.Users[i].AccountEpoch++
	}
	if err := s.saveUsersLocked(&next); err != nil {
		return err
	}
	s.file = next
	if disabled {
		for b := range s.bindings[id] {
			b.cancel()
		}
	}
	return nil
}

// WaitOwner joins admitted owner work after its durable disablement fence.
// Cancellation stops admission; only explicit release certifies producer completion.
func (s *Store) WaitOwner(ctx context.Context, id string) error {
	s.mu.Lock()
	var pending []<-chan struct{}
	for b := range s.bindings[id] {
		if b.work {
			pending = append(pending, b.done)
		}
	}
	s.mu.Unlock()
	for _, done := range pending {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// WithAccountAuthority validates and holds an account generation through an
// external authority publication. Publish must not call back into Store.
func (s *Store) WithAccountAuthority(id string, epoch int, publish func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == id })
	if i < 0 || s.file.Users[i].Disabled || s.file.Users[i].AccountEpoch != epoch {
		return ErrAccountDisabled
	}
	return publish()
}

func (s *Store) bindOwner(ctx context.Context, id string, epoch *int) (context.Context, context.CancelFunc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if actor, ok := UserFromContext(ctx); ok {
		actorIndex := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == actor.ID })
		if actorIndex < 0 || s.file.Users[actorIndex].Disabled || s.file.Users[actorIndex].AccountEpoch != actor.AccountEpoch {
			return nil, nil, ErrAccountDisabled
		}
	}
	if original, ok := ctx.Value(ownerGenerationKey{}).(ownerGeneration); ok {
		index := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == original.id })
		if index < 0 || s.file.Users[index].Disabled || s.file.Users[index].AccountEpoch != original.epoch {
			return nil, nil, ErrAccountDisabled
		}
	}
	if id != "" {
		i := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == id })
		switch {
		case i >= 0:
			if s.file.Users[i].Disabled || (epoch != nil && s.file.Users[i].AccountEpoch != *epoch) {
				return nil, nil, ErrAccountDisabled
			}
			ctx = context.WithValue(ctx, ownerGenerationKey{}, ownerGeneration{id: id, epoch: s.file.Users[i].AccountEpoch})
		case !s.Local():
			return nil, nil, os.ErrNotExist
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	b := &accountBinding{cancel: cancel, done: make(chan struct{}), work: epoch == nil}
	if s.bindings[id] == nil {
		s.bindings[id] = make(map[*accountBinding]struct{})
	}
	s.bindings[id][b] = struct{}{}
	release := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, exists := s.bindings[id][b]; exists {
			delete(s.bindings[id], b)
			close(b.done)
		}
		if len(s.bindings[id]) == 0 {
			delete(s.bindings, id)
		}
	}
	return ctx, func() { cancel(); release() }, nil
}

func (s *Store) issueToken(u *User, secret []byte, ttl time.Duration, info SessionInfo, approver string) (credential string, recorded Session, retErr error) {
	now := time.Now().UTC()
	id := "ses_" + ksid.NewID().String()
	payload := jwtPayload{
		SessionID: id,
		UserID:    u.ID,
		Provider:  string(u.Provider),
		Username:  u.Username,
		IssuedAt:  now.Unix(),
		Expiry:    now.Add(ttl).Unix(),
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return "", Session{}, fmt.Errorf("marshal jwt payload: %w", err)
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(payloadJSON)
	sigInput := jwtHeader + "." + encodedPayload
	sig := hmacSHA256(secret, sigInput)
	token := sigInput + "." + sig
	session := Session{ID: id, UserID: u.ID, AccountEpoch: u.AccountEpoch, CreatedAt: now, ExpiresAt: time.Unix(payload.Expiry, 0).UTC(), Source: info.Source, IP: info.IP, UserAgent: info.UserAgent, TokenHash: sha256.Sum256([]byte(token))}
	if err := s.addSession(&session, approver); err != nil {
		return "", Session{}, err
	}
	return token, session, nil
}

// effectiveUser derives operator authority without persisting it as an application role.
func (s *Store) effectiveUser(record *User) User {
	u := *record
	if s.superAdmin != "" && u.selector(s.gitLabURL) == s.superAdmin {
		u.Role = RoleSuperAdmin
	}
	return u
}

// saveUsersLocked atomically replaces the users file with f; the local store
// has no file to write.
func (s *Store) saveUsersLocked(f *usersFile) error {
	if s.Local() {
		return errLocalStore
	}
	users := make([]v2.User, len(f.Users))
	if f.Users == nil {
		users = nil
	}
	for i := range f.Users {
		r := &f.Users[i]
		var role v2.Role
		if r.Role == RoleAdmin {
			role = v2.RoleAdmin
		}
		users[i] = v2.User{
			ID: r.ID, Role: role, Disabled: r.Disabled, AccountEpoch: r.AccountEpoch, Provider: v2.Provider(r.Provider), ProviderID: r.ProviderID, GitLabURL: r.GitLabURL,
			Username: r.Username, AvatarURL: r.AvatarURL,
			AccessToken: r.AccessToken, RefreshToken: r.RefreshToken, TokenExpiry: apidto.FromTime(r.TokenExpiry),
			CreatedAt: apidto.FromTime(r.CreatedAt), LastSeenAt: apidto.FromTime(r.LastSeenAt),
		}
	}
	data, err := json.Marshal(v2.UsersFile{Version: v2.Version, Users: users}, jsontext.WithIndent("  "))
	if err != nil {
		return fmt.Errorf("marshal users: %w", err)
	}
	data = append(data, '\n')
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write users: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename users: %w", err)
	}
	return nil
}

func (s *Store) sessionUserLocked(userID, sid string) (User, bool) {
	index := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == userID })
	if index < 0 || s.file.Users[index].Disabled {
		return User{}, false
	}
	u := s.file.Users[index]
	for i := range s.sessions {
		session := &s.sessions[i]
		if session.ID == sid && session.UserID == userID && session.AccountEpoch == u.AccountEpoch && time.Now().Before(session.ExpiresAt) {
			return s.effectiveUser(&u), true
		}
	}
	return User{}, false
}

func (s *Store) addSession(p *Session, approver string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == p.UserID })
	if i < 0 {
		return errors.New("session user not found")
	}
	if s.file.Users[i].Disabled || s.file.Users[i].AccountEpoch != p.AccountEpoch {
		return ErrAccountDisabled
	}
	if approver != "" {
		if _, ok := s.sessionUserLocked(p.UserID, approver); !ok {
			return ErrAccountDisabled
		}
	}
	next := make([]Session, 0, len(s.sessions)+1)
	for i := range s.sessions {
		if time.Now().Before(s.sessions[i].ExpiresAt) {
			next = append(next, s.sessions[i])
		}
	}
	next = append(next, *p)
	if err := s.saveSessionsLocked(next); err != nil {
		return err
	}
	s.sessions = next
	return nil
}

func (s *Store) validateSession(c *claims, token string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.file.Users, func(u User) bool { return u.ID == c.UserID })
	if i < 0 || s.file.Users[i].Disabled {
		return Session{}, false
	}
	epoch := s.file.Users[i].AccountEpoch
	hash := sha256.Sum256([]byte(token))
	for i := range s.sessions {
		p := &s.sessions[i]
		if p.ID == c.SessionID && p.UserID == c.UserID && p.AccountEpoch == epoch && time.Now().Before(p.ExpiresAt) && p.ExpiresAt.Unix() == c.Expiry.Unix() && hmac.Equal(p.TokenHash[:], hash[:]) {
			return *p, true
		}
	}
	return Session{}, false
}

// saveSessionsLocked atomically replaces the sessions file with sessions; the
// local store has no file to write.
func (s *Store) saveSessionsLocked(sessions []Session) error {
	if s.Local() {
		return errLocalStore
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".sessions-*")
	if err != nil {
		return fmt.Errorf("create sessions: %w", err)
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	records := make([]v2.Session, len(sessions))
	for i := range sessions {
		r := &sessions[i]
		records[i] = v2.Session{ID: r.ID, UserID: r.UserID, AccountEpoch: r.AccountEpoch, CreatedAt: apidto.FromTime(r.CreatedAt), ExpiresAt: apidto.FromTime(r.ExpiresAt), Source: r.Source, IP: r.IP, UserAgent: r.UserAgent, TokenHash: r.TokenHash}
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
	if err := os.Rename(name, s.path+".sessions"); err != nil {
		return fmt.Errorf("replace sessions: %w", err)
	}
	return nil
}

// loadUsersFile reads path and reports whether it must be rewritten, because it
// holds an older version or a GitLab user without an instance, who gets gitLabURL.
// It drops the tokens of GitLab users that another instance issued, or that did not
// tell, so that they reach no other host. A sign-in renews them.
func loadUsersFile(path, gitLabURL string) (f *usersFile, rewrite bool, err error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is caller-provided, validated at startup
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &usersFile{}, false, nil
		}
		return nil, false, fmt.Errorf("read users: %w", err)
	}
	d, rewrite, err := decodeUsersFile(data)
	if err != nil {
		return nil, false, err
	}
	users := make([]User, len(d.Users))
	if d.Users == nil {
		users = nil
	}
	for i := range d.Users {
		r := &d.Users[i]
		var role Role
		switch r.Role {
		case "", v2.RoleMember:
			role = RoleMember
		case v2.RoleAdmin:
			role = RoleAdmin
		default:
			return nil, false, fmt.Errorf("invalid role for user %q", r.ID)
		}
		users[i] = User{
			ID: r.ID, Role: role, Disabled: r.Disabled, AccountEpoch: r.AccountEpoch, Provider: Provider(r.Provider), ProviderID: r.ProviderID, GitLabURL: r.GitLabURL,
			Username: r.Username, AvatarURL: r.AvatarURL,
			AccessToken: r.AccessToken, RefreshToken: r.RefreshToken, TokenExpiry: r.TokenExpiry.AsTime(),
			CreatedAt: r.CreatedAt.AsTime(), LastSeenAt: r.LastSeenAt.AsTime(),
		}
		if u := &users[i]; u.Provider == ProviderGitLab && u.GitLabURL != gitLabURL {
			u.AccessToken, u.RefreshToken, u.TokenExpiry = "", "", time.Time{}
			if u.GitLabURL == "" {
				u.GitLabURL = gitLabURL
				rewrite = true
			}
		}
	}
	return &usersFile{Users: users}, rewrite, nil
}

// decodeUsersFile reads users.json, migrates version 1, which stored times as
// RFC 3339 strings, and reports whether data held an older version.
func decodeUsersFile(data []byte) (*v2.UsersFile, bool, error) {
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, false, fmt.Errorf("parse users: %w", err)
	}
	switch head.Version {
	case v2.Version:
		var f v2.UsersFile
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, false, fmt.Errorf("parse users: %w", err)
		}
		return &f, false, nil
	case v1.Version:
		// TODO: delete v1 once the first release tag that writes v2 is more than 90 days old.
		var f v1.UsersFile
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, false, fmt.Errorf("parse users: %w", err)
		}
		out := &v2.UsersFile{Version: v2.Version}
		if f.Users != nil {
			out.Users = make([]v2.User, len(f.Users))
		}
		for i := range f.Users {
			r := &f.Users[i]
			out.Users[i] = v2.User{
				ID: r.ID, Role: v2.Role(r.Role), Disabled: r.Disabled, AccountEpoch: r.AccountEpoch, Provider: v2.Provider(r.Provider), ProviderID: r.ProviderID,
				Username: r.Username, AvatarURL: r.AvatarURL,
				AccessToken: r.AccessToken, RefreshToken: r.RefreshToken, TokenExpiry: apidto.FromTime(r.TokenExpiry),
				CreatedAt: apidto.FromTime(r.CreatedAt), LastSeenAt: apidto.FromTime(r.LastSeenAt),
			}
		}
		return out, true, nil
	default:
		return nil, false, fmt.Errorf("unsupported users version %d", head.Version)
	}
}
