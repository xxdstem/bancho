package lazer

import (
	"database/sql"
	"errors"
	"math"
	"strings"
	"time"
)

const legacyUnrankedMods uint32 = 1<<7 | 1<<11 | 1<<13 | 1<<22

var legacyModBits = []struct {
	Acronym string
	Bit     uint32
}{
	{"NF", 1}, {"EZ", 1 << 1}, {"TD", 1 << 2}, {"HD", 1 << 3}, {"HR", 1 << 4}, {"SD", 1 << 5},
	{"DT", 1 << 6}, {"HT", 1 << 8}, {"NC", 1 << 9}, {"FL", 1 << 10}, {"SO", 1 << 12}, {"PF", 1 << 14},
	{"4K", 1 << 15}, {"5K", 1 << 16}, {"6K", 1 << 17}, {"7K", 1 << 18}, {"8K", 1 << 19},
	{"FI", 1 << 20}, {"RD", 1 << 21}, {"9K", 1 << 24}, {"DS", 1 << 25}, {"1K", 1 << 26},
	{"3K", 1 << 27}, {"2K", 1 << 28}, {"MR", 1 << 30},
}

func legacyMods(mask uint32) []Mod {
	result := []Mod{{Acronym: "CL"}}
	for _, mod := range legacyModBits {
		if mask&mod.Bit == 0 {
			continue
		}
		if mod.Acronym == "DT" && mask&(1<<9) != 0 {
			continue
		}
		if mod.Acronym == "SD" && mask&(1<<14) != 0 {
			continue
		}
		result = append(result, Mod{Acronym: mod.Acronym})
	}
	return result
}

func parseLegacyMods(acronyms []string) (*uint32, error) {
	if len(acronyms) == 0 {
		return nil, nil
	}
	if len(acronyms) > 32 {
		return nil, errors.New("Too many mods.")
	}
	var mask uint32
	noMod := false
	for _, acronym := range acronyms {
		acronym = strings.ToUpper(strings.TrimSpace(acronym))
		if acronym == "NM" {
			noMod = true
			continue
		}
		if acronym == "CL" {
			continue
		}
		found := false
		for _, mod := range legacyModBits {
			if mod.Acronym == acronym {
				mask |= mod.Bit
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("This mod is not supported by the stable leaderboard.")
		}
	}
	if noMod && mask != 0 {
		return nil, errors.New("NM cannot be combined with other mods.")
	}
	if mask&(1<<9) != 0 {
		mask |= 1 << 6
	}
	if mask&(1<<14) != 0 {
		mask |= 1 << 5
	}
	return &mask, nil
}

type legacyScoreRow struct {
	ID         int64           `db:"id"`
	UserID     int64           `db:"userid"`
	Checksum   string          `db:"beatmap_md5"`
	PP         sql.NullFloat64 `db:"pp"`
	Total      int64           `db:"score"`
	MaxCombo   int             `db:"max_combo"`
	Mods       uint32          `db:"mods"`
	Rank       string          `db:"rank"`
	Count300   int             `db:"count_300"`
	Count100   int             `db:"count_100"`
	Count50    int             `db:"count_50"`
	CountKatu  int             `db:"count_katu"`
	CountGeki  int             `db:"count_geki"`
	CountMiss  int             `db:"count_miss"`
	Time       int64           `db:"time"`
	Mode       int             `db:"play_mode"`
	Accuracy   sql.NullFloat64 `db:"accuracy"`
	Username   string          `db:"score_username"`
	Country    string          `db:"score_country"`
	Registered int64           `db:"score_registered"`
	LastVisit  int64           `db:"score_last_visit"`
	Privileges int64           `db:"score_privileges"`
}

const legacyScoreColumns = `s.id,s.userid,s.beatmap_md5,s.pp,s.score,s.max_combo,s.mods,s.rank,
s.300_count AS count_300,s.100_count AS count_100,s.50_count AS count_50,
s.katus_count AS count_katu,s.gekis_count AS count_geki,s.misses_count AS count_miss,
s.time,s.play_mode,s.accuracy,u.username AS score_username,COALESCE(us.country,'XX') AS score_country,
u.register_datetime AS score_registered,u.latest_activity AS score_last_visit,u.privileges AS score_privileges`

func (row legacyScoreRow) score(beatmap Beatmap) Score {
	statistics := map[string]int{}
	maximum := map[string]int{}
	switch row.Mode {
	case 1:
		statistics = map[string]int{"great": row.Count300, "ok": row.Count100, "miss": row.CountMiss}
		maximum["great"] = row.Count300 + row.Count100 + row.CountMiss
	case 2:
		statistics = map[string]int{"great": row.Count300, "large_tick_hit": row.Count100, "small_tick_hit": row.Count50, "small_tick_miss": row.CountKatu, "miss": row.CountMiss}
		maximum = map[string]int{"great": row.Count300 + row.CountMiss, "large_tick_hit": row.Count100, "small_tick_hit": row.Count50 + row.CountKatu}
	case 3:
		statistics = map[string]int{"perfect": row.CountGeki, "great": row.Count300, "good": row.CountKatu, "ok": row.Count100, "meh": row.Count50, "miss": row.CountMiss}
		maximum["perfect"] = row.CountGeki + row.Count300 + row.CountKatu + row.Count100 + row.Count50 + row.CountMiss
	default:
		statistics = map[string]int{"great": row.Count300, "ok": row.Count100, "meh": row.Count50, "miss": row.CountMiss}
		maximum["great"] = row.Count300 + row.Count100 + row.Count50 + row.CountMiss
	}
	if row.Mode == 0 || row.Mode == 3 {
		comboFromStatistics := maximum["great"] + maximum["perfect"]
		if beatmap.MaxCombo > int64(comboFromStatistics) {
			maximum["legacy_combo_increase"] = int(beatmap.MaxCombo) - comboFromStatistics
		}
	}
	accuracy := row.accuracy()
	rank := strings.ToUpper(row.Rank)
	if rank == "SS" {
		rank = "X"
	}
	if rank == "SSH" {
		rank = "XH"
	}
	switch rank {
	case "X", "XH", "S", "SH", "A", "B", "C", "D":
	default:
		rank = "D"
	}
	var pp *float64
	if row.PP.Valid {
		value := row.PP.Float64
		pp = &value
	}
	legacyID, total := row.ID, row.Total
	var user *User
	if row.Username != "" {
		country := strings.ToUpper(row.Country)
		if len(country) != 2 {
			country = "XX"
		}
		user = &User{summary: true, ID: row.UserID, Username: row.Username, CountryCode: country, Country: map[string]string{"code": country, "name": country},
			JoinDate: time.Unix(row.Registered, 0).UTC(), IsActive: row.Privileges&3 == 3, IsSupporter: row.Privileges&4 != 0,
			Playmode: modeNames[row.Mode], StatisticsRulesets: map[string]Statistics{}, Groups: []any{}, Badges: []any{}, PreviousUsernames: []string{}, ProfileOrder: []string{}}
		if row.LastVisit > 0 {
			visit := time.Unix(row.LastVisit, 0).UTC()
			user.LastVisit = &visit
		}
	}
	return Score{ID: row.ID, UserID: row.UserID, BeatmapID: beatmap.ID, RulesetID: row.Mode, Passed: true,
		TotalScore: legacyClientTotal(row.Total, row.Mode, maximum), ClassicTotalScore: &total, Accuracy: accuracy, MaxCombo: row.MaxCombo, Rank: rank, EndedAt: time.Unix(row.Time, 0).UTC(),
		Mods: legacyMods(row.Mods), Statistics: statistics, MaximumStatistics: maximum, Pauses: []int{}, LegacyScoreID: &legacyID, LegacyTotalScore: &total,
		PP: pp, Ranked: true, Preserve: true, Processed: true, HasReplay: false, Beatmap: &beatmap, User: user}
}

func (row legacyScoreRow) accuracy() float64 {
	if row.Accuracy.Valid {
		return math.Max(0, math.Min(1, row.Accuracy.Float64/100))
	}
	numerator, denominator := 0, 0
	switch row.Mode {
	case 1:
		numerator = row.Count300*2 + row.Count100
		denominator = 2 * (row.Count300 + row.Count100 + row.CountMiss)
	case 2:
		numerator = row.Count300 + row.Count100 + row.Count50
		denominator = numerator + row.CountMiss + row.CountKatu
	case 3:
		numerator = 300*(row.CountGeki+row.Count300) + 200*row.CountKatu + 100*row.Count100 + 50*row.Count50
		denominator = 300 * (row.CountGeki + row.Count300 + row.CountKatu + row.Count100 + row.Count50 + row.CountMiss)
	default:
		numerator = 300*row.Count300 + 100*row.Count100 + 50*row.Count50
		denominator = 300 * (row.Count300 + row.Count100 + row.Count50 + row.CountMiss)
	}
	if denominator == 0 {
		return 0
	}
	return float64(numerator) / float64(denominator)
}
