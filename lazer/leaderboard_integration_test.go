package lazer

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
)

func TestRippleLeaderboardIntegration(t *testing.T) {
	dsn := os.Getenv("BANCHO_TEST_DSN")
	if dsn == "" {
		t.Skip("set BANCHO_TEST_DSN for read-only MySQL leaderboard checks")
	}
	db, err := sqlx.Connect("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	repo := &RippleRepository{DB: db}
	var fixture struct {
		Checksum string `db:"beatmap_md5"`
		Mode     int    `db:"play_mode"`
	}
	err = db.GetContext(ctx, &fixture, `SELECT s.beatmap_md5,s.play_mode FROM scores s FORCE INDEX(PRIMARY)
JOIN users u ON u.id=s.userid JOIN beatmaps b ON b.beatmap_md5=s.beatmap_md5
WHERE s.completed=3 AND s.special=0 AND u.privileges & 3 = 3 AND s.mods & ? = 0
ORDER BY s.id DESC LIMIT 1`, legacyUnrankedMods)
	if err != nil {
		t.Fatal(err)
	}
	beatmap, err := repo.Beatmap(ctx, BeatmapLookup{Checksum: fixture.Checksum})
	if err != nil {
		t.Fatal(err)
	}
	query := LeaderboardQuery{Mode: fixture.Mode, Scope: "global", Limit: 3}
	board, err := repo.Leaderboard(ctx, beatmap, query)
	if err != nil {
		t.Fatal(err)
	}
	if len(board.Scores) == 0 || board.ScoreCount < int64(len(board.Scores)) {
		t.Fatal("populated stable map returned an empty leaderboard")
	}
	var expected int64
	err = db.GetContext(ctx, &expected, `SELECT COUNT(DISTINCT s.userid) FROM scores s JOIN users u ON u.id=s.userid
WHERE s.beatmap_md5=? AND s.play_mode=? AND s.completed=3 AND s.special=0 AND u.privileges & 3 = 3 AND s.mods & ? = 0`, fixture.Checksum, fixture.Mode, legacyUnrankedMods)
	if err != nil {
		t.Fatal(err)
	}
	if board.ScoreCount != expected {
		t.Fatalf("score_count=%d, distinct public players=%d", board.ScoreCount, expected)
	}
	users := map[int64]bool{}
	for index, score := range board.Scores {
		if score.LegacyScoreID == nil || score.LegacyTotalScore == nil || score.RulesetID != fixture.Mode || score.BeatmapID != beatmap.ID || score.Accuracy < 0 || score.Accuracy > 1 || users[score.UserID] {
			t.Fatal("invalid legacy score mapping")
		}
		users[score.UserID] = true
		if index > 0 {
			previous := board.Scores[index-1]
			if previous.TotalScore < score.TotalScore || (previous.TotalScore == score.TotalScore && previous.ID > score.ID) {
				t.Fatal("leaderboard order is unstable")
			}
		}
	}
	owner := board.Scores[0]
	query.UserID = owner.UserID
	query.Limit = 1
	query.Offset = int(board.ScoreCount)
	personal, err := repo.Leaderboard(ctx, beatmap, query)
	if err != nil {
		t.Fatal(err)
	}
	if len(personal.Scores) != 0 || personal.UserScore == nil || personal.UserScore.Position != 1 || personal.UserScore.Score.ID != owner.ID {
		t.Fatal("personal rank disappeared outside the requested page")
	}
	query.Offset = 0
	query.Scope = "friend"
	query.Friends = []int64{owner.UserID}
	friends, err := repo.Leaderboard(ctx, beatmap, query)
	if err != nil {
		t.Fatal(err)
	}
	if friends.ScoreCount != 1 || len(friends.Scores) != 1 || friends.Scores[0].UserID != owner.UserID {
		t.Fatal("friend scope returned unrelated users")
	}
	query.Scope = "country"
	user, err := repo.User(ctx, owner.UserID, fixture.Mode)
	if err != nil {
		t.Fatal(err)
	}
	query.Country = user.CountryCode
	country, err := repo.Leaderboard(ctx, beatmap, query)
	if err != nil {
		t.Fatal(err)
	}
	for _, score := range country.Scores {
		profile, err := repo.User(ctx, score.UserID, fixture.Mode)
		if err != nil || profile.CountryCode != query.Country {
			t.Fatal("country scope returned an unrelated country")
		}
	}
	query.Scope = "global"
	var acronyms []string
	for _, mod := range owner.Mods {
		acronyms = append(acronyms, mod.Acronym)
	}
	query.Mods, err = parseLegacyMods(acronyms)
	if err != nil {
		t.Fatal(err)
	}
	modded, err := repo.Leaderboard(ctx, beatmap, query)
	if err != nil {
		t.Fatal(err)
	}
	if modded.UserScore == nil {
		t.Fatal("mod filter excluded its own matching score")
	}
	detail, err := repo.LegacyScore(ctx, owner.ID)
	if err != nil || detail.ID != owner.ID || detail.BeatmapID != beatmap.ID {
		t.Fatal("legacy score detail did not match the leaderboard")
	}
	api, err := NewServer(repo, Config{PublicURL: "https://osu.ppy.sh", ClientID: "5", ClientSecret: "integration-client", TestAuthEnabled: true, StateFile: filepath.Join(t.TempDir(), "state.json")})
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	server := httptest.NewServer(api)
	defer server.Close()
	token, err := api.state.issue(TestUserID, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/beatmaps/" + idKey(beatmap.ID) + "/scores?mode=" + modeNames[fixture.Mode] + "&limit=3"
	status, body := request(t, server, "GET", path, token.AccessToken, "", nil)
	if status != 200 {
		t.Fatalf("HTTP leaderboard returned %d: %s", status, body)
	}
	var response Leaderboard
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Scores) == 0 || response.Scores[0].User == nil || response.Scores[0].User.Username == "" {
		t.Fatal("HTTP leaderboard has no user cards")
	}
	t.Logf("Validated stable leaderboard for map %d: %d public players; ordering, personal rank, friend/country/mod filters and HTTP serialization. SELECT only.", beatmap.ID, board.ScoreCount)
}
