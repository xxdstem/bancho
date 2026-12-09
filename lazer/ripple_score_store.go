package lazer

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/go-sql-driver/mysql"
	"github.com/jmoiron/sqlx"
)

const createLazerScoresTable = `CREATE TABLE IF NOT EXISTS bancho_lazer_scores (
    id BIGINT PRIMARY KEY,
    user_id BIGINT NOT NULL,
    beatmap_id BIGINT NOT NULL,
    ruleset_id TINYINT UNSIGNED NOT NULL,
    beatmap_checksum CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    legacy_mods INT UNSIGNED NOT NULL,
    classic_total_score BIGINT NOT NULL,
    passed BOOLEAN NOT NULL,
    ranked BOOLEAN NOT NULL,
    ended_at DATETIME(6) NOT NULL,
    submission_digest CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    score_json LONGTEXT NOT NULL CHECK (JSON_VALID(score_json)),
    INDEX recent_scores (user_id, ruleset_id, id),
    INDEX map_bests (beatmap_id, beatmap_checksum, ruleset_id, ranked, passed, user_id, classic_total_score)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

const latestLazerScoreID = "SELECT COALESCE(MAX(id), 0) FROM bancho_lazer_scores"

type rippleScoreStore struct{ db *sqlx.DB }

func (s *State) enableRippleScores(ctx context.Context, db *sqlx.DB) error {
	var lastID int64
	if err := db.GetContext(ctx, &lastID, latestLazerScoreID); err != nil {
		var dbErr *mysql.MySQLError
		if !errors.As(err, &dbErr) || dbErr.Number != 1146 {
			return err
		}
		if _, err := db.ExecContext(ctx, createLazerScoresTable); err != nil {
			return err
		}
	}

	migrated := make([]string, 0, len(s.data.Scores))
	if len(s.data.Scores) > 0 {
		tx, err := db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for key, score := range s.data.Scores {
			if score.ClassicTotalScore == nil || score.UserID == TestUserID {
				continue
			}
			if _, err := classicModMask(score.Mods); err != nil {
				continue
			}
			if score.ID <= lazerIDBase || key != idKey(score.ID) {
				return fmt.Errorf("invalid local lazer score ID %d", score.ID)
			}
			if err := migrateRippleScore(ctx, tx, score, s.data.SubmissionDigests[key]); err != nil {
				return fmt.Errorf("migrate lazer score %d: %w", score.ID, err)
			}
			migrated = append(migrated, key)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if err := db.GetContext(ctx, &lastID, latestLazerScoreID); err != nil {
		return err
	}
	if len(migrated) > 0 || lastID > s.data.NextID {
		if err := s.update(func(data *stateData) error {
			for _, key := range migrated {
				delete(data.Scores, key)
				delete(data.SubmissionDigests, key)
			}
			if lastID > data.NextID {
				data.NextID = lastID
			}
			return nil
		}); err != nil {
			return err
		}
	}
	s.scoreDB = &rippleScoreStore{db: db}
	log.Printf("lazer: score storage=ripple table=bancho_lazer_scores migrated=%d", len(migrated))
	return nil
}

func migrateRippleScore(ctx context.Context, tx *sqlx.Tx, score storedScore, digest string) error {
	err := insertRippleScore(ctx, tx, score, digest)
	if !errors.Is(err, errConflict) {
		return err
	}
	// An interrupted migration can leave the same score in both stores.
	// Verify it before removing the file copy and abort on a real ID collision.
	existing, existingDigest, err := loadRippleScore(ctx, tx, score.ID)
	if err != nil {
		return err
	}
	oldJSON, err := json.Marshal(score)
	if err != nil {
		return err
	}
	newJSON, err := json.Marshal(existing)
	if err != nil {
		return err
	}
	if existingDigest != digest || !bytes.Equal(oldJSON, newJSON) {
		return errors.New("score ID belongs to a different stored result")
	}
	return nil
}

func insertRippleScore(ctx context.Context, db sqlx.ExecerContext, score storedScore, digest string) error {
	if score.ClassicTotalScore == nil {
		return errors.New("cannot store score without Classic points")
	}
	payload, err := json.Marshal(score)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO bancho_lazer_scores (id, user_id, beatmap_id, ruleset_id, beatmap_checksum,
        legacy_mods, classic_total_score, passed, ranked, ended_at, submission_digest, score_json)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, score.ID, score.UserID, score.BeatmapID, score.RulesetID, score.Checksum,
		score.ModMask, *score.ClassicTotalScore, score.Passed, score.Ranked, score.EndedAt.UTC().Format("2006-01-02 15:04:05.000000"), digest, payload)
	var dbErr *mysql.MySQLError
	if errors.As(err, &dbErr) && dbErr.Number == 1062 {
		return errConflict
	}
	return err
}

func loadRippleScore(ctx context.Context, db sqlx.QueryerContext, id int64) (storedScore, string, error) {
	var payload []byte
	var digest string
	var score storedScore
	if err := db.QueryRowxContext(ctx, "SELECT score_json, submission_digest FROM bancho_lazer_scores WHERE id = ?", id).Scan(&payload, &digest); err != nil {
		return score, "", err
	}
	if err := json.Unmarshal(payload, &score); err != nil {
		return score, "", err
	}
	return score, digest, nil
}

func (s *rippleScoreStore) recent(ctx context.Context, userID int64, mode int, includeFails bool, limit, offset int) ([]Score, error) {
	return s.readScores(ctx, `SELECT score_json FROM bancho_lazer_scores WHERE user_id = ? AND ruleset_id = ? AND (passed = 1 OR ?)
        ORDER BY id DESC LIMIT ? OFFSET ?`, userID, mode, includeFails, limit, offset)
}

func (s *rippleScoreStore) classicBests(ctx context.Context, beatmap Beatmap, mode int, mods *uint32) (map[int64]Score, error) {
	where := "s.beatmap_id = ? AND s.beatmap_checksum = ? AND s.ruleset_id = ? AND s.ranked = 1 AND s.passed = 1"
	args := []any{beatmap.ID, beatmap.Checksum, mode}
	better := `SELECT 1 FROM bancho_lazer_scores b
        WHERE b.beatmap_id = s.beatmap_id AND b.beatmap_checksum = s.beatmap_checksum AND b.ruleset_id = s.ruleset_id
        AND b.user_id = s.user_id AND b.ranked = 1 AND b.passed = 1
        AND (b.classic_total_score > s.classic_total_score OR (b.classic_total_score = s.classic_total_score AND b.id < s.id))`
	if mods != nil {
		where += " AND s.legacy_mods = ?"
		args = append(args, *mods)
		better += " AND b.legacy_mods = s.legacy_mods"
	}
	scores, err := s.readScores(ctx, "SELECT s.score_json FROM bancho_lazer_scores s WHERE "+where+" AND NOT EXISTS ("+better+")", args...)
	if err != nil {
		return nil, err
	}
	best := make(map[int64]Score, len(scores))
	for _, score := range scores {
		best[score.UserID] = score
	}
	return best, nil
}

func (s *rippleScoreStore) readScores(ctx context.Context, query string, args ...any) ([]Score, error) {
	rows, err := s.db.QueryxContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scores := []Score{}
	for rows.Next() {
		var payload []byte
		var score Score
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(payload, &score); err != nil {
			return nil, err
		}
		scores = append(scores, score)
	}
	return scores, rows.Err()
}
