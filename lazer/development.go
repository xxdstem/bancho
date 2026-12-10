package lazer

import (
	"context"
	"strings"
	"time"

	"bancho/common"
)

// TestUserID is reserved for the explicitly enabled, local development account.
// It fits the client's signed 32-bit user IDs without impersonating a DB user.
const TestUserID int64 = 2_147_483_646

type developmentRepository struct {
	base    Repository
	account Account
}

func withTestAccount(base Repository) Repository {
	return &developmentRepository{base: base, account: Account{
		ID: TestUserID, Username: "test", PasswordHash: common.CryptPass("test"), Privileges: 3,
		Registered: time.Now().UTC().Unix(),
	}}
}

func (s *developmentRepository) AccountByName(ctx context.Context, name string) (Account, error) {
	if common.SafeUsername(name) == "test" {
		return s.account, nil
	}
	if s.base == nil {
		return Account{}, ErrNotFound
	}
	return s.base.AccountByName(ctx, name)
}

func (s *developmentRepository) AccountByID(ctx context.Context, id int64) (Account, error) {
	if id == TestUserID {
		return s.account, nil
	}
	if s.base == nil {
		return Account{}, ErrNotFound
	}
	return s.base.AccountByID(ctx, id)
}

func (s *developmentRepository) User(ctx context.Context, id int64, mode int) (User, error) {
	if id != TestUserID {
		if s.base == nil {
			return User{}, ErrNotFound
		}
		return s.base.User(ctx, id, mode)
	}
	stats := make(map[string]Statistics, len(modeNames))
	for _, name := range modeNames {
		stats[name] = Statistics{Level: Level{Current: 1}, GradeCounts: map[string]int{"ss": 0, "ssh": 0, "s": 0, "sh": 0, "a": 0}}
	}
	return User{ID: id, Username: "test", CountryCode: "XX", Country: map[string]string{"code": "XX", "name": "Unknown"},
		JoinDate: time.Unix(s.account.Registered, 0).UTC(), IsActive: true, Playmode: modeNames[mode], Statistics: stats[modeNames[mode]],
		StatisticsRulesets: stats, Groups: []any{}, Badges: []any{}, PreviousUsernames: []string{}, ProfileOrder: []string{}}, nil
}

func (s *developmentRepository) AddUserRanks(ctx context.Context, user *User, mode int) error {
	if user.ID == TestUserID || s.base == nil {
		return nil
	}
	return s.base.AddUserRanks(ctx, user, mode)
}

func (s *developmentRepository) Friends(ctx context.Context, id int64) ([]Relation, error) {
	if id == TestUserID || s.base == nil {
		return []Relation{}, nil
	}
	return s.base.Friends(ctx, id)
}
func (s *developmentRepository) Favourites(ctx context.Context, id int64) ([]int64, error) {
	if id == TestUserID || s.base == nil {
		return []int64{}, nil
	}
	return s.base.Favourites(ctx, id)
}
func (s *developmentRepository) Channels(ctx context.Context) ([]Channel, error) {
	p, _ := ctx.Value(principalKey{}).(principal)
	if p.Account.ID == TestUserID || s.base == nil {
		return []Channel{{ID: 1, Name: "#osu", Description: "Local development chat", Type: "PUBLIC", Writable: true, Users: []int64{}, MessageLengthLimit: 500}}, nil
	}
	return s.base.Channels(ctx)
}
func (s *developmentRepository) Beatmap(ctx context.Context, lookup BeatmapLookup) (Beatmap, error) {
	if s.base == nil {
		return Beatmap{}, ErrNotFound
	}
	return s.base.Beatmap(ctx, lookup)
}
func (s *developmentRepository) Beatmapset(ctx context.Context, id int64) (Beatmapset, error) {
	if s.base == nil {
		return Beatmapset{}, ErrNotFound
	}
	return s.base.Beatmapset(ctx, id)
}
func (s *developmentRepository) Search(ctx context.Context, search Search) (SearchResult, error) {
	if s.base == nil {
		return SearchResult{Sets: []Beatmapset{}}, nil
	}
	return s.base.Search(ctx, search)
}

func (s *Server) authSource(id int64, username string) string {
	if s.config.TestAuthEnabled && (id == TestUserID || strings.EqualFold(strings.TrimSpace(username), "test")) {
		return "test"
	}
	return "database"
}

func (s *developmentRepository) Leaderboard(ctx context.Context, beatmap Beatmap, query LeaderboardQuery) (Leaderboard, error) {
	if s.base == nil {
		return Leaderboard{Scores: []Score{}}, nil
	}
	if query.UserID == TestUserID && len(query.localScores) == 0 {
		query.UserID = 0
	}
	return s.base.Leaderboard(ctx, beatmap, query)
}
func (s *developmentRepository) LegacyScore(ctx context.Context, id int64) (Score, error) {
	if s.base == nil {
		return Score{}, ErrNotFound
	}
	return s.base.LegacyScore(ctx, id)
}
