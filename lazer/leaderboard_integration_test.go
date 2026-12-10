package lazer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
WHERE s.completed=3 AND s.special=0 AND u.privileges & 3 = 3 AND s.mods & ? = 0 AND s.play_mode BETWEEN 0 AND 3
AND b.ranked BETWEEN 2 AND 5 AND (b.mode=0 OR b.mode=s.play_mode)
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
		if score.LegacyScoreID == nil || score.LegacyTotalScore == nil || score.ClassicTotalScore == nil || score.RulesetID != fixture.Mode || score.BeatmapID != beatmap.ID || score.Accuracy < 0 || score.Accuracy > 1 || users[score.UserID] {
			t.Fatal("invalid legacy score mapping")
		}
		users[score.UserID] = true
		if index > 0 {
			previous := board.Scores[index-1]
			if aheadOnLeaderboard(*score.ClassicTotalScore, score.ID, *previous.ClassicTotalScore, previous.ID) {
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

	t.Run("ClassicSubmission", func(t *testing.T) {
		submit := func(scoreToken TokenResponse, payload string) Score {
			t.Helper()
			var form bytes.Buffer
			writer := multipart.NewWriter(&form)
			for key, value := range map[string]string{"ruleset_id": fmt.Sprint(fixture.Mode), "beatmap_hash": beatmap.Checksum, "version_hash": "test-client"} {
				if err := writer.WriteField(key, value); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			path := "/api/v2/beatmaps/" + idKey(beatmap.ID) + "/solo/scores"
			status, body := request(t, server, "POST", path, scoreToken.AccessToken, writer.FormDataContentType(), &form)
			var ticket Ticket
			if status != 200 || json.Unmarshal(body, &ticket) != nil || ticket.ID == 0 {
				t.Fatalf("play token returned %d: %s", status, body)
			}
			status, body = request(t, server, "PUT", path+"/"+idKey(ticket.ID), scoreToken.AccessToken, "application/json", strings.NewReader(payload))
			var score Score
			if status != 200 || json.Unmarshal(body, &score) != nil || score.ID != ticket.ID || !score.Ranked || score.ClassicTotalScore == nil {
				t.Fatalf("Classic submission returned %d: %s", status, body)
			}
			return score
		}

		payload := scoreBody(fixture.Mode)
		classic := submit(token, payload)
		lowerHD := strings.Replace(strings.Replace(payload, "987654", "500000", 1), `{"acronym":"CL"}`, `{"acronym":"CL"},{"acronym":"HD"}`, 1)
		if fixture.Mode != 3 {
			lowerHD = strings.Replace(lowerHD, `"great":124`, `"great":124,"large_tick_hit":20`, 1)
		}
		withHD := submit(token, lowerHD)
		// An existing stable player submitting again still occupies only one row.
		stableOwnerToken, err := api.state.issue(owner.UserID, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		ownerClassic := submit(stableOwnerToken, payload)

		fetchBoard := func(query string) Leaderboard {
			t.Helper()
			path := "/api/v2/beatmaps/" + idKey(beatmap.ID) + "/solo-scores?mode=" + modeNames[fixture.Mode] + query
			status, body := request(t, server, "GET", path, token.AccessToken, "", nil)
			var result Leaderboard
			if status != 200 || json.Unmarshal(body, &result) != nil {
				t.Fatalf("Classic leaderboard returned %d: %s", status, body)
			}
			return result
		}
		mixed := fetchBoard("&limit=1&offset=" + idKey(board.ScoreCount+1))
		if mixed.ScoreCount != board.ScoreCount+1 || len(mixed.Scores) != 0 || mixed.UserScore == nil || mixed.UserScore.Score.ID != classic.ID {
			t.Fatalf("incorrect mixed leaderboard or personal best: %+v", mixed)
		}
		leader := fetchBoard("&limit=1")
		wantFirst := owner.ID
		if *ownerClassic.ClassicTotalScore > *owner.ClassicTotalScore {
			wantFirst = classic.ID
		}
		if len(leader.Scores) != 1 || leader.Scores[0].ID != wantFirst {
			t.Fatal("leaderboard was not sorted by Classic points")
		}
		matchingMods := fetchBoard("&mods[]=CL&mods[]=HD&limit=1")
		if matchingMods.UserScore == nil || matchingMods.UserScore.Score.ID != withHD.ID {
			t.Fatal("exact mod filter did not select the matching Classic score")
		}
		friends := fetchBoard("&type=friends")
		if friends.ScoreCount != 1 || friends.UserScore == nil || friends.UserScore.Position != 1 || friends.UserScore.Score.ID != classic.ID {
			t.Fatal("friends leaderboard did not include the local user's Classic best")
		}
		stableOnly := fetchBoard("&legacy_only=1")
		if stableOnly.ScoreCount != board.ScoreCount || stableOnly.UserScore != nil {
			t.Fatal("stable-only filter included lazer scores")
		}
		personalURL := "/api/v2/beatmaps/" + idKey(beatmap.ID) + "/scores/users/" + idKey(TestUserID) + "?mode=" + modeNames[fixture.Mode]
		status, body := request(t, server, "GET", personalURL, token.AccessToken, "", nil)
		var personal ScoreWithPosition
		if status != 200 || json.Unmarshal(body, &personal) != nil || personal.Position != mixed.UserScore.Position || personal.Score.ID != classic.ID {
			t.Fatalf("personal Classic score returned %d: %s", status, body)
		}
	})
}
