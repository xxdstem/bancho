package lazer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"bancho/common"
)

func developmentServer(t *testing.T, repo Repository) *testServer {
	t.Helper()
	api, err := NewServer(repo, Config{PublicURL: "http://localhost:8080", ClientID: "5", ClientSecret: "test-secret", StateFile: filepath.Join(t.TempDir(), "state.json"), TestAuthEnabled: true})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(LogRequests(api))
	t.Cleanup(func() { api.Close(); server.Close() })
	return &testServer{API: api, HTTP: server}
}

func developmentLogin(t *testing.T, s *testServer) TokenResponse {
	t.Helper()
	form := url.Values{"grant_type": {"password"}, "client_id": {"5"}, "client_secret": {"test-secret"}, "username": {"test"}, "password": {"test"}}
	status, body := request(t, s.HTTP, "POST", "/oauth/token", "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if status != 200 {
		t.Fatalf("test login status %d: %s", status, body)
	}
	var token TokenResponse
	if err := json.Unmarshal(body, &token); err != nil {
		t.Fatal(err)
	}
	return token
}

func TestDevelopmentAccountWorksWithoutAnyDatabase(t *testing.T) {
	s := developmentServer(t, nil)
	token := developmentLogin(t, s)
	for _, path := range []string{"/api/v2/me", "/api/v2/me/osu", "/api/v2/me/taiko", "/api/v2/me/fruits", "/api/v2/me/mania", "/api/v2/friends", "/api/v2/blocks", "/api/v2/me/beatmapset-favourites", "/api/v2/notifications", "/api/v2/chat/updates?since=0", "/api/v2/chat/channels", "/api/v2/rooms", "/api/v2/seasonal-backgrounds", "/api/v2/beatmapsets/search"} {
		status, body := request(t, s.HTTP, "GET", path, token.AccessToken, "", nil)
		if status != 200 {
			t.Fatalf("initial client request %s returned %d: %s", path, status, body)
		}
		if path == "/api/v2/me" {
			var user User
			if err := json.Unmarshal(body, &user); err != nil {
				t.Fatal(err)
			}
			if user.ID != TestUserID || user.Username != "test" || len(user.StatisticsRulesets) != 4 {
				t.Fatal("test profile does not match the authenticated local user")
			}
		}
	}
	metadata := connectHubAt(t, s, "/metadata", token.AccessToken)
	hubCall(t, metadata, "presence", "BeginWatchingUserPresence")
	expectCompletion(t, metadata, "presence")
	spectator := connectHubAt(t, s, "/spectator", token.AccessToken)
	spectator.Close()
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {"5"}, "client_secret": {"test-secret"}, "refresh_token": {token.RefreshToken}}
	status, body := request(t, s.HTTP, "POST", "/oauth/token", "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if status != 200 {
		t.Fatalf("test refresh %d: %s", status, body)
	}
	var refreshed TokenResponse
	json.Unmarshal(body, &refreshed)
	status, _ = request(t, s.HTTP, "GET", "/api/v2/me", token.AccessToken, "", nil)
	if status != 401 {
		t.Fatal("old test token survived refresh")
	}
	status, _ = request(t, s.HTTP, "DELETE", "/api/v2/session", refreshed.AccessToken, "", nil)
	if status != 204 {
		t.Fatal("test logout failed")
	}
	status, _ = request(t, s.HTTP, "GET", "/api/v2/me", refreshed.AccessToken, "", nil)
	if status != 401 {
		t.Fatal("revoked test token still worked")
	}
}

type brokenDatabase struct {
	Repository
	calls int32
}

func (s *brokenDatabase) failed() error {
	atomic.AddInt32(&s.calls, 1)
	return errors.New("database unavailable")
}
func (s *brokenDatabase) AccountByName(context.Context, string) (Account, error) {
	return Account{}, s.failed()
}
func (s *brokenDatabase) AccountByID(context.Context, int64) (Account, error) {
	return Account{}, s.failed()
}
func (s *brokenDatabase) User(context.Context, int64, int) (User, error)     { return User{}, s.failed() }
func (s *brokenDatabase) AddUserRanks(context.Context, *User, int) error     { return s.failed() }
func (s *brokenDatabase) Friends(context.Context, int64) ([]Relation, error) { return nil, s.failed() }
func (s *brokenDatabase) Favourites(context.Context, int64) ([]int64, error) { return nil, s.failed() }
func (s *brokenDatabase) Channels(context.Context) ([]Channel, error)        { return nil, s.failed() }

func TestDevelopmentIdentityNeverQueriesExistingDatabase(t *testing.T) {
	database := &brokenDatabase{}
	s := developmentServer(t, database)
	token := developmentLogin(t, s)
	for _, path := range []string{"/api/v2/me", "/api/v2/friends", "/api/v2/me/beatmapset-favourites", "/api/v2/chat/updates?since=0", fmt.Sprintf("/api/v2/users/%d", TestUserID)} {
		status, body := request(t, s.HTTP, "GET", path, token.AccessToken, "", nil)
		if status != 200 {
			t.Fatalf("%s status %d: %s", path, status, body)
		}
	}
	if calls := atomic.LoadInt32(&database.calls); calls != 0 {
		t.Fatalf("test identity made %d database calls", calls)
	}
}

func TestDevelopmentAccountIsOptInAndDoesNotBypassOAuthClientValidation(t *testing.T) {
	if _, err := NewServer(nil, Config{}); err == nil {
		t.Fatal("nil repository accepted without test auth")
	}
	s := startTestServer(t)
	s.Repo.accounts[4] = Account{ID: 4, Username: "test", PasswordHash: common.CryptPass("database-only-password"), Privileges: 3}
	for _, entry := range []struct {
		server           *testServer
		password, secret string
		want             int
	}{
		{s, "test", "test-secret", 400},
		{s, "database-only-password", "test-secret", 200},
		{developmentServer(t, nil), "wrong", "test-secret", 400},
		{developmentServer(t, nil), "test", "wrong-oauth-secret", 401},
	} {
		form := url.Values{"grant_type": {"password"}, "client_id": {"5"}, "client_secret": {entry.secret}, "username": {"test"}, "password": {entry.password}}
		status, _ := request(t, entry.server.HTTP, "POST", "/oauth/token", "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
		if status != entry.want {
			t.Fatalf("login returned %d, want %d", status, entry.want)
		}
	}
}

func TestAuthLogsDescribeFailuresAndExcludeSecrets(t *testing.T) {
	s := developmentServer(t, nil)
	var output bytes.Buffer
	s.API.logger = log.New(&output, "", 0)
	form := url.Values{"grant_type": {"password"}, "client_id": {"5"}, "client_secret": {"private-client-secret-sentinel"}, "username": {"test"}, "password": {"private-password-sentinel"}}
	status, _ := request(t, s.HTTP, "POST", "/oauth/token?refresh_token=private-query-token-sentinel", "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if status != 401 {
		t.Fatal(status)
	}
	token := developmentLogin(t, s)
	status, _ = request(t, s.HTTP, "GET", "/api/v2/me", token.AccessToken, "", nil)
	if status != 200 {
		t.Fatal(status)
	}
	status, _ = request(t, s.HTTP, "GET", "/api/v2/me", "private-bearer-token-sentinel", "", nil)
	if status != 401 {
		t.Fatal(status)
	}
	form = url.Values{"grant_type": {"refresh_token"}, "client_id": {"5"}, "client_secret": {"test-secret"}, "refresh_token": {"private-refresh-token-sentinel"}}
	request(t, s.HTTP, "POST", "/oauth/token", "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	logs := output.String()
	for _, reason := range []string{"client_secret_mismatch", "token_issued", "bearer_authenticated", "invalid_or_expired_bearer_token", "invalid_or_expired_refresh_token", `source="test"`} {
		if !strings.Contains(logs, reason) {
			t.Fatalf("missing diagnostic %s", reason)
		}
	}
	for _, secret := range []string{"private-client-secret-sentinel", "private-password-sentinel", "private-query-token-sentinel", "private-bearer-token-sentinel", "private-refresh-token-sentinel", token.AccessToken, token.RefreshToken} {
		if strings.Contains(logs, secret) {
			t.Fatal("authentication logs leaked a secret")
		}
	}
}
