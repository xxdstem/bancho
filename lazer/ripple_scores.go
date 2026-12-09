package lazer

import (
	"context"
	"errors"
	"sort"
	"strings"
)

func legacyModCondition(alias string, mask *uint32) (string, []any) {
	if mask == nil {
		return "", nil
	}
	masks := []uint32{*mask}
	if *mask&(1<<9) != 0 {
		masks = append(masks, *mask&^(1<<6))
	}
	if *mask&(1<<14) != 0 {
		for _, value := range append([]uint32{}, masks...) {
			masks = append(masks, value&^(1<<5))
		}
	}
	placeholders := make([]string, len(masks))
	args := make([]any, len(masks))
	for index, value := range masks {
		placeholders[index] = "?"
		args[index] = value
	}
	return alias + ".mods IN (" + strings.Join(placeholders, ",") + ")", args
}

func legacyBoardWhere(beatmap Beatmap, query LeaderboardQuery) (string, []any) {
	conditions := []string{"s.beatmap_md5 = ?", "s.play_mode = ?", "s.completed = 3", "s.special = 0", "u.privileges & 3 = 3", "s.mods & ? = 0"}
	args := []any{beatmap.Checksum, query.Mode, legacyUnrankedMods}
	if mods, values := legacyModCondition("s", query.Mods); mods != "" {
		conditions = append(conditions, mods)
		args = append(args, values...)
	}
	switch query.Scope {
	case "country":
		conditions = append(conditions, "UPPER(COALESCE(us.country,'')) = ?")
		args = append(args, strings.ToUpper(query.Country))
	case "friend", "friends":
		if len(query.Friends) == 0 {
			conditions = append(conditions, "1=0")
		} else {
			placeholders := make([]string, len(query.Friends))
			for index, id := range query.Friends {
				placeholders[index] = "?"
				args = append(args, id)
			}
			conditions = append(conditions, "s.userid IN ("+strings.Join(placeholders, ",")+")")
		}
	}
	// Keep one canonical best per player, including databases with duplicate
	// completed=3 records. Apply the same mod filter to the competing record.
	better := `SELECT 1 FROM scores higher WHERE higher.beatmap_md5=s.beatmap_md5
AND higher.play_mode=s.play_mode AND higher.userid=s.userid AND higher.completed=3 AND higher.special=0
AND higher.mods & ? = 0 AND (higher.score>s.score OR (higher.score=s.score AND higher.id<s.id))`
	args = append(args, legacyUnrankedMods)
	if mods, values := legacyModCondition("higher", query.Mods); mods != "" {
		better += " AND " + mods
		args = append(args, values...)
	}
	conditions = append(conditions, "NOT EXISTS ("+better+")")
	return strings.Join(conditions, " AND "), args
}

const legacyBoardTables = "scores s JOIN users u ON u.id=s.userid LEFT JOIN users_stats us ON us.id=s.userid"

func (s *RippleRepository) Leaderboard(ctx context.Context, beatmap Beatmap, query LeaderboardQuery) (Leaderboard, error) {
	if query.Mode < 0 || query.Mode > 3 || query.Limit < 1 || query.Limit > 100 || query.Offset < 0 || query.Offset > 100000 {
		return Leaderboard{}, errors.New("invalid leaderboard query")
	}
	switch query.Scope {
	case "", "global", "country", "friend", "friends":
	default:
		return Leaderboard{}, errors.New("unsupported leaderboard scope")
	}
	where, args := legacyBoardWhere(beatmap, query)
	from := " FROM " + legacyBoardTables + " WHERE " + where
	if len(query.localScores) > 0 {
		return s.mixedLeaderboard(ctx, beatmap, query, from, args)
	}
	result := Leaderboard{Scores: []Score{}}
	if err := s.DB.GetContext(ctx, &result.ScoreCount, "SELECT COUNT(*)"+from, args...); err != nil {
		return result, err
	}
	if result.ScoreCount == 0 {
		return result, nil
	}
	pageArgs := append(append([]any{}, args...), query.Limit, query.Offset)
	rows := []legacyScoreRow{}
	if err := s.DB.SelectContext(ctx, &rows, "SELECT "+legacyScoreColumns+from+" ORDER BY s.score DESC,s.id ASC LIMIT ? OFFSET ?", pageArgs...); err != nil {
		return result, err
	}
	for index, row := range rows {
		score := row.score(beatmap)
		result.Scores = append(result.Scores, score)
		if row.UserID == query.UserID {
			result.UserScore = &ScoreWithPosition{Position: int64(query.Offset + index + 1), Score: score}
		}
	}
	if result.UserScore == nil && query.UserID > 0 {
		var row legacyScoreRow
		ownerArgs := append(append([]any{}, args...), query.UserID)
		err := s.DB.GetContext(ctx, &row, "SELECT "+legacyScoreColumns+from+" AND s.userid=? ORDER BY s.score DESC,s.id ASC LIMIT 1", ownerArgs...)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return result, err
		}
		if err == nil {
			var higher int64
			rankArgs := append(append([]any{}, args...), row.Total, row.Total, row.ID)
			if err := s.DB.GetContext(ctx, &higher, "SELECT COUNT(*)"+from+" AND (s.score>? OR (s.score=? AND s.id<?))", rankArgs...); err != nil {
				return result, err
			}
			result.UserScore = &ScoreWithPosition{Position: higher + 1, Score: row.score(beatmap)}
		}
	}
	return result, nil
}

// Merge both sources before pagination so each player has one best and their
// position accounts for every score in the requested scope.
func (s *RippleRepository) mixedLeaderboard(ctx context.Context, beatmap Beatmap, query LeaderboardQuery, from string, args []any) (Leaderboard, error) {
	rows, err := s.DB.QueryxContext(ctx, "SELECT "+legacyScoreColumns+from+" ORDER BY s.score DESC,s.id ASC", args...)
	if err != nil {
		return Leaderboard{}, err
	}
	defer rows.Close()

	local := append([]Score(nil), query.localScores...)
	sort.Slice(local, func(i, j int) bool {
		return aheadOnLeaderboard(*local[i].ClassicTotalScore, local[i].ID, *local[j].ClassicTotalScore, local[j].ID)
	})
	result := Leaderboard{Scores: []Score{}}
	seen := map[int64]bool{}
	add := func(userID int64, card func() Score) {
		if seen[userID] {
			return
		}
		seen[userID] = true
		result.ScoreCount++
		position := result.ScoreCount
		inPage := position > int64(query.Offset) && position <= int64(query.Offset+query.Limit)
		if inPage || userID == query.UserID {
			score := card()
			if inPage {
				result.Scores = append(result.Scores, score)
			}
			if userID == query.UserID {
				result.UserScore = &ScoreWithPosition{Position: position, Score: score}
			}
		}
	}
	nextLocal := 0
	addLocal := func() {
		score := local[nextLocal]
		add(score.UserID, func() Score { return score })
		nextLocal++
	}
	for rows.Next() {
		var row legacyScoreRow
		if err := rows.StructScan(&row); err != nil {
			return Leaderboard{}, err
		}
		for nextLocal < len(local) && aheadOnLeaderboard(*local[nextLocal].ClassicTotalScore, local[nextLocal].ID, row.Total, row.ID) {
			addLocal()
		}
		add(row.UserID, func() Score { return row.score(beatmap) })
	}
	if err := rows.Err(); err != nil {
		return Leaderboard{}, err
	}
	for nextLocal < len(local) {
		addLocal()
	}
	return result, nil
}

func (s *RippleRepository) LegacyScore(ctx context.Context, id int64) (Score, error) {
	var row legacyScoreRow
	err := s.DB.GetContext(ctx, &row, "SELECT "+legacyScoreColumns+" FROM "+legacyBoardTables+" WHERE s.id=? AND s.completed=3 AND s.special=0 AND s.play_mode BETWEEN 0 AND 3 AND u.privileges & 3 = 3 AND s.mods & ? = 0", id, legacyUnrankedMods)
	if err != nil {
		return Score{}, err
	}
	beatmap, err := s.Beatmap(ctx, BeatmapLookup{Checksum: row.Checksum})
	if err != nil {
		return Score{}, err
	}
	return row.score(beatmap), nil
}
