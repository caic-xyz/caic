# User accounts, roles, and persistent sessions

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `data/v1/data.go`: auth schema v1: users file, roles, identity provider, OAuth tokens, time.Time timestamps
- `data/v1/sessions.go`: Version 1 of the persisted host sessions file stored beside users.json.
- `data/v2/data.go`: auth schema v2: users file, roles, identity provider, OAuth tokens, apidto.Time timestamps
- `data/v2/schema.go`: Storage schema specification for users.json and the host sessions file.
- `data/v2/sessions.go`: Version 2 of the persisted host sessions file stored beside users.json.
- `masked_token.go`: Logging utility for masking credential strings.
- `middleware.go`: HTTP middleware attaches the local operator or an account and binds sessions to revocable account lifetimes.
- `middleware_test.go`: Tests local operator attachment, current role resolution, and invalid credentials.
- `provider.go`: Login identity provider identifiers.
- `session.go`: Instance roles distinguish configured super administration; JWT validation binds credentials to persistent sessions.
- `sessions.go`: Persistent host sessions bind credentials to users and expiry with individual revocation.
- `sessions_test.go`: Tests persistent tracked-session binding, individual revocation, expiry, and issuance failures.
- `store.go`: Resolves account authority, persists roles, fences, and session generations, and holds the auth-free local operator.
- `store_test.go`: Tests account and session persistence, the local store, revocation, suspension, admin safety, and save failures.
