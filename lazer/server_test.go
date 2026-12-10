package lazer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bancho/common"
)

type testRepository struct {
	accounts         map[int64]Account
	leaderboard      Leaderboard
	leaderboardQuery LeaderboardQuery
}

func (s *testRepository) Leaderboard(_ context.Context, _ Beatmap, query LeaderboardQuery) (Leaderboard, error) {
	s.leaderboardQuery = query
	result := s.leaderboard
	if result.Scores == nil {
		result.Scores = []Score{}
	}
	return result, nil
}
func (s *testRepository) LegacyScore(_ context.Context, id int64) (Score, error) {
	for _, score := range s.leaderboard.Scores {
		if score.ID == id {
			return score, nil
		}
	}
	return Score{}, ErrNotFound
}

func newTestRepository() *testRepository {
	hash := common.CryptPass("correct horse battery staple")
	return &testRepository{accounts: map[int64]Account{
		1: {ID: 1, Username: "Test Player", PasswordHash: hash, Privileges: 3},
		2: {ID: 2, Username: "Other Player", PasswordHash: hash, Privileges: 3},
		3: {ID: 3, Username: "Restricted", PasswordHash: hash, Privileges: 0},
	}}
}
func (s *testRepository) AccountByName(_ context.Context, name string) (Account, error) {
	for _, account := range s.accounts {
		if common.SafeUsername(account.Username) == common.SafeUsername(name) {
			return account, nil
		}
	}
	return Account{}, ErrNotFound
}
func (s *testRepository) AccountByID(_ context.Context, id int64) (Account, error) {
	if a, ok := s.accounts[id]; ok {
		return a, nil
	}
	return Account{}, ErrNotFound
}
func (s *testRepository) User(ctx context.Context, id int64, mode int) (User, error) {
	a, err := s.AccountByID(ctx, id)
	if err != nil {
		return User{}, err
	}
	return User{ID: id, Username: a.Username, IsActive: a.Privileges&3 == 3, CountryCode: "RU", Playmode: modeNames[mode],
		Statistics: Statistics{Accuracy: 98.5, PP: 1234, PlayCount: 10}, StatisticsRulesets: map[string]Statistics{}, Groups: []any{}, Badges: []any{}, PreviousUsernames: []string{}, ProfileOrder: []string{}}, nil
}

func (s *testRepository) AddUserRanks(context.Context, *User, int) error { return nil }
func (s *testRepository) Beatmap(_ context.Context, lookup BeatmapLookup) (Beatmap, error) {
	id := lookup.ID
	if id == 0 && lookup.Checksum == strings.Repeat("a", 32) {
		id = 11
	}
	if id != 11 && id != 12 {
		return Beatmap{}, ErrNotFound
	}
	checksum := strings.Repeat("a", 32)
	if lookup.Checksum != "" && lookup.Checksum != checksum {
		return Beatmap{}, ErrNotFound
	}
	mode := 0
	if id == 12 {
		mode = 3
	}
	set := Beatmapset{ID: 21, Title: "A Song", Artist: "An Artist", Creator: "Mapper", Beatmaps: []Beatmap{}, Converts: []Beatmap{}}
	return Beatmap{ID: id, SetID: 21, Checksum: checksum, ModeInt: mode, Mode: modeNames[mode], Ranked: 1, Status: "ranked", Beatmapset: &set}, nil
}
func (s *testRepository) Beatmapset(ctx context.Context, id int64) (Beatmapset, error) {
	if id != 21 {
		return Beatmapset{}, ErrNotFound
	}
	b, _ := s.Beatmap(ctx, BeatmapLookup{ID: 11})
	set := *b.Beatmapset
	b.Beatmapset = nil
	set.Beatmaps = []Beatmap{b}
	return set, nil
}
func (s *testRepository) Search(ctx context.Context, _ Search) (SearchResult, error) {
	set, _ := s.Beatmapset(ctx, 21)
	return SearchResult{Sets: []Beatmapset{set}, Total: 1}, nil
}
func (s *testRepository) Friends(_ context.Context, id int64) ([]Relation, error) {
	if id == 1 {
		return []Relation{{TargetID: 2, Type: "friend", Mutual: true}}, nil
	}
	return []Relation{}, nil
}
func (s *testRepository) Favourites(context.Context, int64) ([]int64, error) { return []int64{21}, nil }
func (s *testRepository) Channels(context.Context) ([]Channel, error) {
	return []Channel{{ID: 1, Name: "#osu", Type: "PUBLIC", Writable: true, Users: []int64{}, MessageLengthLimit: 500}, {ID: 2, Name: "#readonly", Type: "PUBLIC", Writable: false, Users: []int64{}, MessageLengthLimit: 500}}, nil
}

type testServer struct {
	API  *Server
	HTTP *httptest.Server
	Repo *testRepository
}

func startTestServer(t *testing.T) *testServer {
	t.Helper()
	repo := newTestRepository()
	api, err := NewServer(repo, Config{PublicURL: "http://localhost:8080", ClientID: "5", ClientSecret: "test-secret", StateFile: filepath.Join(t.TempDir(), "state.json")})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api)
	t.Cleanup(func() { api.Close(); server.Close() })
	return &testServer{API: api, HTTP: server, Repo: repo}
}
func request(t *testing.T, server *httptest.Server, method, path, token, contentType string, body io.Reader) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, server.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, data
}
func login(t *testing.T, s *testServer, name string) TokenResponse {
	t.Helper()
	form := url.Values{"grant_type": {"password"}, "client_id": {"5"}, "client_secret": {"test-secret"}, "username": {name}, "password": {"correct horse battery staple"}}
	status, body := request(t, s.HTTP, "POST", "/oauth/token", "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if status != 200 {
		t.Fatalf("login status %d: %s", status, body)
	}
	var tokens TokenResponse
	if err := json.Unmarshal(body, &tokens); err != nil {
		t.Fatal(err)
	}
	return tokens
}
func issueForTest(t *testing.T, s *testServer, id int64) TokenResponse {
	t.Helper()
	token, err := s.API.state.issue(id, "", s.API.clock())
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestOAuthStablePasswordAndTokenLifecycle(t *testing.T) {
	s := startTestServer(t)
	for _, bad := range []struct{ name, password, secret string }{
		{"Test Player", "wrong", "test-secret"}, {"Missing", "wrong", "test-secret"}, {"Restricted", "correct horse battery staple", "test-secret"}, {"Test Player", "correct horse battery staple", "wrong-secret"},
	} {
		form := url.Values{"grant_type": {"password"}, "client_id": {"5"}, "client_secret": {bad.secret}, "username": {bad.name}, "password": {bad.password}}
		status, _ := request(t, s.HTTP, "POST", "/oauth/token", "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
		if status != 400 && status != 401 {
			t.Fatalf("invalid login returned %d", status)
		}
	}
	tokens := login(t, s, "  test_player  ")
	status, body := request(t, s.HTTP, "GET", "/api/v2/me/mania", tokens.AccessToken, "", nil)
	if status != 200 || !bytes.Contains(body, []byte(`"playmode":"mania"`)) || !bytes.Contains(body, []byte(`"avatar_url":"http://localhost:8080/avatars/1?v=2"`)) {
		t.Fatalf("profile %d: %s", status, body)
	}
	if bytes.Contains(body, []byte("password")) {
		t.Fatal("profile leaked password fields")
	}
	disk, err := os.ReadFile(s.API.config.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(disk, []byte(tokens.AccessToken)) || bytes.Contains(disk, []byte(tokens.RefreshToken)) {
		t.Fatal("raw tokens persisted to disk")
	}
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {"5"}, "client_secret": {"test-secret"}, "refresh_token": {tokens.RefreshToken}}
	status, body = request(t, s.HTTP, "POST", "/oauth/token", "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if status != 200 {
		t.Fatalf("refresh %d: %s", status, body)
	}
	var refreshed TokenResponse
	json.Unmarshal(body, &refreshed)
	status, _ = request(t, s.HTTP, "GET", "/api/v2/me", tokens.AccessToken, "", nil)
	if status != 401 {
		t.Fatalf("old access token still usable: %d", status)
	}
	status, _ = request(t, s.HTTP, "POST", "/oauth/token", "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if status != 400 {
		t.Fatalf("refresh replay returned %d", status)
	}
	reopened, err := OpenState(s.API.config.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.authenticate(refreshed.AccessToken, s.API.clock()); !ok {
		t.Fatal("session lost after reopening durable state")
	}
	status, _ = request(t, s.HTTP, "DELETE", "/api/v2/session", refreshed.AccessToken, "", nil)
	if status != 204 {
		t.Fatalf("logout %d", status)
	}
	status, _ = request(t, s.HTTP, "GET", "/api/v2/me", refreshed.AccessToken, "", nil)
	if status != 401 {
		t.Fatalf("revoked session status %d", status)
	}
}

func TestOAuthJSONClientIDAndExpiry(t *testing.T) {
	s := startTestServer(t)
	body := `{"grant_type":"password","client_id":5,"client_secret":"test-secret","username":"Test Player","password":"correct horse battery staple"}`
	status, data := request(t, s.HTTP, "POST", "/oauth/token", "", "application/json", strings.NewReader(body))
	if status != 200 {
		t.Fatalf("JSON login %d: %s", status, data)
	}
	var token TokenResponse
	json.Unmarshal(data, &token)
	if _, ok := s.API.state.authenticate(token.AccessToken, s.API.clock().Add(2*time.Hour)); ok {
		t.Fatal("expired access token accepted")
	}
	if _, ok := s.API.state.refreshUser(token.RefreshToken, s.API.clock().Add(31*24*time.Hour)); ok {
		t.Fatal("expired refresh accepted")
	}
	status, _ = request(t, s.HTTP, "GET", "/api/v2/me?access_token="+token.AccessToken, "", "", nil)
	if status != 401 {
		t.Fatal("REST accepted query token")
	}
}

func createPlay(t *testing.T, s *testServer, token string, beatmap, mode int) int64 {
	t.Helper()
	form := url.Values{"beatmap_hash": {strings.Repeat("a", 32)}, "ruleset_id": {fmt.Sprint(mode)}, "version_hash": {"test-client"}}
	status, body := request(t, s.HTTP, "POST", fmt.Sprintf("/api/v2/beatmaps/%d/solo/scores", beatmap), token, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if status != 200 {
		t.Fatalf("create play %d: %s", status, body)
	}
	var result struct {
		ID int64 `json:"id"`
	}
	json.Unmarshal(body, &result)
	return result.ID
}
func scoreBody(mode int) string {
	return fmt.Sprintf(`{"ruleset_id":%d,"passed":true,"total_score":987654,"accuracy":0.98,"max_combo":123,"rank":"S","statistics":{"great":123,"miss":1},"maximum_statistics":{"great":124},"mods":[{"acronym":"CL"}],"pp":99999,"ranked":true,"has_replay":true}`, mode)
}

func TestScoreOwnershipValidationIdempotenceAndDurability(t *testing.T) {
	s := startTestServer(t)
	owner := issueForTest(t, s, 1)
	other := issueForTest(t, s, 2)
	id := createPlay(t, s, owner.AccessToken, 11, 0)
	path := fmt.Sprintf("/api/v2/beatmaps/11/solo/scores/%d", id)
	status, _ := request(t, s.HTTP, "PUT", path, other.AccessToken, "application/json", strings.NewReader(scoreBody(0)))
	if status != 404 {
		t.Fatalf("other owner status %d", status)
	}
	status, _ = request(t, s.HTTP, "PUT", path, owner.AccessToken, "application/json", strings.NewReader(scoreBody(3)))
	if status != 422 {
		t.Fatalf("wrong mode status %d", status)
	}
	status, body := request(t, s.HTTP, "PUT", path, owner.AccessToken, "application/json", strings.NewReader(scoreBody(0)))
	if status != 200 {
		t.Fatalf("submit %d: %s", status, body)
	}
	var score Score
	json.Unmarshal(body, &score)
	if score.UserID != 1 || score.BeatmapID != 11 || score.ID != id || score.PP != nil || !score.Ranked || score.HasReplay || !score.Processed {
		t.Fatalf("server trusted client-owned response fields: %+v", score)
	}
	if score.ClassicTotalScore == nil || *score.ClassicTotalScore != 593379 || score.TotalScore != 987654 || score.LegacyScoreID != nil {
		t.Fatalf("incorrect Classic score response: %s", body)
	}
	status, retry := request(t, s.HTTP, "PUT", path, owner.AccessToken, "application/json", strings.NewReader(scoreBody(0)))
	if status != 200 || !bytes.Equal(body, retry) {
		t.Fatalf("PUT retry %d changed persisted response", status)
	}
	status, _ = request(t, s.HTTP, "PUT", path, owner.AccessToken, "application/json", strings.NewReader(strings.Replace(scoreBody(0), "987654", "123456", 1)))
	if status != 409 {
		t.Fatalf("reused token status %d", status)
	}
	reopened, err := OpenState(s.API.config.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := reopened.score(context.Background(), id); err != nil {
		t.Fatal("score lost on restart")
	}
	beatmap, err := s.Repo.Beatmap(context.Background(), BeatmapLookup{ID: 11})
	if err != nil {
		t.Fatal(err)
	}
	if best, err := reopened.classicBests(context.Background(), beatmap, 0, nil); err != nil || best[1].ID != id {
		t.Fatal("Classic leaderboard score lost on restart")
	}
	beatmap.Checksum = strings.Repeat("b", 32)
	if best, err := reopened.classicBests(context.Background(), beatmap, 0, nil); err != nil || len(best) != 0 {
		t.Fatal("Classic score appeared on a different revision of the beatmap")
	}
	status, body = request(t, s.HTTP, "GET", "/api/v2/users/1/scores/recent?mode=osu", owner.AccessToken, "", nil)
	if status != 200 || !bytes.Contains(body, []byte(`"beatmap"`)) {
		t.Fatalf("recent scores %d: %s", status, body)
	}
	status, _ = request(t, s.HTTP, "GET", "/api/v2/beatmaps/11/scores", owner.AccessToken, "", nil)
	if status != 200 || len(s.Repo.leaderboardQuery.localScores) != 1 || s.Repo.leaderboardQuery.localScores[0].ID != id {
		t.Fatal("Classic pass was not included in the leaderboard query")
	}
	status, _ = request(t, s.HTTP, "GET", "/api/v2/scores/"+idKey(id), owner.AccessToken, "", nil)
	if status != 200 {
		t.Fatal("submitted Classic score cannot be opened by ID")
	}
}

func TestConcurrentScoreSubmissionHasOneWinner(t *testing.T) {
	s := startTestServer(t)
	tokens := issueForTest(t, s, 1)
	id := createPlay(t, s, tokens.AccessToken, 11, 0)
	var wait sync.WaitGroup
	statuses := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			body := strings.Replace(scoreBody(0), "987654", fmt.Sprint(100+index), 1)
			req, _ := http.NewRequest("PUT", s.HTTP.URL+fmt.Sprintf("/api/v2/beatmaps/11/solo/scores/%d", id), strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
			req.Header.Set("Content-Type", "application/json")
			response, err := s.HTTP.Client().Do(req)
			if err != nil {
				statuses <- 0
				return
			}
			response.Body.Close()
			statuses <- response.StatusCode
		}(i)
	}
	wait.Wait()
	close(statuses)
	winners, conflicts := 0, 0
	for status := range statuses {
		if status == 200 {
			winners++
		}
		if status == 409 {
			conflicts++
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("winners %d, conflicts %d", winners, conflicts)
	}
}

func TestUnsupportedConversionAndInvalidScore(t *testing.T) {
	s := startTestServer(t)
	tokens := issueForTest(t, s, 1)
	form := url.Values{"beatmap_hash": {strings.Repeat("a", 32)}, "ruleset_id": {"0"}}
	status, _ := request(t, s.HTTP, "POST", "/api/v2/beatmaps/12/solo/scores", tokens.AccessToken, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if status != 422 {
		t.Fatalf("mania to osu conversion returned %d", status)
	}
	id := createPlay(t, s, tokens.AccessToken, 11, 0)
	for _, body := range []string{strings.Replace(scoreBody(0), "0.98", "1.5", 1), strings.Replace(scoreBody(0), "987654", "-1", 1), strings.Replace(scoreBody(0), `"great":123`, `"great":-1`, 1), scoreBody(0) + "{}"} {
		status, _ := request(t, s.HTTP, "PUT", fmt.Sprintf("/api/v2/beatmaps/11/solo/scores/%d", id), tokens.AccessToken, "application/json", strings.NewReader(body))
		if status != 400 && status != 422 {
			t.Fatalf("invalid score status %d", status)
		}
	}
}

func TestSoloSubmissionRequiresClassic(t *testing.T) {
	s := startTestServer(t)
	owner := issueForTest(t, s, 1)
	id := createPlay(t, s, owner.AccessToken, 11, 0)
	path := fmt.Sprintf("/api/v2/beatmaps/11/solo/scores/%d", id)
	classic := scoreBody(0)
	for _, replacement := range []string{`[]`, `[{"acronym":"HD"}]`, `[{"acronym":"CL"},{"acronym":"SV2"}]`, `[{"acronym":"CL"},{"acronym":"CL"}]`} {
		body := strings.Replace(classic, `[{"acronym":"CL"}]`, replacement, 1)
		status, response := request(t, s.HTTP, "PUT", path, owner.AccessToken, "application/json", strings.NewReader(body))
		if status != 422 {
			t.Fatalf("mods %s returned %d: %s", replacement, status, response)
		}
	}
	for _, field := range []string{"legacy_score_id", "legacy_total_score", "classic_total_score"} {
		body := `{"` + field + `":123456,` + classic[1:]
		status, response := request(t, s.HTTP, "PUT", path, owner.AccessToken, "application/json", strings.NewReader(body))
		if status != 422 {
			t.Fatalf("client-supplied %s returned %d: %s", field, status, response)
		}
	}
	if _, _, err := s.API.state.score(context.Background(), id); err == nil {
		t.Fatal("a rejected submission was saved")
	}
	status, body := request(t, s.HTTP, "PUT", path, owner.AccessToken, "application/json", strings.NewReader(classic))
	if status != 200 {
		t.Fatalf("rejected play consumed the token: %d %s", status, body)
	}
}

func TestClassicPracticeScoresStayInRecent(t *testing.T) {
	s := startTestServer(t)
	owner := issueForTest(t, s, 1)
	classic := scoreBody(0)
	failed := strings.Replace(strings.Replace(classic, `"passed":true`, `"passed":false`, 1), `"rank":"S"`, `"rank":"F"`, 1)
	customMods := strings.Replace(classic, `{"acronym":"CL"}`, `{"acronym":"CL"},{"acronym":"DT","settings":{"speed_change":1.2}}`, 1)
	for _, play := range []string{failed, customMods} {
		id := createPlay(t, s, owner.AccessToken, 11, 0)
		path := fmt.Sprintf("/api/v2/beatmaps/11/solo/scores/%d", id)
		status, body := request(t, s.HTTP, "PUT", path, owner.AccessToken, "application/json", strings.NewReader(play))
		if status != 200 || !bytes.Contains(body, []byte(`"ranked":false`)) || !bytes.Contains(body, []byte(`"classic_total_score":593379`)) {
			t.Fatalf("Classic practice score returned %d: %s", status, body)
		}
	}
	status, _ := request(t, s.HTTP, "GET", "/api/v2/beatmaps/11/scores", owner.AccessToken, "", nil)
	if status != 200 || len(s.Repo.leaderboardQuery.localScores) != 0 {
		t.Fatal("practice score included in the leaderboard")
	}
	status, body := request(t, s.HTTP, "GET", "/api/v2/users/1/scores/recent?include_fails=1", owner.AccessToken, "", nil)
	var recent []Score
	if status != 200 || json.Unmarshal(body, &recent) != nil || len(recent) != 2 {
		t.Fatalf("Classic practice scores missing from recent: %d %s", status, body)
	}
}

func TestPreviousScoreSnapshotRemainsReadable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	previous := `{"version":1,"next_id":1000000000001,"sessions":{},"tickets":{},
"scores":{"1000000000001":{"id":1000000000001,"user_id":1,"beatmap_id":11,
"ruleset_id":0,"passed":true,"total_score":987654,"mods":[],"ranked":false}},
"submission_digests":{},"options":{},"relations":{},"favourites":{}}`
	if err := os.WriteFile(path, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	state, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	score, _, err := state.score(context.Background(), 1_000_000_000_001)
	if err != nil || score.BeatmapID != 11 || score.TotalScore != 987654 {
		t.Fatal("existing local result changed after loading the snapshot")
	}
	if best, err := state.classicBests(context.Background(), Beatmap{ID: 11, Checksum: strings.Repeat("a", 32)}, 0, nil); err != nil || len(best) != 0 {
		t.Fatal("an earlier result was promoted to the Classic leaderboard")
	}
}

func TestLocalChangesOverlayStableReads(t *testing.T) {
	s := startTestServer(t)
	tokens := issueForTest(t, s, 1)
	status, _ := request(t, s.HTTP, "DELETE", "/api/v2/friends/2", tokens.AccessToken, "", nil)
	if status != 204 {
		t.Fatal(status)
	}
	status, body := request(t, s.HTTP, "GET", "/api/v2/friends", tokens.AccessToken, "", nil)
	if status != 200 || strings.TrimSpace(string(body)) != "[]" {
		t.Fatalf("removed friend %d: %s", status, body)
	}
	status, _ = request(t, s.HTTP, "POST", "/api/v2/blocks?target=2", tokens.AccessToken, "", nil)
	if status != 200 {
		t.Fatal(status)
	}
	status, body = request(t, s.HTTP, "GET", "/api/v2/blocks", tokens.AccessToken, "", nil)
	if status != 200 || !bytes.Contains(body, []byte(`"target_id":2`)) {
		t.Fatal(string(body))
	}
	status, _ = request(t, s.HTTP, "PUT", "/api/v2/me/options", tokens.AccessToken, "application/json", strings.NewReader(`{"user":{"pm_friends_only":true}}`))
	if status != 200 {
		t.Fatal(status)
	}
	status, body = request(t, s.HTTP, "GET", "/api/v2/me", tokens.AccessToken, "", nil)
	if status != 200 || !bytes.Contains(body, []byte(`"pm_friends_only":true`)) {
		t.Fatal(string(body))
	}
	status, _ = request(t, s.HTTP, "POST", "/api/v2/beatmapsets/21/favourites", tokens.AccessToken, "application/x-www-form-urlencoded", strings.NewReader("action=unfavourite"))
	if status != 204 {
		t.Fatal(status)
	}
	status, body = request(t, s.HTTP, "GET", "/api/v2/me/beatmapset-favourites", tokens.AccessToken, "", nil)
	if status != 200 || !bytes.Contains(body, []byte(`"beatmapset_ids":[]`)) {
		t.Fatal(string(body))
	}
	base, _ := s.Repo.Friends(context.Background(), 1)
	if len(base) != 1 {
		t.Fatal("overlay mutated legacy repository")
	}
}

func TestStateFailureDoesNotAcknowledgeWrite(t *testing.T) {
	s := startTestServer(t)
	token := issueForTest(t, s, 1)
	// A directory at the destination makes replacing the snapshot fail on all platforms.
	broken := filepath.Join(t.TempDir(), "directory")
	if err := os.Mkdir(broken, 0700); err != nil {
		t.Fatal(err)
	}
	s.API.state.path = broken
	if err := s.API.state.revoke(token.AccessToken); err == nil {
		t.Fatal("unpersisted logout was acknowledged")
	}
	if _, ok := s.API.state.authenticate(token.AccessToken, s.API.clock()); !ok {
		t.Fatal("failed transaction mutated in-memory state")
	}
}

func TestBeatmapDownloadDoesNotForwardCredentials(t *testing.T) {
	s := startTestServer(t)
	token := issueForTest(t, s, 1)
	var calls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("client credentials reached archive source")
		}
		if r.URL.Path == "/d/21" {
			http.Redirect(w, r, "/archive", http.StatusFound)
			return
		}
		w.Write([]byte("an osu archive"))
	}))
	defer upstream.Close()
	s.API.config.DownloadBaseURL = upstream.URL + "/d"
	req, err := http.NewRequest("GET", s.HTTP.URL+"/api/v2/beatmapsets/21/download", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Cookie", "private_session=sensitive")
	response, err := s.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || string(body) != "an osu archive" || calls != 2 {
		t.Fatalf("archive response %d, requests %d", response.StatusCode, calls)
	}
}

func TestCorruptStateIsRejectedWithoutOverwritingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	broken := []byte("{\"version\":1,\"scores\":")
	if err := os.WriteFile(path, broken, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenState(path); err == nil {
		t.Fatal("corrupt authoritative state was accepted")
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, broken) {
		t.Fatal("corrupt state was overwritten")
	}
}
