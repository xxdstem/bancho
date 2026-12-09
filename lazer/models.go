// Package lazer implements the osu!lazer HTTP API alongside the stable Bancho protocol.
package lazer

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

var ErrNotFound = sql.ErrNoRows

var modeNames = [...]string{"osu", "taiko", "fruits", "mania"}
var rippleModes = [...]string{"std", "taiko", "ctb", "mania"}

type Account struct {
	ID           int64  `db:"id"`
	Username     string `db:"username"`
	PasswordHash string `db:"password_md5"`
	Privileges   int64  `db:"privileges"`
	SilenceEnd   int64  `db:"silence_end"`
	Registered   int64  `db:"register_datetime"`
	LastVisit    int64  `db:"latest_activity"`
}

type User struct {
	summary                   bool
	ID                        int64                 `json:"id"`
	Username                  string                `json:"username"`
	CountryCode               string                `json:"country_code"`
	AvatarURL                 string                `json:"avatar_url"`
	CoverURL                  string                `json:"cover_url"`
	JoinDate                  time.Time             `json:"join_date"`
	LastVisit                 *time.Time            `json:"last_visit"`
	IsActive                  bool                  `json:"is_active"`
	IsOnline                  bool                  `json:"is_online"`
	IsDeleted                 bool                  `json:"is_deleted"`
	IsSupporter               bool                  `json:"is_supporter"`
	PMFriendsOnly             bool                  `json:"pm_friends_only"`
	Playmode                  string                `json:"playmode"`
	Statistics                Statistics            `json:"statistics"`
	StatisticsRulesets        map[string]Statistics `json:"statistics_rulesets"`
	Country                   map[string]string     `json:"country"`
	Groups                    []any                 `json:"groups"`
	Badges                    []any                 `json:"badges"`
	PreviousUsernames         []string              `json:"previous_usernames"`
	ProfileOrder              []string              `json:"profile_order"`
	SessionVerificationMethod *string               `json:"session_verification_method"`
	ScoreProcessingNoticeURL  string                `json:"score_processing_notice_url"`
}

func (u User) MarshalJSON() ([]byte, error) {
	if u.summary {
		return json.Marshal(map[string]any{
			"id": u.ID, "username": u.Username, "country_code": u.CountryCode, "country": u.Country,
			"avatar_url": u.AvatarURL, "cover_url": u.CoverURL, "is_active": u.IsActive, "is_online": u.IsOnline,
			"is_supporter": u.IsSupporter, "is_deleted": u.IsDeleted, "join_date": u.JoinDate, "last_visit": u.LastVisit,
		})
	}
	type fullUser User
	return json.Marshal(fullUser(u))
}

type Statistics struct {
	Level          Level          `json:"level"`
	IsRanked       bool           `json:"is_ranked"`
	GlobalRank     *int64         `json:"global_rank"`
	CountryRank    *int64         `json:"country_rank"`
	PP             float64        `json:"pp"`
	RankedScore    int64          `json:"ranked_score"`
	Accuracy       float64        `json:"hit_accuracy"`
	PlayCount      int64          `json:"play_count"`
	PlayTime       int64          `json:"play_time"`
	TotalScore     int64          `json:"total_score"`
	TotalHits      int64          `json:"total_hits"`
	MaxCombo       int64          `json:"maximum_combo"`
	ReplaysWatched int64          `json:"replays_watched_by_others"`
	GradeCounts    map[string]int `json:"grade_counts"`
}

type Level struct {
	Current  int `json:"current"`
	Progress int `json:"progress"`
}

type Beatmap struct {
	ID          int64       `json:"id"`
	SetID       int64       `json:"beatmapset_id"`
	Checksum    string      `json:"checksum"`
	UserID      int64       `json:"user_id"`
	Version     string      `json:"version"`
	Status      string      `json:"status"`
	Ranked      int         `json:"ranked"`
	Mode        string      `json:"mode"`
	ModeInt     int         `json:"mode_int"`
	Difficulty  float64     `json:"difficulty_rating"`
	AR          float64     `json:"ar"`
	OD          float64     `json:"accuracy"`
	CS          float64     `json:"cs"`
	HP          float64     `json:"drain"`
	BPM         float64     `json:"bpm"`
	TotalLength int64       `json:"total_length"`
	HitLength   int64       `json:"hit_length"`
	MaxCombo    int64       `json:"max_combo"`
	LastUpdated time.Time   `json:"last_updated"`
	Playcount   int64       `json:"playcount"`
	Passcount   int64       `json:"passcount"`
	Convert     bool        `json:"convert"`
	Beatmapset  *Beatmapset `json:"beatmapset,omitempty"`
}

type Beatmapset struct {
	ID             int64             `json:"id"`
	Artist         string            `json:"artist"`
	ArtistUnicode  string            `json:"artist_unicode"`
	Title          string            `json:"title"`
	TitleUnicode   string            `json:"title_unicode"`
	Creator        string            `json:"creator"`
	UserID         int64             `json:"user_id"`
	Status         string            `json:"status"`
	Ranked         int               `json:"ranked"`
	BPM            float64           `json:"bpm"`
	FavouriteCount int64             `json:"favourite_count"`
	HasFavourited  bool              `json:"has_favourited"`
	PlayCount      int64             `json:"play_count"`
	NSFW           bool              `json:"nsfw"`
	Video          bool              `json:"video"`
	Storyboard     bool              `json:"storyboard"`
	PreviewURL     string            `json:"preview_url"`
	Covers         map[string]string `json:"covers"`
	LastUpdated    time.Time         `json:"last_updated"`
	Tags           string            `json:"tags"`
	Availability   map[string]any    `json:"availability"`
	Beatmaps       []Beatmap         `json:"beatmaps,omitempty"`
	Converts       []Beatmap         `json:"converts"`
}

type BeatmapLookup struct {
	ID                 int64
	Checksum, Filename string
}
type Search struct {
	Query  string
	Mode   int
	Status string
	After  int64
	Limit  int
}
type SearchResult struct {
	Sets         []Beatmapset     `json:"beatmapsets"`
	Total        int64            `json:"total"`
	Cursor       map[string]int64 `json:"cursor"`
	CursorString *string          `json:"cursor_string"`
	Error        *string          `json:"error"`
}

type Relation struct {
	TargetID int64  `json:"target_id"`
	Type     string `json:"relation_type"`
	Mutual   bool   `json:"mutual"`
	Target   *User  `json:"target"`
}

type Channel struct {
	ID                 int64   `json:"channel_id" db:"id"`
	Name               string  `json:"name" db:"name"`
	Description        string  `json:"description" db:"description"`
	Type               string  `json:"type"`
	Users              []int64 `json:"users"`
	ActiveUserCount    int     `json:"active_user_count"`
	MessageLengthLimit int     `json:"message_length_limit"`
	LastMessageID      *int64  `json:"last_message_id"`
	LastReadID         *int64  `json:"last_read_id"`
	Writable           bool    `json:"-" db:"public_write"`
}

// Repository exposes reads of the stable database. Lazer writes use State.
type Repository interface {
	AccountByName(context.Context, string) (Account, error)
	AccountByID(context.Context, int64) (Account, error)
	User(context.Context, int64, int) (User, error)
	AddUserRanks(context.Context, *User, int) error
	Beatmap(context.Context, BeatmapLookup) (Beatmap, error)
	Beatmapset(context.Context, int64) (Beatmapset, error)
	Search(context.Context, Search) (SearchResult, error)
	Friends(context.Context, int64) ([]Relation, error)
	Favourites(context.Context, int64) ([]int64, error)
	Channels(context.Context) ([]Channel, error)
	Leaderboard(context.Context, Beatmap, LeaderboardQuery) (Leaderboard, error)
	LegacyScore(context.Context, int64) (Score, error)
}

type LeaderboardQuery struct {
	Mode    int
	UserID  int64
	Scope   string
	Country string
	Friends []int64
	Mods    *uint32
	Limit   int
	Offset  int

	localScores []Score
}

type ScoreWithPosition struct {
	Position int64 `json:"position"`
	Score    Score `json:"score"`
}

type Leaderboard struct {
	Scores     []Score            `json:"scores"`
	ScoreCount int64              `json:"score_count"`
	UserScore  *ScoreWithPosition `json:"user_score"`
}

type Mod struct {
	Acronym  string                     `json:"acronym"`
	Settings map[string]json.RawMessage `json:"settings,omitempty"`
}

type Score struct {
	ID                    int64          `json:"id"`
	UserID                int64          `json:"user_id"`
	BeatmapID             int64          `json:"beatmap_id"`
	RulesetID             int            `json:"ruleset_id"`
	BuildID               *int64         `json:"build_id,omitempty"`
	Passed                bool           `json:"passed"`
	TotalScore            int64          `json:"total_score"`
	TotalScoreWithoutMods int64          `json:"total_score_without_mods"`
	ClassicTotalScore     *int64         `json:"classic_total_score,omitempty"`
	Accuracy              float64        `json:"accuracy"`
	MaxCombo              int            `json:"max_combo"`
	Rank                  string         `json:"rank"`
	StartedAt             *time.Time     `json:"started_at"`
	EndedAt               time.Time      `json:"ended_at"`
	Mods                  []Mod          `json:"mods"`
	Statistics            map[string]int `json:"statistics"`
	MaximumStatistics     map[string]int `json:"maximum_statistics"`
	Pauses                []int          `json:"pauses"`
	LegacyScoreID         *int64         `json:"legacy_score_id,omitempty"`
	LegacyTotalScore      *int64         `json:"legacy_total_score,omitempty"`
	PP                    *float64       `json:"pp"`
	Ranked                bool           `json:"ranked"`
	Preserve              bool           `json:"preserve"`
	Processed             bool           `json:"processed"`
	HasReplay             bool           `json:"has_replay"`
	User                  *User          `json:"user,omitempty"`
	Beatmap               *Beatmap       `json:"beatmap,omitempty"`
}
