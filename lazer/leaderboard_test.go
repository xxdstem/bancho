package lazer

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestClassicScoreDisplay(t *testing.T) {
	maximum := map[string]int{"great": 124, "large_tick_hit": 20, "large_bonus": 2}
	points := [...]int64{593379, 234584, 423037, 987654}
	for mode, want := range points {
		score := Score{RulesetID: mode, TotalScore: 987654, MaximumStatistics: maximum}
		classic, err := classicTotal(score)
		if err != nil || classic != want {
			t.Fatalf("%s Classic score is %d, want %d, error %v", modeNames[mode], classic, want, err)
		}
		score.TotalScore = legacyClientTotal(want, mode, maximum)
		displayed, err := classicTotal(score)
		if err != nil || displayed != want {
			t.Fatalf("%s client displays %d for stable score %d, error %v", modeNames[mode], displayed, want, err)
		}
	}
}

func TestStableScoreCardPreservesLegacyIdentityAndMods(t *testing.T) {
	row := legacyScoreRow{ID: 123, UserID: 2, Mode: 3, Total: 987654, MaxCombo: 150, CountGeki: 100, Mods: (1 << 9) | (1 << 6), Rank: "SS", PP: sql.NullFloat64{Float64: 123.45, Valid: true}, Accuracy: sql.NullFloat64{Float64: 100, Valid: true}, Time: 1234567890}
	score := row.score(Beatmap{ID: 11, MaxCombo: 150})
	if score.ID != 123 || score.LegacyScoreID == nil || *score.LegacyScoreID != 123 || score.LegacyTotalScore == nil || *score.LegacyTotalScore != 987654 || score.BeatmapID != 11 || score.UserID != 2 {
		t.Fatal("legacy identity or classic score changed")
	}
	if score.ClassicTotalScore == nil || *score.ClassicTotalScore != 987654 {
		t.Fatal("classic leaderboard points differ from the stable score")
	}
	if score.Accuracy != 1 || score.PP == nil || *score.PP != 123.45 || score.Rank != "X" || !score.Ranked || !score.Passed || score.HasReplay {
		t.Fatal("legacy score metadata mapped incorrectly")
	}
	if len(score.Mods) != 2 || score.Mods[0].Acronym != "CL" || score.Mods[1].Acronym != "NC" {
		t.Fatalf("NC duplicated DT or CL was omitted: %+v", score.Mods)
	}
	if score.Statistics["perfect"] != 100 || score.MaximumStatistics["perfect"] != 100 || score.MaximumStatistics["legacy_combo_increase"] != 50 {
		t.Fatal("mania statistics were not mapped")
	}
	encoded, err := json.Marshal(score)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(encoded, []byte(`"legacy_total_score":987654`)) {
		t.Fatal("classic score missing from JSON")
	}
}

func TestStableJudgementsUseRequestedRulesetNames(t *testing.T) {
	for _, test := range []struct {
		mode     int
		key      string
		count    int
		accuracy float64
	}{
		{0, "meh", 1, float64(3000+200+50) / 4200},
		{1, "ok", 2, float64(20+2) / 26},
		{2, "small_tick_miss", 3, float64(10+2+1) / 17},
		{3, "good", 3, float64(300*(10+4)+200*3+100*2+50) / 6300},
	} {
		row := legacyScoreRow{Mode: test.mode, Count300: 10, Count100: 2, Count50: 1, CountGeki: 4, CountKatu: 3, CountMiss: 1}
		score := row.score(Beatmap{ID: 11})
		if score.Statistics[test.key] != test.count {
			t.Fatalf("mode %d judgement mapping failed: %+v", test.mode, score.Statistics)
		}
		if math.Abs(score.Accuracy-test.accuracy) > 1e-9 {
			t.Fatalf("mode %d accuracy %f, want %f", test.mode, score.Accuracy, test.accuracy)
		}
	}
}

func TestStableModFilterDistinguishesAllFromNoMod(t *testing.T) {
	all, err := parseLegacyMods(nil)
	if err != nil || all != nil {
		t.Fatal("empty filter must include every mod combination")
	}
	none, err := parseLegacyMods([]string{"NM"})
	if err != nil || none == nil || *none != 0 {
		t.Fatal("NM must filter to no mod")
	}
	mask, err := parseLegacyMods([]string{"CL", "NC", "PF"})
	if err != nil || *mask != (1<<9|1<<6|1<<14|1<<5) {
		t.Fatal("NC/PF implied bits not normalised")
	}
	for _, mods := range [][]string{{"NM", "DT"}, {"RX"}, {"AP"}, {"unknown"}} {
		if _, err := parseLegacyMods(mods); err == nil {
			t.Fatalf("unsupported combination accepted: %v", mods)
		}
	}
}

func TestLeaderboardUserSummaryOmitsUnloadedStatistics(t *testing.T) {
	row := legacyScoreRow{ID: 1, UserID: 2, Mode: 0, Username: "Player", Country: "RU", Privileges: 3}
	score := row.score(Beatmap{ID: 11})
	if score.User == nil || !score.User.IsActive || score.User.Username != "Player" {
		t.Fatal("public user summary missing")
	}
	encoded, err := json.Marshal(score.User)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(`"statistics"`)) || bytes.Contains(encoded, []byte(`"statistics_rulesets"`)) {
		t.Fatal("unloaded statistics were sent in a compact user response")
	}
	if !bytes.Contains(encoded, []byte(`"country_code":"RU"`)) {
		t.Fatal("country missing from compact user response")
	}
}

func TestLeaderboardReturnsStablePlayersAndPersonalPosition(t *testing.T) {
	s := startTestServer(t)
	beatmap, _ := s.Repo.Beatmap(nil, BeatmapLookup{ID: 11})
	first := legacyScoreRow{ID: 101, UserID: 2, Username: "Other Player", Country: "RU", Privileges: 3, Mode: 0, Total: 1000000, Count300: 100, Rank: "X"}.score(beatmap)
	second := legacyScoreRow{ID: 102, UserID: 1, Mode: 0, Total: 900000, Count300: 90, Count100: 10, Rank: "A"}.score(beatmap)
	s.Repo.leaderboard = Leaderboard{Scores: []Score{first, second}, ScoreCount: 2, UserScore: &ScoreWithPosition{Position: 2, Score: second}}
	token := issueForTest(t, s, 1)
	status, body := request(t, s.HTTP, "GET", "/api/v2/beatmaps/11/scores?mode=osu&type=global", token.AccessToken, "", nil)
	if status != 200 {
		t.Fatalf("leaderboard %d: %s", status, body)
	}
	var board Leaderboard
	if err := json.Unmarshal(body, &board); err != nil {
		t.Fatal(err)
	}
	if board.ScoreCount != 2 || len(board.Scores) != 2 || board.Scores[0].User == nil || board.Scores[0].User.Username != "Other Player" || board.UserScore == nil || board.UserScore.Position != 2 || board.UserScore.Score.User.Username != "Test Player" {
		t.Fatalf("incomplete score cards: %s", body)
	}
	if board.Scores[0].User.AvatarURL != s.API.config.PublicURL+"/avatars/2"+avatarURLVersion || board.UserScore.Score.User.AvatarURL != s.API.config.PublicURL+"/avatars/1"+avatarURLVersion {
		t.Fatalf("incorrect leaderboard avatars: %s", body)
	}
	status, body = request(t, s.HTTP, "GET", "/api/v2/beatmaps/11/scores/users/1?mode=osu", token.AccessToken, "", nil)
	if status != 200 || !bytes.Contains(body, []byte(`"position":2`)) {
		t.Fatalf("personal score %d: %s", status, body)
	}
	status, body = request(t, s.HTTP, "GET", "/api/v2/scores/101", token.AccessToken, "", nil)
	if status != 200 || !bytes.Contains(body, []byte(`"legacy_score_id":101`)) {
		t.Fatalf("stable score detail %d: %s", status, body)
	}
}

func TestLeaderboardPassesScopeModsAndPaginationToRepository(t *testing.T) {
	s := startTestServer(t)
	token := issueForTest(t, s, 1)
	status, _ := request(t, s.HTTP, "GET", "/api/v2/beatmaps/11/scores?type=friend&mode=taiko&mods[]=HD&mods[]=NC&limit=10&offset=20", token.AccessToken, "", nil)
	if status != 200 {
		t.Fatal(status)
	}
	query := s.Repo.leaderboardQuery
	if query.Mode != 1 || query.Limit != 10 || query.Offset != 20 || query.Mods == nil || *query.Mods != (8|64|512) || len(query.Friends) != 2 || query.Friends[0] != 1 || query.Friends[1] != 2 {
		t.Fatalf("wrong board query: %+v", query)
	}
	request(t, s.HTTP, "POST", "/api/v2/blocks?target=2", token.AccessToken, "", nil)
	request(t, s.HTTP, "GET", "/api/v2/beatmaps/11/scores?type=friend", token.AccessToken, "", nil)
	if query = s.Repo.leaderboardQuery; len(query.Friends) != 1 || query.Friends[0] != 1 {
		t.Fatal("locally blocked friend was included")
	}
	request(t, s.HTTP, "GET", "/api/v2/beatmaps/11/scores?type=country", token.AccessToken, "", nil)
	if s.Repo.leaderboardQuery.Country != "RU" {
		t.Fatal("country scope did not use authenticated player's country")
	}
	for _, query := range []string{"mode=unknown", "type=team", "limit=101", "offset=-1", "mods[]=NM&mods[]=DT", "mods[]=DA"} {
		status, _ := request(t, s.HTTP, "GET", "/api/v2/beatmaps/11/scores?"+query, token.AccessToken, "", nil)
		if status != 422 {
			t.Fatalf("invalid board query %s returned %d", query, status)
		}
	}
	status, _ = request(t, s.HTTP, "GET", "/api/v2/beatmaps/12/scores?mode=osu", token.AccessToken, "", nil)
	if status != 422 {
		t.Fatal("mania-to-osu conversion allowed in leaderboard")
	}
	status, body := request(t, s.HTTP, "GET", "/api/v2/beatmaps/11/scores", token.AccessToken, "", nil)
	if status != 200 || !strings.Contains(string(body), `"scores":[]`) {
		t.Fatal("empty board not represented as JSON array")
	}
}
