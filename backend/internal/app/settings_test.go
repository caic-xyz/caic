// Tests for historical startup settings persistence, secret preservation, and the saved Tailscale API access token.

package app

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	appv1 "github.com/caic-xyz/caic/backend/internal/app/data/v1"
	"github.com/caic-xyz/caic/backend/internal/logtest"
)

func TestSettingsPersistence(t *testing.T) {
	t.Parallel()
	// v1 encoding of these values.
	fixture, err := json.Marshal(appv1.Settings{SessionSecret: "fixture-session-secret", OAuthPrivateKeyPEM: "-----BEGIN RSA PRIVATE KEY-----\nfixture+key/pem=\n-----END RSA PRIVATE KEY-----\n", OAuthKeyID: "fixture-key-id", TailscaleAPIKey: "tskey-api-fixture", TailscaleTags: []string{"tag:caic", "tag:dev"}}, jsontext.WithIndent("  ")) //nolint:gosec // G117: test fixture secrets.
	if err != nil {
		t.Fatal(err)
	}
	fixture = append(fixture, '\n')
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(p, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := loadSettings(logtest.New(t), p)
	if err != nil {
		t.Fatal(err)
	}
	if s.SessionSecret != "fixture-session-secret" || s.OAuthKeyID != "fixture-key-id" || s.TailscaleAPIKey != "tskey-api-fixture" || len(s.TailscaleTags) != 2 {
		t.Fatalf("historical secrets changed: %#v", s)
	}
	if err := writeSettingsAtomic(p, s); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p) //nolint:gosec // Test-owned file in t.TempDir.
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, fixture) {
		t.Fatalf("rewrite changed settings.json:\n%s\nwant:\n%s", raw, fixture)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("permissions = %v", info.Mode().Perm())
	}
	again, err := loadSettings(logtest.New(t), p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, s) {
		t.Fatal("secrets changed on reload")
	}
}

func TestTailscaleKeyStore(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "settings.json")
	s, err := loadSettings(logtest.New(t), p)
	if err != nil {
		t.Fatal(err)
	}
	store := &tailscaleKeyStore{path: p, s: *s}
	for _, secret := range []string{"tskey-api-k-s", ""} {
		if err := store.SaveTailscaleAPIKey(secret); err != nil {
			t.Fatal(err)
		}
		got, err := loadSettings(logtest.New(t), p)
		if err != nil {
			t.Fatal(err)
		}
		want := *s
		want.TailscaleAPIKey = secret
		if !reflect.DeepEqual(*got, want) {
			t.Fatalf("settings after saving %q = %#v, want %#v", secret, got, want)
		}
	}
	for _, tags := range [][]string{{"tag:ci", "tag:agents"}, nil} {
		if err := store.SaveTailscaleTags(tags); err != nil {
			t.Fatal(err)
		}
		got, err := loadSettings(logtest.New(t), p)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.TailscaleTags, tags) {
			t.Fatalf("tags after saving %q = %q", tags, got.TailscaleTags)
		}
	}
}
