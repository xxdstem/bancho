package lazer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/gomodule/redigo/redis"
)

func TestRippleRedisRanks(t *testing.T) {
	for _, test := range []struct {
		name        string
		mode        int
		key         string
		country     string
		countryKey  string
		response    string
		globalRank  int64
		countryRank int64
	}{
		{"first place", 0, "ripple:leaderboard:std", "RU", "ripple:leaderboard:std:ru", ":0\r\n:4\r\n", 1, 5},
		{"missing country entry", 1, "ripple:leaderboard:taiko", "BY", "ripple:leaderboard:taiko:by", ":154\r\n$-1\r\n", 155, 0},
		{"missing global entry", 2, "ripple:leaderboard:ctb", "RU", "ripple:leaderboard:ctb:ru", "$-1\r\n:15\r\n", 0, 16},
		{"unknown country", 3, "ripple:leaderboard:mania", "XX", "", ":24\r\n", 25, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			formatCommand := func(key string) string {
				return fmt.Sprintf("*3\r\n$8\r\nZREVRANK\r\n$%d\r\n%s\r\n$4\r\n1000\r\n", len(key), key)
			}
			expected := formatCommand(test.key)
			if test.countryKey != "" {
				expected += formatCommand(test.countryKey)
			}
			client, redisServer := net.Pipe()
			defer client.Close()
			defer redisServer.Close()
			redisServer.SetDeadline(time.Now().Add(time.Second))
			received := make(chan string, 1)
			go func() {
				commands := make([]byte, len(expected))
				_, _ = io.ReadFull(redisServer, commands)
				received <- string(commands)
				_, _ = io.WriteString(redisServer, test.response)
			}()

			pool := &redis.Pool{Dial: func() (redis.Conn, error) {
				return redis.NewConn(client, time.Second, time.Second), nil
			}}
			defer pool.Close()
			ripple := &RippleRepository{rankRedis: pool}
			user := User{ID: 1000, IsActive: true, CountryCode: test.country, StatisticsRulesets: map[string]Statistics{}}
			if err := ripple.AddUserRanks(context.Background(), &user, test.mode); err != nil {
				t.Fatal(err)
			}
			if commands := <-received; commands != expected {
				t.Fatalf("Redis commands %q, want %q", commands, expected)
			}
			for _, stats := range []Statistics{user.Statistics, user.StatisticsRulesets[modeNames[test.mode]]} {
				check := func(rank *int64, want int64) {
					t.Helper()
					if want == 0 && rank != nil || want != 0 && (rank == nil || *rank != want) {
						t.Fatalf("rank %v, want %d (0 means absent)", rank, want)
					}
				}
				check(stats.GlobalRank, test.globalRank)
				check(stats.CountryRank, test.countryRank)
			}
		})
	}
}

func TestRippleRedisUnavailableLeavesRanksAbsent(t *testing.T) {
	pool := &redis.Pool{Dial: func() (redis.Conn, error) { return nil, errors.New("test tunnel down") }}
	defer pool.Close()
	ripple := &RippleRepository{rankRedis: pool}
	user := User{ID: 1000, IsActive: true, CountryCode: "RU", Statistics: Statistics{PP: 8500}, StatisticsRulesets: map[string]Statistics{}}
	if err := ripple.AddUserRanks(context.Background(), &user, 0); err != nil {
		t.Fatal(err)
	}
	if user.Statistics.GlobalRank != nil || user.Statistics.CountryRank != nil || user.Statistics.PP != 8500 {
		t.Fatal("an unavailable Redis source should leave PP available and ranks absent")
	}
}
