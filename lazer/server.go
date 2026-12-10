package lazer

import (
	"context"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gomodule/redigo/redis"
	"golang.org/x/crypto/bcrypt"
)

type Config struct {
	Enabled             bool   `json:"enabled"`
	PublicURL           string `json:"public_url"`
	ClientID            string `json:"oauth_client_id"`
	ClientSecret        string `json:"oauth_client_secret"`
	StateFile           string `json:"state_file"`
	BeatmapDirectory    string `json:"beatmap_directory"`
	DownloadBaseURL     string `json:"download_base_url"`
	AssetBaseURL        string `json:"asset_base_url"`
	TestAuthEnabled     bool   `json:"test_auth_enabled"`
	StoreScoresInRipple bool   `json:"store_scores_in_ripple"`
	RankingRedisAddress string `json:"ranking_redis_address"`
}

type Server struct {
	repo      Repository
	state     *State
	config    Config
	clock     func() time.Time
	limitsMu  sync.Mutex
	limits    map[string]rateWindow
	chat      *chatService
	realtime  *realtimeService
	logger    *log.Logger
	avatars   *avatarService
	rankRedis *redis.Pool
	repo     Repository
	state    *State
	config   Config
	clock    func() time.Time
	limitsMu sync.Mutex
	limits   map[string]rateWindow
	chat     *chatService
	realtime *realtimeService
	logger   *log.Logger
}
type rateWindow struct {
	Start time.Time
	Count int
}
type principalKey struct{}
type principal struct {
	Account Account
	Token   string
}

func NewServer(repo Repository, config Config) (*Server, error) {
	if repo == nil && !config.TestAuthEnabled {
		return nil, errors.New("lazer repository is required")
	}
	config.PublicURL = strings.TrimRight(config.PublicURL, "/")
	public, err := url.Parse(config.PublicURL)
	if err != nil || public.Host == "" || (public.Scheme != "http" && public.Scheme != "https") || public.Path != "" || public.RawQuery != "" || public.Fragment != "" || public.User != nil {
		return nil, errors.New("lazer public_url must be an absolute HTTP(S) origin")
	}
	if config.ClientID == "" || config.ClientSecret == "" {
		return nil, errors.New("lazer OAuth client ID and secret are required")
	}
	if config.StateFile == "" {
		config.StateFile = "data/lazer-state.json"
	}
	if config.DownloadBaseURL != "" {
		upstream, err := url.Parse(config.DownloadBaseURL)
		if err != nil || upstream.Host == "" || (upstream.Scheme != "https" && upstream.Scheme != "http") || upstream.User != nil || upstream.RawQuery != "" || upstream.Fragment != "" {
			return nil, errors.New("invalid lazer download_base_url")
		}
	}
	state, err := OpenState(config.StateFile)
	if err != nil {
		return nil, err
	}
	if config.StoreScoresInRipple {
		ripple, ok := repo.(*RippleRepository)
		if !ok || ripple.DB == nil {
			return nil, errors.New("lazer store_scores_in_ripple requires a Ripple database")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := state.enableRippleScores(ctx, ripple.DB); err != nil {
			return nil, fmt.Errorf("initialize lazer scores in Ripple: %w", err)
		}
	}
	s := &Server{state: state, config: config, clock: time.Now, limits: make(map[string]rateWindow), logger: log.Default()}
	if ripple, ok := repo.(*RippleRepository); ok && config.RankingRedisAddress != "" {
		s.rankRedis = newRankRedisPool(config.RankingRedisAddress)
		configured := *ripple
		configured.rankRedis = s.rankRedis
		repo = &configured
		s.logger.Printf("lazer: reading Ripple leaderboard positions from Redis at %s", config.RankingRedisAddress)
	}
	if config.TestAuthEnabled {
		repo = withTestAccount(repo)
	}
	s.repo = repo
	s.chat = newChatService(s)
	s.realtime = newRealtimeService(s)
	if config.TestAuthEnabled {
		s.logger.Printf("lazer: test authentication enabled username=%q user_id=%d; database is optional", "test", TestUserID)
	}
	return s, nil
}

// Handles identifies lazer routes without changing stable's POST / handler.
func Handles(path string) bool {
	path = canonicalPath(path)
	return path == "/oauth/token" || path == "/healthz" || path == "/assets/default-avatar.png" ||
		strings.HasPrefix(path, "/api/v2/") || strings.HasPrefix(path, "/signalr/") || strings.HasPrefix(path, "/avatars/")
}

func canonicalPath(path string) string {
	for _, hub := range []string{"metadata", "spectator", "multiplayer"} {
		prefix := "/" + hub
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return "/signalr" + path
		}
	}
	return path
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if _, ok := r.Context().Value(requestIDKey{}).(string); !ok {
		r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, newRequestID()))
	}
	if path := canonicalPath(r.URL.Path); path != r.URL.Path {
		clone := r.Clone(r.Context())
		requestURL := *r.URL
		requestURL.Path, requestURL.RawPath = path, ""
		clone.URL = &requestURL
		r = clone
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.Path, "/avatars/") {
		s.serveUserAvatar(w, r)
		return
	}
	if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]string{"status": "up"})
		return
	}
	if r.URL.Path == "/assets/default-avatar.png" && r.Method == http.MethodGet {
		serveAvatar(w, r)
		return
	}
	if r.URL.Path == "/oauth/token" {
		if r.Method != http.MethodPost {
			methodError(w, "POST")
			return
		}
		s.oauth(w, r)
		return
	}
	requestTimeout := 15 * time.Second
	if strings.HasPrefix(r.URL.Path, "/api/v2/beatmapsets/") && strings.HasSuffix(r.URL.Path, "/download") {
		requestTimeout = 3 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	p, ok := s.authorize(w, r.WithContext(ctx))
	if !ok {
		return
	}
	a, authToken := p.Account, p.Token
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Account: a, Token: authToken}))
	if strings.HasPrefix(r.URL.Path, "/signalr/") {
		s.realtime.serve(w, r)
		return
	}
	if r.URL.Path == "/api/v2/notifications/websocket" {
		s.chat.websocket(w, r)
		return
	}
	// Ordinary REST calls share a deadline; WebSocket connections have their own liveness handling.
	r = r.WithContext(context.WithValue(ctx, principalKey{}, principal{Account: a, Token: authToken}))
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v2/"), "/"), "/")
	switch parts[0] {
	case "me", "users":
		s.users(w, r, parts)
	case "friends", "blocks":
		s.relations(w, r, parts)
	case "beatmaps", "beatmapsets":
		s.beatmaps(w, r, parts)
	case "scores":
		s.scoreDetail(w, r, parts)
	case "chat":
		s.chat.serve(w, r, parts)
	case "notifications":
		if r.Method != http.MethodGet || len(parts) != 1 {
			apiError(w, 404, "Unknown notification endpoint.")
			return
		}
		endpoint := "ws" + strings.TrimPrefix(s.config.PublicURL, "http") + "/api/v2/notifications/websocket"
		writeJSON(w, 200, map[string]any{"notifications": []any{}, "has_more": false, "notification_endpoint": endpoint})
	case "session":
		if len(parts) == 1 && r.Method == http.MethodDelete {
			if err := s.state.revoke(authToken); err != nil {
				s.respondError(w, err)
				return
			}
			s.logger.Printf("lazer.auth request_id=%s event=%q user_id=%d source=%q result=%q", requestID(r), "logout", a.ID, s.authSource(a.ID, a.Username), "accepted")
			w.WriteHeader(http.StatusNoContent)
		} else {
			apiError(w, 404, "Unknown session endpoint.")
		}
	case "seasonal-backgrounds":
		if r.Method != http.MethodGet {
			methodError(w, "GET")
			return
		}
		writeJSON(w, 200, map[string]any{"ends_at": s.clock().AddDate(1, 0, 0).UTC(), "backgrounds": []any{}})
	case "rooms":
		if r.Method == http.MethodGet && len(parts) == 1 {
			writeJSON(w, 200, []any{})
		} else {
			apiError(w, 501, "Lazer multiplayer rooms are not implemented.")
		}
	default:
		apiError(w, 404, "Unknown API endpoint.")
	}
}

func current(r *http.Request) principal { return r.Context().Value(principalKey{}).(principal) }
func bearer(r *http.Request) string {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		return parts[1]
	}
	return ""
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) (principal, bool) {
	diagnostic := s.beginAuth(w, r)
	defer diagnostic.finish()
	diagnostic.grant = "bearer"
	token := bearer(r)
	if token == "" && strings.HasPrefix(r.URL.Path, "/signalr/") && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		token = r.URL.Query().Get("access_token")
	}
	if token == "" {
		diagnostic.set(401, "rejected", "missing_bearer_token")
		unauthorized(w)
		return principal{}, false
	}
	session, ok := s.state.authenticate(token, s.clock())
	if !ok {
		diagnostic.set(401, "rejected", "invalid_or_expired_bearer_token")
		unauthorized(w)
		return principal{}, false
	}
	diagnostic.userID = session.UserID
	diagnostic.source = s.authSource(session.UserID, "")
	a, err := s.repo.AccountByID(r.Context(), session.UserID)
	if err != nil {
		status, reason := 503, "account_repository_error"
		if errors.Is(err, ErrNotFound) {
			status, reason = 404, "account_not_found"
		}
		diagnostic.set(status, "error", reason)
		s.respondError(w, err)
		return principal{}, false
	}
	diagnostic.username = a.Username
	if a.Privileges&3 != 3 {
		diagnostic.set(403, "rejected", "account_restricted")
		apiError(w, 403, "This account is restricted.")
		return principal{}, false
	}
	diagnostic.set(200, "accepted", "bearer_authenticated")
	return principal{Account: a, Token: token}, true
}

func (s *Server) allow(key string, maximum int, duration time.Duration) bool {
	s.limitsMu.Lock()
	defer s.limitsMu.Unlock()
	now := s.clock()
	window := s.limits[key]
	if now.Sub(window.Start) >= duration {
		window = rateWindow{Start: now}
	}
	window.Count++
	if len(s.limits) >= 10000 {
		for candidate, entry := range s.limits {
			if now.Sub(entry.Start) >= time.Hour {
				delete(s.limits, candidate)
			}
		}
		if len(s.limits) >= 10000 && window.Count == 1 {
			return false
		}
	}
	s.limits[key] = window
	return window.Count <= maximum
}

func (s *Server) oauth(w http.ResponseWriter, r *http.Request) {
	diagnostic := s.beginAuth(w, r)
	defer diagnostic.finish()
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !s.allow("oauth:"+peer, 30, time.Minute) {
		diagnostic.set(429, "rejected", "rate_limited")
		w.Header().Set("Retry-After", "60")
		oauthError(w, 429, "slow_down", "Too many login attempts.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var input struct {
		GrantType    string          `json:"grant_type"`
		ClientID     json.RawMessage `json:"client_id"`
		ClientSecret string          `json:"client_secret"`
		Username     string          `json:"username"`
		Password     string          `json:"password"`
		RefreshToken string          `json:"refresh_token"`
	}
	clientID := ""
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if err := decodeJSON(r, &input); err != nil {
			diagnostic.set(400, "rejected", "malformed_token_request")
			oauthError(w, 400, "invalid_request", "Malformed token request.")
			return
		}
		clientID = strings.Trim(string(input.ClientID), "\"")
	} else {
		if err := r.ParseMultipartForm(64 << 10); err != nil && !errors.Is(err, http.ErrNotMultipart) {
			diagnostic.set(400, "rejected", "malformed_token_request")
			oauthError(w, 400, "invalid_request", "Malformed token request.")
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		input.GrantType, input.ClientSecret = r.FormValue("grant_type"), r.FormValue("client_secret")
		input.Username, input.Password, input.RefreshToken = r.FormValue("username"), r.FormValue("password"), r.FormValue("refresh_token")
		clientID = r.FormValue("client_id")
	}
	diagnostic.grant, diagnostic.clientID, diagnostic.username = input.GrantType, clientID, input.Username
	diagnostic.source = s.authSource(0, input.Username)
	s.logger.Printf("lazer.auth.attempt request_id=%s grant=%q client_id=%q username=%q source=%q", diagnostic.id, logField(input.GrantType, 32), logField(clientID, 32), logField(input.Username, 64), diagnostic.source)
	clientIDMatches := subtle.ConstantTimeCompare([]byte(clientID), []byte(s.config.ClientID)) == 1
	clientSecretMatches := subtle.ConstantTimeCompare([]byte(input.ClientSecret), []byte(s.config.ClientSecret)) == 1
	if !clientIDMatches || !clientSecretMatches {
		reason := "client_secret_mismatch"
		if !clientIDMatches {
			reason = "client_id_mismatch"
		}
		diagnostic.set(401, "rejected", reason)
		oauthError(w, 401, "invalid_client", "Invalid OAuth client credentials.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var account Account
	var err error
	switch input.GrantType {
	case "password":
		if input.Username == "" || input.Password == "" || len(input.Username) > 64 || len(input.Password) > 1024 {
			diagnostic.set(400, "rejected", "invalid_login_fields")
			oauthError(w, 400, "invalid_grant", "Invalid username or password.")
			return
		}
		account, err = s.repo.AccountByName(ctx, input.Username)
		if err != nil && !errors.Is(err, ErrNotFound) {
			diagnostic.set(503, "error", "account_repository_error")
			s.respondError(w, err)
			return
		}
		digest := md5.Sum([]byte(input.Password))
		// Match stable's bcrypt(MD5(password)), including PHP's $2y$ hashes.
		hash := account.PasswordHash
		if err != nil {
			hash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"
		}
		passwordErr := bcrypt.CompareHashAndPassword([]byte(hash), []byte(hex.EncodeToString(digest[:])))
		if err != nil || passwordErr != nil || account.Privileges&3 != 3 {
			reason := "password_mismatch"
			if errors.Is(err, ErrNotFound) {
				reason = "account_not_found"
			} else if passwordErr == nil && account.Privileges&3 != 3 {
				reason = "account_restricted"
			}
			diagnostic.set(400, "rejected", reason)
			oauthError(w, 400, "invalid_grant", "Invalid username or password.")
			return
		}
	case "refresh_token":
		id, ok := s.state.refreshUser(input.RefreshToken, s.clock())
		if input.RefreshToken == "" || !ok {
			diagnostic.set(400, "rejected", "invalid_or_expired_refresh_token")
			oauthError(w, 400, "invalid_grant", "Invalid refresh token.")
			return
		}
		account, err = s.repo.AccountByID(ctx, id)
		diagnostic.userID, diagnostic.source = id, s.authSource(id, "")
		if err != nil {
			diagnostic.set(503, "error", "account_repository_error")
			if errors.Is(err, ErrNotFound) {
				diagnostic.set(404, "error", "account_not_found")
			}
			s.respondError(w, err)
			return
		}
		if account.Privileges&3 != 3 {
			diagnostic.set(400, "rejected", "account_restricted")
			oauthError(w, 400, "invalid_grant", "This account is restricted.")
			return
		}
	default:
		diagnostic.set(400, "rejected", "unsupported_grant_type")
		oauthError(w, 400, "unsupported_grant_type", "Use password or refresh_token.")
		return
	}
	refresh := ""
	if input.GrantType == "refresh_token" {
		refresh = input.RefreshToken
	}
	tokens, err := s.state.issue(account.ID, refresh, s.clock())
	if errors.Is(err, errInvalidToken) {
		diagnostic.set(400, "rejected", "refresh_token_already_used")
		oauthError(w, 400, "invalid_grant", "Refresh token has already been used.")
		return
	}
	if err != nil {
		diagnostic.set(503, "error", "token_storage_error")
		s.respondError(w, err)
		return
	}
	w.Header().Set("Pragma", "no-cache")
	diagnostic.userID, diagnostic.username = account.ID, account.Username
	diagnostic.source = s.authSource(account.ID, account.Username)
	diagnostic.set(200, "accepted", "token_issued")
	writeJSON(w, 200, tokens)
}

func decodeJSON(r *http.Request, value any) error {
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(value); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("expected one JSON value")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("lazer: could not encode HTTP response: %v", err)
	}
}
func apiError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
func oauthError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": code, "hint": message, "message": message})
}
func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	apiError(w, 401, "Authentication required.")
}
func methodError(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	apiError(w, 405, "Method not allowed.")
}
func positiveID(value string) (int64, bool) {
	id, err := strconv.ParseInt(value, 10, 64)
	return id, err == nil && id > 0
}
func parseMode(value string, fallback int) (int, bool) {
	if value == "" {
		return fallback, true
	}
	for i, mode := range modeNames {
		if value == mode || value == strconv.Itoa(i) {
			return i, true
		}
	}
	return 0, false
}
func (s *Server) respondError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotFound) {
		apiError(w, 404, "Not found.")
		return
	}
	if errors.Is(err, errConflict) {
		apiError(w, 409, errConflict.Error())
		return
	}
	log.Printf("lazer: request failed: %v", err)
	apiError(w, 503, "Service temporarily unavailable.")
}
func (s *Server) user(ctx context.Context, id int64, mode int) (User, error) {
	u, err := s.repo.User(ctx, id, mode)
	if err != nil {
		return User{}, err
	}
	u.PMFriendsOnly = s.state.options(id).PMFriendsOnly
	s.decorateUser(&u)
	return u, nil
}
func (s *Server) Close() {
	s.chat.close()
	s.realtime.close()
	if s.rankRedis != nil {
		s.rankRedis.Close()
	}
}

func (s *Server) String() string { return fmt.Sprintf("lazer API at %s", s.config.PublicURL) }
