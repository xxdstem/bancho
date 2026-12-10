package lazer

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"bancho/common"
	"github.com/gomodule/redigo/redis"
	"github.com/jmoiron/sqlx"
)

type RippleRepository struct {
	DB           *sqlx.DB
	AssetBaseURL string
	rankRedis    *redis.Pool
}

const accountColumns = "id, username, password_md5, privileges, silence_end, register_datetime, latest_activity"

func (s *RippleRepository) AccountByName(ctx context.Context, name string) (Account, error) {
	var account Account
	err := s.DB.GetContext(ctx, &account, "SELECT "+accountColumns+" FROM users WHERE username_safe = ? OR username = ? LIMIT 1", common.SafeUsername(name), strings.TrimSpace(name))
	return account, err
}

func (s *RippleRepository) AccountByID(ctx context.Context, id int64) (Account, error) {
	var account Account
	err := s.DB.GetContext(ctx, &account, "SELECT "+accountColumns+" FROM users WHERE id = ?", id)
	return account, err
}

func (s *RippleRepository) User(ctx context.Context, id int64, mode int) (User, error) {
	a, err := s.AccountByID(ctx, id)
	if err != nil {
		return User{}, err
	}
	u := User{ID: a.ID, Username: a.Username, CountryCode: "XX", JoinDate: time.Unix(a.Registered, 0).UTC(), IsActive: a.Privileges&3 == 3,
		IsSupporter: a.Privileges&4 != 0, Playmode: modeNames[mode], StatisticsRulesets: make(map[string]Statistics),
		Groups: []any{}, Badges: []any{}, PreviousUsernames: []string{}, ProfileOrder: []string{}}
	if a.LastVisit > 0 {
		visit := time.Unix(a.LastVisit, 0).UTC()
		u.LastVisit = &visit
	}
	row := make(map[string]any)
	err = s.DB.QueryRowxContext(ctx, "SELECT * FROM users_stats WHERE id = ?", id).MapScan(row)
	if err != nil && err != sql.ErrNoRows {
		return User{}, err
	}
	if country := strings.ToUpper(textColumn(row["country"])); len(country) == 2 {
		u.CountryCode = country
	}
	u.CoverURL = rippleCoverURL(textColumn(row["background"]), textColumn(row["cover_small"]))
	u.Country = map[string]string{"code": u.CountryCode, "name": u.CountryCode}
	for i, suffix := range rippleModes {
		level := math.Max(1, numberColumn(row["level_"+suffix]))
		stats := Statistics{Level: Level{Current: int(level), Progress: int((level - math.Floor(level)) * 100)},
			IsRanked: u.IsActive, PP: numberColumn(row["pp_"+suffix]), RankedScore: int64(numberColumn(row["ranked_score_"+suffix])),
			Accuracy: numberColumn(row["avg_accuracy_"+suffix]), PlayCount: int64(numberColumn(row["playcount_"+suffix])),
			TotalScore: int64(numberColumn(row["total_score_"+suffix])), TotalHits: int64(numberColumn(row["total_hits_"+suffix])),
			MaxCombo: int64(numberColumn(row["max_combo_"+suffix])), ReplaysWatched: int64(numberColumn(row["replays_watched_"+suffix])),
			GradeCounts: map[string]int{"ss": 0, "ssh": 0, "s": 0, "sh": 0, "a": 0}}
		// Ripple stores playtime as an aggregate, so it cannot be attributed to individual rulesets.
		u.StatisticsRulesets[modeNames[i]] = stats
	}
	u.Statistics = u.StatisticsRulesets[modeNames[mode]]
	return u, nil
}

func rippleCoverURL(background, thumbnail string) string {
	origin := url.URL{Scheme: "https", Host: "osugatari.ru"}
	for _, candidate := range []string{background, thumbnail} {
		image, err := url.Parse(strings.TrimSpace(candidate))
		if err != nil || image.Path == "" || image.User != nil {
			continue
		}
		image = origin.ResolveReference(image)
		if image.Hostname() != "" && (image.Scheme == "https" || image.Scheme == "http") {
			return image.String()
		}
	}
	return ""
}

func textColumn(value any) string {
	if value == nil {
		return ""
	}
	if bytes, ok := value.([]byte); ok {
		return string(bytes)
	}
	return fmt.Sprint(value)
}
func numberColumn(value any) float64 { n, _ := strconv.ParseFloat(textColumn(value), 64); return n }

type rippleBeatmap struct {
	ID          int64   `db:"beatmap_id"`
	SetID       int64   `db:"beatmapset_id"`
	Checksum    string  `db:"beatmap_md5"`
	Artist      string  `db:"artist"`
	Title       string  `db:"title"`
	Version     string  `db:"version"`
	Creator     string  `db:"creator"`
	CreatorID   int64   `db:"creator_id"`
	Mode        int     `db:"mode"`
	Ranked      int     `db:"ranked"`
	AR          float64 `db:"ar"`
	OD          float64 `db:"od"`
	HP          float64 `db:"hp"`
	CS          float64 `db:"cs"`
	BPM         float64 `db:"bpm"`
	Std         float64 `db:"difficulty_std"`
	Taiko       float64 `db:"difficulty_taiko"`
	Catch       float64 `db:"difficulty_ctb"`
	Mania       float64 `db:"difficulty_mania"`
	MaxCombo    int64   `db:"max_combo"`
	HitLength   int64   `db:"hit_length"`
	TotalLength int64   `db:"total_length"`
	Updated     int64   `db:"latest_update"`
	Favourites  int64   `db:"favourite_count"`
}

const beatmapColumns = `beatmap_id, beatmapset_id, beatmap_md5, artist, title, version,
COALESCE(creator, '') AS creator, COALESCE(creator_id, 0) AS creator_id, mode, ranked, ar, od, hp, cs, bpm,
difficulty_std, difficulty_taiko, difficulty_ctb, difficulty_mania, max_combo, hit_length,
COALESCE(total_length, hit_length) AS total_length, COALESCE(latest_update, 0) AS latest_update, favourite_count`

func mapStatus(ranked int) (int, string) {
	switch ranked {
	case 2:
		return 1, "ranked"
	case 3:
		return 2, "approved"
	case 4:
		return 3, "qualified"
	case 5:
		return 4, "loved"
	case 1:
		return 0, "pending"
	default:
		return -2, "graveyard"
	}
}

func (s *RippleRepository) convertBeatmap(row rippleBeatmap) Beatmap {
	mode := row.Mode
	if mode < 0 || mode > 3 {
		mode = 0
	}
	ranked, status := mapStatus(row.Ranked)
	stars := [...]float64{row.Std, row.Taiko, row.Catch, row.Mania}
	return Beatmap{ID: row.ID, SetID: row.SetID, Checksum: row.Checksum, UserID: row.CreatorID, Version: row.Version,
		Status: status, Ranked: ranked, Mode: modeNames[mode], ModeInt: mode, Difficulty: stars[mode],
		AR: row.AR, OD: row.OD, HP: row.HP, CS: row.CS, BPM: row.BPM, MaxCombo: row.MaxCombo,
		TotalLength: row.TotalLength, HitLength: row.HitLength, LastUpdated: time.Unix(row.Updated, 0).UTC()}
}

func (s *RippleRepository) convertSet(row rippleBeatmap) Beatmapset {
	ranked, status := mapStatus(row.Ranked)
	assetBase := strings.TrimRight(s.AssetBaseURL, "/")
	if assetBase == "" {
		assetBase = "https://assets.ppy.sh"
	}
	coverBase := fmt.Sprintf("%s/beatmaps/%d/covers/", assetBase, row.SetID)
	covers := make(map[string]string)
	for _, variant := range []string{"cover", "card", "list", "slimcover"} {
		covers[variant] = coverBase + variant + ".jpg"
		covers[variant+"@2x"] = coverBase + variant + "@2x.jpg"
	}
	return Beatmapset{ID: row.SetID, Artist: row.Artist, ArtistUnicode: row.Artist, Title: row.Title, TitleUnicode: row.Title,
		Creator: row.Creator, UserID: row.CreatorID, Status: status, Ranked: ranked, BPM: row.BPM, FavouriteCount: row.Favourites,
		Covers: covers, PreviewURL: fmt.Sprintf("https://b.ppy.sh/preview/%d.mp3", row.SetID), LastUpdated: time.Unix(row.Updated, 0).UTC(),
		Availability: map[string]any{"download_disabled": false, "more_information": nil}, Converts: []Beatmap{}}
}

func (s *RippleRepository) Beatmap(ctx context.Context, lookup BeatmapLookup) (Beatmap, error) {
	var row rippleBeatmap
	query := "SELECT " + beatmapColumns + " FROM beatmaps WHERE "
	args := []any{}
	if lookup.ID > 0 {
		query += "beatmap_id = ?"
		args = append(args, lookup.ID)
	} else if lookup.Checksum != "" {
		query += "beatmap_md5 = ?"
		args = append(args, lookup.Checksum)
	} else {
		return Beatmap{}, ErrNotFound
	}
	if lookup.ID > 0 && lookup.Checksum != "" {
		query += " AND beatmap_md5 = ?"
		args = append(args, lookup.Checksum)
	}
	if err := s.DB.GetContext(ctx, &row, query+" LIMIT 1", args...); err != nil {
		return Beatmap{}, err
	}
	beatmap := s.convertBeatmap(row)
	set := s.convertSet(row)
	beatmap.Beatmapset = &set
	return beatmap, nil
}

func (s *RippleRepository) Beatmapset(ctx context.Context, id int64) (Beatmapset, error) {
	rows := []rippleBeatmap{}
	if err := s.DB.SelectContext(ctx, &rows, "SELECT "+beatmapColumns+" FROM beatmaps WHERE beatmapset_id = ? ORDER BY beatmap_id LIMIT 256", id); err != nil {
		return Beatmapset{}, err
	}
	if len(rows) == 0 {
		return Beatmapset{}, ErrNotFound
	}
	set := s.convertSet(rows[0])
	for _, row := range rows {
		set.Beatmaps = append(set.Beatmaps, s.convertBeatmap(row))
	}
	return set, nil
}

func (s *RippleRepository) Search(ctx context.Context, search Search) (SearchResult, error) {
	conditions := []string{"beatmapset_id > ?"}
	args := []any{search.After}
	if search.Mode >= 0 {
		conditions = append(conditions, "mode = ?")
		args = append(args, search.Mode)
	}
	switch search.Status {
	case "ranked":
		conditions = append(conditions, "ranked = 2")
	case "approved":
		conditions = append(conditions, "ranked = 3")
	case "qualified":
		conditions = append(conditions, "ranked = 4")
	case "loved":
		conditions = append(conditions, "ranked = 5")
	case "pending", "wip":
		conditions = append(conditions, "ranked = 1")
	case "graveyard":
		conditions = append(conditions, "ranked <= 0")
	case "any":
	default:
		conditions = append(conditions, "ranked IN (2,3,4,5)")
	}
	if search.Query != "" {
		conditions = append(conditions, "MATCH(creator, artist, title, version) AGAINST (? IN NATURAL LANGUAGE MODE)")
		args = append(args, search.Query)
	}
	countWhere := "1=1"
	if len(conditions) > 1 {
		countWhere = strings.Join(conditions[1:], " AND ")
	}
	var total int64
	if err := s.DB.GetContext(ctx, &total, "SELECT COUNT(DISTINCT beatmapset_id) FROM beatmaps WHERE "+countWhere, args[1:]...); err != nil {
		return SearchResult{}, err
	}
	args = append(args, search.Limit+1)
	// Keyset pagination avoids increasingly expensive offsets across the existing million-map catalogue.
	query := "SELECT beatmapset_id FROM beatmaps WHERE " + strings.Join(conditions, " AND ") + " GROUP BY beatmapset_id ORDER BY beatmapset_id LIMIT ?"
	ids := []int64{}
	if err := s.DB.SelectContext(ctx, &ids, query, args...); err != nil {
		return SearchResult{}, err
	}
	result := SearchResult{Sets: []Beatmapset{}, Total: total}
	if len(ids) > search.Limit {
		ids = ids[:search.Limit]
		cursor := base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(ids[len(ids)-1], 10)))
		result.CursorString = &cursor
		result.Cursor = map[string]int64{"after": ids[len(ids)-1]}
	}
	for _, id := range ids {
		set, err := s.Beatmapset(ctx, id)
		if err != nil {
			return SearchResult{}, err
		}
		result.Sets = append(result.Sets, set)
	}
	return result, nil
}

func (s *RippleRepository) Friends(ctx context.Context, userID int64) ([]Relation, error) {
	var rows []struct {
		ID     int64 `db:"user2"`
		Mutual bool  `db:"mutual"`
	}
	err := s.DB.SelectContext(ctx, &rows, `SELECT r.user2, EXISTS(SELECT 1 FROM users_relationships back WHERE back.user1=r.user2 AND back.user2=r.user1) AS mutual FROM users_relationships r JOIN users u ON u.id=r.user2 WHERE r.user1=? AND u.privileges & 3 = 3 ORDER BY r.user2 LIMIT 1000`, userID)
	if err != nil {
		return nil, err
	}
	result := []Relation{}
	for _, row := range rows {
		result = append(result, Relation{TargetID: row.ID, Type: "friend", Mutual: row.Mutual})
	}
	return result, nil
}

func (s *RippleRepository) Favourites(ctx context.Context, id int64) ([]int64, error) {
	result := []int64{}
	err := s.DB.SelectContext(ctx, &result, "SELECT DISTINCT beatmapset_id FROM favourite_beatmaps WHERE userid = ? ORDER BY beatmapset_id LIMIT 10000", id)
	return result, err
}

func (s *RippleRepository) Channels(ctx context.Context) ([]Channel, error) {
	result := []Channel{}
	err := s.DB.SelectContext(ctx, &result, "SELECT id, name, description, public_write FROM bancho_channels WHERE public_read = 1 ORDER BY id")
	for i := range result {
		result[i].Type = "PUBLIC"
		result[i].Users = []int64{}
		result[i].MessageLengthLimit = 500
	}
	return result, err
}
