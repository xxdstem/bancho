package lazer

import (
	"context"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/jmoiron/sqlx"
)

// Opt-in contract check against the existing schema. Every query is read-only.
func TestRippleRepositoryIntegration(t *testing.T) {
	dsn := os.Getenv("BANCHO_TEST_DSN")
	if dsn == "" {
		t.Skip("set BANCHO_TEST_DSN to run read-only MySQL contract checks")
	}
	db, err := sqlx.Connect("mysql", dsn)
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	repo := &RippleRepository{DB: db}
	var userID, beatmapID int64
	if err := db.GetContext(ctx, &userID, "SELECT id FROM users WHERE privileges & 3 = 3 ORDER BY id LIMIT 1"); err != nil {
		t.Fatal(err)
	}
	if err := db.GetContext(ctx, &beatmapID, "SELECT beatmap_id FROM beatmaps WHERE beatmapset_id > 0 AND mode BETWEEN 0 AND 3 ORDER BY beatmap_id LIMIT 1"); err != nil {
		t.Fatal(err)
	}
	account, err := repo.AccountByID(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	lookedUp, err := repo.AccountByName(ctx, account.Username)
	if err != nil || lookedUp.ID != userID {
		t.Fatal("account lookup does not match existing IDs")
	}
	for mode := 0; mode < 4; mode++ {
		user, err := repo.User(ctx, userID, mode)
		if err != nil {
			t.Fatal(err)
		}
		if user.ID != userID || user.Playmode != modeNames[mode] || len(user.StatisticsRulesets) != 4 {
			t.Fatal("legacy user statistics did not map to all rulesets")
		}
	}
	beatmap, err := repo.Beatmap(ctx, BeatmapLookup{ID: beatmapID})
	if err != nil {
		t.Fatal(err)
	}
	byChecksum, err := repo.Beatmap(ctx, BeatmapLookup{Checksum: beatmap.Checksum})
	if err != nil || byChecksum.ID != beatmapID {
		t.Fatal("beatmap ID/checksum identity mismatch")
	}
	set, err := repo.Beatmapset(ctx, beatmap.SetID)
	if err != nil || len(set.Beatmaps) == 0 {
		t.Fatal("beatmap set mapping failed")
	}
	for _, search := range []Search{{Mode: -1, Status: "any", Limit: 3}, {Query: "camellia", Mode: 0, Status: "any", Limit: 3}} {
		result, err := repo.Search(ctx, search)
		if err != nil {
			t.Fatal(err)
		}
		if result.Total < int64(len(result.Sets)) {
			t.Fatal("search total is smaller than result page")
		}
		if len(result.Sets) > 0 {
			search.After = result.Sets[len(result.Sets)-1].ID
			next, err := repo.Search(ctx, search)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range next.Sets {
				if item.ID <= search.After {
					t.Fatal("search cursor repeated a result")
				}
			}
		}
	}
	if _, err := repo.Friends(ctx, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Favourites(ctx, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Channels(ctx); err != nil {
		t.Fatal(err)
	}
	t.Log("Validated existing user IDs, all four stats modes, beatmap IDs/checksums, sets, search pagination, friends, favourites and public channels using SELECT only.")
}
