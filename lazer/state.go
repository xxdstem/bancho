package lazer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

var errInvalidToken = errors.New("invalid or expired token")
var errConflict = errors.New("score ticket already used or expired")

const lazerIDBase int64 = 1_000_000_000_000

type Session struct {
	UserID         int64     `json:"user_id"`
	RefreshHash    string    `json:"refresh_hash"`
	AccessExpires  time.Time `json:"access_expires"`
	RefreshExpires time.Time `json:"refresh_expires"`
}

type Ticket struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"user_id"`
	BeatmapID int64     `json:"beatmap_id"`
	RulesetID int       `json:"ruleset_id"`
	Checksum  string    `json:"checksum"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type UserOptions struct {
	PMFriendsOnly bool `json:"pm_friends_only"`
}
type storedScore struct {
	Score
	Checksum string `json:"beatmap_checksum,omitempty"`
	ModMask  uint32 `json:"legacy_mods,omitempty"`
}

type stateData struct {
	Version           int                          `json:"version"`
	NextID            int64                        `json:"next_id"`
	Sessions          map[string]Session           `json:"sessions"`
	Tickets           map[string]Ticket            `json:"tickets"`
	Scores            map[string]storedScore       `json:"scores"`
	SubmissionDigests map[string]string            `json:"submission_digests"`
	Options           map[string]UserOptions       `json:"options"`
	Relations         map[string]map[string]string `json:"relations"`
	Favourites        map[string]map[string]bool   `json:"favourites"`
}

// State owns the local snapshot and uses Ripple for Classic scores when enabled.
type State struct {
	mu      sync.RWMutex
	path    string
	data    stateData
	scoreDB *rippleScoreStore
}

func OpenState(path string) (*State, error) {
	if path == "" {
		return nil, errors.New("lazer state_file is required")
	}
	s := &State{path: path, data: stateData{Version: 1, NextID: lazerIDBase,
		Sessions: map[string]Session{}, Tickets: map[string]Ticket{}, Scores: map[string]storedScore{}, SubmissionDigests: map[string]string{},
		Options: map[string]UserOptions{}, Relations: map[string]map[string]string{}, Favourites: map[string]map[string]bool{}}}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(data, &s.data); err != nil {
			return nil, fmt.Errorf("read lazer state: %w", err)
		}
		if s.data.Version != 1 || s.data.NextID < lazerIDBase || s.data.Sessions == nil || s.data.Tickets == nil || s.data.Scores == nil || s.data.SubmissionDigests == nil || s.data.Options == nil || s.data.Relations == nil || s.data.Favourites == nil {
			return nil, errors.New("invalid lazer state format")
		}
	}
	// Fail during startup if durable storage is unavailable, before acknowledging any writes.
	if err := s.update(func(*stateData) error { return nil }); err != nil {
		return nil, err
	}
	return s, nil
}

// update publishes the new in-memory state only after Sync and replacement succeed.
func (s *State) update(change func(*stateData) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	var next stateData
	if err := json.Unmarshal(previous, &next); err != nil {
		return err
	}
	if err := change(&next); err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".lazer-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0600); err != nil {
		file.Close()
		return err
	}
	if err := json.NewEncoder(file).Encode(next); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), s.path); err != nil {
		return err
	}
	s.data = next
	return nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func newToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

type TokenResponse struct {
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

func (s *State) issue(userID int64, refresh string, now time.Time) (TokenResponse, error) {
	access, err := newToken()
	if err != nil {
		return TokenResponse{}, err
	}
	newRefresh, err := newToken()
	if err != nil {
		return TokenResponse{}, err
	}
	err = s.update(func(data *stateData) error {
		if refresh != "" {
			found := false
			for key, session := range data.Sessions {
				if session.RefreshHash == tokenHash(refresh) && now.Before(session.RefreshExpires) && session.UserID == userID {
					delete(data.Sessions, key)
					found = true
					break
				}
			}
			if !found {
				return errInvalidToken
			}
		}
		count := 0
		oldestKey := ""
		var oldest time.Time
		for key, session := range data.Sessions {
			if !now.Before(session.RefreshExpires) {
				delete(data.Sessions, key)
				continue
			}
			if session.UserID == userID {
				count++
				if oldestKey == "" || session.AccessExpires.Before(oldest) {
					oldestKey, oldest = key, session.AccessExpires
				}
			}
		}
		if count >= 16 {
			delete(data.Sessions, oldestKey)
		}
		data.Sessions[tokenHash(access)] = Session{UserID: userID, RefreshHash: tokenHash(newRefresh), AccessExpires: now.Add(time.Hour), RefreshExpires: now.Add(30 * 24 * time.Hour)}
		return nil
	})
	return TokenResponse{TokenType: "Bearer", ExpiresIn: 3600, AccessToken: access, RefreshToken: newRefresh}, err
}

func (s *State) authenticate(token string, now time.Time) (Session, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	session, ok := s.data.Sessions[tokenHash(token)]
	return session, ok && now.Before(session.AccessExpires)
}

func (s *State) refreshUser(token string, now time.Time) (int64, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, session := range s.data.Sessions {
		if session.RefreshHash == tokenHash(token) && now.Before(session.RefreshExpires) {
			return session.UserID, true
		}
	}
	return 0, false
}

func (s *State) revoke(token string) error {
	return s.update(func(data *stateData) error { delete(data.Sessions, tokenHash(token)); return nil })
}

func idKey(id int64) string { return strconv.FormatInt(id, 10) }

func (s *State) createTicket(userID int64, beatmap Beatmap, mode int, now time.Time) (Ticket, error) {
	var result Ticket
	err := s.update(func(data *stateData) error {
		count := 0
		for key, ticket := range data.Tickets {
			if !now.Before(ticket.ExpiresAt) {
				delete(data.Tickets, key)
			} else if ticket.UserID == userID {
				count++
			}
		}
		if count >= 128 {
			return errors.New("too many pending plays")
		}
		data.NextID++
		result = Ticket{ID: data.NextID, UserID: userID, BeatmapID: beatmap.ID, RulesetID: mode, Checksum: beatmap.Checksum, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}
		data.Tickets[idKey(result.ID)] = result
		return nil
	})
	return result, err
}

func (s *State) ticket(id int64) (Ticket, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ticket, ok := s.data.Tickets[idKey(id)]
	return ticket, ok
}

func (s *State) submit(ctx context.Context, ticket Ticket, score Score, modMask uint32, digest string, now time.Time) error {
	key := idKey(ticket.ID)
	entry := storedScore{Score: score, Checksum: ticket.Checksum, ModMask: modMask}
	if s.scoreDB != nil && ticket.UserID != TestUserID {
		current, ok := s.ticket(ticket.ID)
		if !ok || current != ticket || !now.Before(current.ExpiresAt) {
			return errConflict
		}
		if err := insertRippleScore(ctx, s.scoreDB.db, entry, digest); err != nil {
			return err
		}
		// The committed row consumes the token. If snapshot cleanup fails, the
		// DB row still handles retries and the local ticket expires as usual.
		if err := s.update(func(data *stateData) error {
			delete(data.Tickets, key)
			return nil
		}); err != nil {
			log.Printf("lazer: remove committed score ticket %d: %v", ticket.ID, err)
		}
		return nil
	}
	return s.update(func(data *stateData) error {
		current, ok := data.Tickets[key]
		if !ok || current != ticket || !now.Before(current.ExpiresAt) {
			return errConflict
		}
		if len(data.Scores) >= 100000 {
			return errors.New("local score storage is full")
		}
		delete(data.Tickets, key)
		data.Scores[key] = entry
		data.SubmissionDigests[key] = digest
		return nil
	})
}

func (s *State) score(ctx context.Context, id int64) (storedScore, string, error) {
	key := idKey(id)
	s.mu.RLock()
	score, ok := s.data.Scores[key]
	digest := s.data.SubmissionDigests[key]
	s.mu.RUnlock()
	if ok {
		return score, digest, nil
	}
	if s.scoreDB != nil && id > lazerIDBase {
		return loadRippleScore(ctx, s.scoreDB.db, id)
	}
	return storedScore{}, "", ErrNotFound
}

func (s *State) recentScores(ctx context.Context, userID int64, mode int, includeFails bool, limit, offset int) ([]Score, error) {
	scores := []Score{}
	s.mu.RLock()
	for _, score := range s.data.Scores {
		if score.UserID == userID && score.RulesetID == mode && (score.Passed || includeFails) {
			scores = append(scores, score.Score)
		}
	}
	s.mu.RUnlock()
	if s.scoreDB != nil && userID != TestUserID {
		if len(scores) == 0 {
			return s.scoreDB.recent(ctx, userID, mode, includeFails, limit, offset)
		}
		persisted, err := s.scoreDB.recent(ctx, userID, mode, includeFails, limit+offset, 0)
		if err != nil {
			return nil, err
		}
		scores = append(scores, persisted...)
	}
	sort.Slice(scores, func(i, j int) bool { return scores[i].ID > scores[j].ID })
	return pageScores(scores, limit, offset), nil
}

func (s *State) classicBests(ctx context.Context, beatmap Beatmap, mode int, mods *uint32) (map[int64]Score, error) {
	best := map[int64]Score{}
	if s.scoreDB != nil {
		var err error
		best, err = s.scoreDB.classicBests(ctx, beatmap, mode, mods)
		if err != nil {
			return nil, err
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, entry := range s.data.Scores {
		if !entry.Ranked || !entry.Passed || entry.ClassicTotalScore == nil || entry.Checksum == "" ||
			entry.BeatmapID != beatmap.ID || entry.Checksum != beatmap.Checksum || entry.RulesetID != mode ||
			(mods != nil && entry.ModMask != *mods) {
			continue
		}
		previous, exists := best[entry.UserID]
		if !exists || aheadOnLeaderboard(*entry.ClassicTotalScore, entry.ID, *previous.ClassicTotalScore, previous.ID) {
			best[entry.UserID] = entry.Score
		}
	}
	return best, nil
}

func (s *State) options(id int64) UserOptions {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Options[idKey(id)]
}

func (s *State) relationOverrides(id int64) map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := map[string]string{}
	for target, relation := range s.data.Relations[idKey(id)] {
		result[target] = relation
	}
	return result
}

func (s *State) favouriteOverrides(id int64) map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := map[string]bool{}
	for target, favourite := range s.data.Favourites[idKey(id)] {
		result[target] = favourite
	}
	return result
}
