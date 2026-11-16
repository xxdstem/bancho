package lazer

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (s *Server) solo(w http.ResponseWriter, r *http.Request, beatmapID int64, parts []string) {
	owner := current(r).Account.ID
	if len(parts) == 4 && parts[3] == "scores" && r.Method == http.MethodPost {
		if !s.allow("play:"+idKey(owner), 60, time.Minute) {
			apiError(w, 429, "Too many score token requests.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		if err := r.ParseMultipartForm(16384); err != nil && !errors.Is(err, http.ErrNotMultipart) {
			apiError(w, 400, "Malformed play request.")
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		mode, ok := parseMode(r.FormValue("ruleset_id"), 0)
		checksum := strings.ToLower(r.FormValue("beatmap_hash"))
		if !ok || len(checksum) != 32 {
			apiError(w, 422, "A valid ruleset_id and beatmap_hash are required.")
			return
		}
		beatmap, err := s.repo.Beatmap(r.Context(), BeatmapLookup{ID: beatmapID, Checksum: checksum})
		if err != nil {
			s.respondError(w, err)
			return
		}
		if beatmap.ModeInt != 0 && beatmap.ModeInt != mode {
			apiError(w, 422, "This beatmap cannot be converted to the requested ruleset.")
			return
		}
		ticket, err := s.state.createTicket(owner, beatmap, mode, s.clock().UTC())
		if err != nil {
			s.respondError(w, err)
			return
		}
		writeJSON(w, 200, map[string]int64{"id": ticket.ID})
		return
	}
	if len(parts) != 5 || parts[3] != "scores" || r.Method != http.MethodPut {
		apiError(w, 404, "Unknown solo score endpoint.")
		return
	}
	id, ok := positiveID(parts[4])
	if !ok {
		apiError(w, 404, "Unknown score token.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	var score Score
	if err := decodeJSON(r, &score); err != nil {
		apiError(w, 400, "Malformed score.")
		return
	}
	if err := validateScore(score); err != nil {
		apiError(w, 422, err.Error())
		return
	}
	encoded, err := json.Marshal(score)
	if err != nil {
		apiError(w, 422, "Invalid score.")
		return
	}
	digest := tokenHash(string(encoded))
	// PUT retries with the identical payload return the original result after a lost response.
	if previous, exists := s.state.score(id); exists {
		if previous.UserID != owner || previous.BeatmapID != beatmapID {
			apiError(w, 404, "Unknown score token.")
			return
		}
		if s.state.submissionDigest(id) != digest {
			apiError(w, 409, "Score token has already been used.")
			return
		}
		s.writeScore(w, r, previous)
		return
	}
	ticket, exists := s.state.ticket(id)
	if !exists || ticket.UserID != owner || ticket.BeatmapID != beatmapID {
		apiError(w, 404, "Unknown score token.")
		return
	}
	if score.RulesetID != ticket.RulesetID || (score.BeatmapID != 0 && score.BeatmapID != beatmapID) || (score.UserID != 0 && score.UserID != owner) {
		apiError(w, 422, "Score does not match its play token.")
		return
	}
	if _, err := s.repo.Beatmap(r.Context(), BeatmapLookup{ID: beatmapID, Checksum: ticket.Checksum}); err != nil {
		s.respondError(w, err)
		return
	}
	now := s.clock().UTC()
	if !now.Before(ticket.ExpiresAt) {
		apiError(w, 409, "Score token has expired.")
		return
	}
	if score.StartedAt != nil && (score.StartedAt.Before(ticket.CreatedAt.Add(-5*time.Minute)) || score.StartedAt.After(now.Add(5*time.Minute))) {
		apiError(w, 422, "Invalid play start time.")
		return
	}
	score.ID, score.UserID, score.BeatmapID = id, owner, beatmapID
	score.EndedAt = now
	if score.StartedAt == nil {
		started := ticket.CreatedAt
		score.StartedAt = &started
	}
	score.PP, score.Ranked, score.HasReplay = nil, false, false
	score.Processed, score.Preserve = true, true
	score.User, score.Beatmap = nil, nil
	if score.Mods == nil {
		score.Mods = []Mod{}
	}
	if score.Pauses == nil {
		score.Pauses = []int{}
	}
	if err := s.state.submit(ticket, score, digest, now); err != nil {
		if errors.Is(err, errConflict) {
			if previous, exists := s.state.score(id); exists && s.state.submissionDigest(id) == digest {
				s.writeScore(w, r, previous)
				return
			}
		}
		s.respondError(w, err)
		return
	}
	s.realtime.scoreProcessed(owner, id)
	s.writeScore(w, r, score)
}

func validateScore(score Score) error {
	if score.RulesetID < 0 || score.RulesetID > 3 || score.TotalScore < 0 || score.TotalScore > 1_000_000_000_000 || score.TotalScoreWithoutMods < 0 || score.TotalScoreWithoutMods > 1_000_000_000_000 || score.MaxCombo < 0 || score.MaxCombo > 10_000_000 {
		return errors.New("Score values are out of range.")
	}
	if math.IsNaN(score.Accuracy) || math.IsInf(score.Accuracy, 0) || score.Accuracy < 0 || score.Accuracy > 1 {
		return errors.New("Accuracy must be between zero and one.")
	}
	if score.LegacyScoreID != nil || score.LegacyTotalScore != nil {
		return errors.New("Legacy scores cannot be submitted through lazer.")
	}
	switch score.Rank {
	case "D", "C", "B", "A", "S", "SH", "X", "XH", "F":
	default:
		return errors.New("Invalid score rank.")
	}
	if score.Statistics == nil || score.MaximumStatistics == nil || len(score.Statistics) > 64 || len(score.MaximumStatistics) > 64 {
		return errors.New("Hit statistics are required.")
	}
	for _, statistics := range []map[string]int{score.Statistics, score.MaximumStatistics} {
		for name, count := range statistics {
			if count < 0 || count > 10_000_000 || len(name) > 64 || strings.ContainsAny(name, " \n\r\t") {
				return errors.New("Invalid hit statistics.")
			}
		}
	}
	if len(score.Mods) > 32 || len(score.Pauses) > 10000 {
		return errors.New("Too many mods or pauses.")
	}
	for _, mod := range score.Mods {
		if len(mod.Acronym) == 0 || len(mod.Acronym) > 16 {
			return errors.New("Invalid mod acronym.")
		}
	}
	return nil
}

func (s *Server) writeScore(w http.ResponseWriter, r *http.Request, score Score) {
	u, err := s.user(r.Context(), score.UserID, score.RulesetID)
	if err != nil {
		s.respondError(w, err)
		return
	}
	score.User = &u
	writeJSON(w, 200, score)
}

func scorePagination(r *http.Request) (int, int, bool) {
	limit, offset := 50, 0
	var err error
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil {
			return 0, 0, false
		}
	}
	if value := r.URL.Query().Get("offset"); value != "" {
		offset, err = strconv.Atoi(value)
		if err != nil {
			return 0, 0, false
		}
	}
	return limit, offset, limit > 0 && limit <= 100 && offset >= 0 && offset <= 100000
}

func (s *Server) hydrateScores(r *http.Request, scores []Score) error {
	users := map[int64]*User{}
	for i := range scores {
		user, ok := users[scores[i].UserID]
		if !ok {
			if scores[i].User != nil {
				user = scores[i].User
				s.decorateUser(user)
			} else {
				u, err := s.user(r.Context(), scores[i].UserID, scores[i].RulesetID)
				if err != nil {
					return err
				}
				user = &u
			}
			users[user.ID] = user
		}
		scores[i].User = user
		if scores[i].Beatmap == nil {
			beatmap, err := s.repo.Beatmap(r.Context(), BeatmapLookup{ID: scores[i].BeatmapID})
			if err != nil {
				return err
			}
			scores[i].Beatmap = &beatmap
		}
	}
	return nil
}

func pageScores(scores []Score, limit, offset int) []Score {
	if offset >= len(scores) {
		return []Score{}
	}
	end := offset + limit
	if end > len(scores) {
		end = len(scores)
	}
	return scores[offset:end]
}

func (s *Server) userScores(w http.ResponseWriter, r *http.Request, userID int64, kind string) {
	mode, ok := parseMode(r.URL.Query().Get("mode"), 0)
	limit, offset, pageOK := scorePagination(r)
	if !ok || !pageOK {
		apiError(w, 422, "Invalid score pagination or ruleset.")
		return
	}
	u, err := s.user(r.Context(), userID, mode)
	if err != nil {
		s.respondError(w, err)
		return
	}
	if !u.IsActive {
		apiError(w, 404, "User not found.")
		return
	}
	if kind != "recent" && kind != "best" && kind != "firsts" && kind != "pinned" {
		apiError(w, 422, "Invalid score listing type.")
		return
	}
	scores := []Score{}
	// Unverified local scores have no PP or competitive rank, so they only belong in recent.
	if kind == "recent" {
		for _, score := range s.state.scores() {
			if score.UserID == userID && score.RulesetID == mode && (score.Passed || r.URL.Query().Get("include_fails") == "1") {
				scores = append(scores, score)
			}
		}
	}
	sort.Slice(scores, func(i, j int) bool { return scores[i].ID > scores[j].ID })
	scores = pageScores(scores, limit, offset)
	if err := s.hydrateScores(r, scores); err != nil {
		s.respondError(w, err)
		return
	}
	writeJSON(w, 200, scores)
}

func (s *Server) beatmapScores(w http.ResponseWriter, r *http.Request, beatmapID int64, parts []string) {
	if r.Method != http.MethodGet {
		methodError(w, "GET")
		return
	}
	personal := len(parts) == 5 && parts[3] == "users"
	if len(parts) != 3 && !personal {
		apiError(w, 501, "This score lookup is not implemented.")
		return
	}
	beatmap, err := s.repo.Beatmap(r.Context(), BeatmapLookup{ID: beatmapID})
	if err != nil {
		s.respondError(w, err)
		return
	}
	mode, ok := parseMode(r.URL.Query().Get("mode"), beatmap.ModeInt)
	limit, offset, pageOK := scorePagination(r)
	if !ok || !pageOK {
		apiError(w, 422, "Invalid leaderboard ruleset or pagination.")
		return
	}
	if beatmap.ModeInt != 0 && beatmap.ModeInt != mode {
		apiError(w, 422, "This beatmap cannot be converted to that ruleset.")
		return
	}
	mods, err := parseLegacyMods(r.URL.Query()["mods[]"])
	if err != nil {
		apiError(w, 422, err.Error())
		return
	}
	owner := current(r).Account.ID
	query := LeaderboardQuery{Mode: mode, UserID: owner, Scope: r.URL.Query().Get("type"), Mods: mods, Limit: limit, Offset: offset}
	if personal {
		target, ok := positiveID(parts[4])
		if !ok {
			apiError(w, 422, "Invalid user ID.")
			return
		}
		query.UserID = target
	}
	switch query.Scope {
	case "", "global":
		query.Scope = "global"
	case "country":
		u, err := s.user(r.Context(), owner, mode)
		if err != nil {
			s.respondError(w, err)
			return
		}
		query.Country = u.CountryCode
	case "friend", "friends":
		friends, err := s.mergedRelations(r, owner, "friend")
		if err != nil {
			s.respondError(w, err)
			return
		}
		query.Friends = []int64{owner}
		for _, friend := range friends {
			query.Friends = append(query.Friends, friend.TargetID)
		}
	default:
		apiError(w, 422, "Unsupported leaderboard scope.")
		return
	}
	board, err := s.repo.Leaderboard(r.Context(), beatmap, query)
	if err != nil {
		s.respondError(w, err)
		return
	}
	if board.Scores == nil {
		board.Scores = []Score{}
	}
	if err := s.hydrateScores(r, board.Scores); err != nil {
		s.respondError(w, err)
		return
	}
	if board.UserScore != nil {
		own := []Score{board.UserScore.Score}
		if err := s.hydrateScores(r, own); err != nil {
			s.respondError(w, err)
			return
		}
		board.UserScore.Score = own[0]
	}
	s.logger.Printf("lazer.leaderboard request_id=%s source=stable beatmap_id=%d mode=%s scope=%q count=%d returned=%d", requestID(r), beatmapID, modeNames[mode], query.Scope, board.ScoreCount, len(board.Scores))
	if personal {
		if board.UserScore == nil {
			apiError(w, 404, "No score for this user.")
			return
		}
		writeJSON(w, 200, board.UserScore)
		return
	}
	writeJSON(w, 200, board)
}

func (s *Server) scoreDetail(w http.ResponseWriter, r *http.Request, parts []string) {
	if r.Method != http.MethodGet {
		methodError(w, "GET")
		return
	}
	if len(parts) != 2 {
		apiError(w, 501, "Replay download is not implemented.")
		return
	}
	id, ok := positiveID(parts[1])
	if !ok {
		apiError(w, 404, "Score not found.")
		return
	}
	score, ok := s.state.score(id)
	if !ok {
		var err error
		score, err = s.repo.LegacyScore(r.Context(), id)
		if err != nil {
			s.respondError(w, err)
			return
		}
	}
	scores := []Score{score}
	if err := s.hydrateScores(r, scores); err != nil {
		s.respondError(w, err)
		return
	}
	writeJSON(w, 200, scores[0])
}
