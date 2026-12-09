package lazer

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/gomodule/redigo/redis"
)

func newRankRedisPool(address string) *redis.Pool {
	return &redis.Pool{
		MaxIdle: 4, MaxActive: 16, Wait: true, IdleTimeout: 2 * time.Minute,
		DialContext: func(ctx context.Context) (redis.Conn, error) {
			return redis.DialContext(ctx, "tcp", address, redis.DialConnectTimeout(time.Second),
				redis.DialReadTimeout(time.Second), redis.DialWriteTimeout(time.Second))
		},
	}
}

func (s *RippleRepository) AddUserRanks(ctx context.Context, u *User, mode int) error {
	if !u.IsActive {
		return nil
	}
	if s.rankRedis != nil {
		global, country, err := s.redisUserRanks(ctx, u, mode)
		if err != nil {
			// Serve the profile even when the Redis tunnel is unavailable.
			log.Printf("lazer: could not read Ripple leaderboard positions from Redis: %v", err)
		}
		u.Statistics.GlobalRank, u.Statistics.CountryRank = global, country
	} else if u.Statistics.PP > 0 {
		// Keep the SQL estimate for installations without a Redis address.
		var global, country int64
		query := `SELECT COUNT(*) + 1, COALESCE(SUM(us.country = ?), 0) + 1
            FROM users_stats us JOIN users a ON a.id = us.id
            WHERE a.privileges & 3 = 3 AND us.pp_` + rippleModes[mode] + ` > ?`
		if err := s.DB.QueryRowxContext(ctx, query, u.CountryCode, u.Statistics.PP).Scan(&global, &country); err != nil {
			return err
		}
		u.Statistics.GlobalRank = &global
		if u.CountryCode != "XX" {
			u.Statistics.CountryRank = &country
		}
	}
	u.StatisticsRulesets[modeNames[mode]] = u.Statistics
	return nil
}

func (s *RippleRepository) redisUserRanks(ctx context.Context, u *User, mode int) (*int64, *int64, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := s.rankRedis.GetContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()
	key := "ripple:leaderboard:" + rippleModes[mode]
	if err := conn.Send("ZREVRANK", key, u.ID); err != nil {
		return nil, nil, err
	}
	hasCountry := u.CountryCode != "XX"
	if hasCountry {
		if err := conn.Send("ZREVRANK", key+":"+strings.ToLower(u.CountryCode), u.ID); err != nil {
			return nil, nil, err
		}
	}
	if err := conn.Flush(); err != nil {
		return nil, nil, err
	}
	global, err := receiveRedisRank(ctx, conn)
	if err != nil || !hasCountry {
		return global, nil, err
	}
	country, err := receiveRedisRank(ctx, conn)
	return global, country, err
}

func receiveRedisRank(ctx context.Context, conn redis.Conn) (*int64, error) {
	rank, err := redis.Int64(redis.ReceiveContext(conn, ctx))
	if errors.Is(err, redis.ErrNil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Redis uses zero-based indexes and the API displays the first place as 1.
	rank++
	return &rank, nil
}
