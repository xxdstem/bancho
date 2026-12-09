package lazer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vmihailenco/msgpack/v5"
)

const maxHubMessage = 1 << 20

type negotiation struct {
	UserID    int64
	TokenHash string
	Hub       string
	Expires   time.Time
}
type hubPeer struct {
	service       *realtimeService
	conn          *websocket.Conn
	userID        int64
	username      string
	token         string
	hub           string
	protocol      string
	output        chan hubPacket
	watchPresence bool
	friends       map[int64]bool
	watching      map[int64]bool
}
type hubPacket struct{ Messages [][]any }
type presence struct {
	Activity any
	Status   any
}
type playSession struct {
	Peer               *hubPeer
	Token              int64
	State              []any
	Frames             []any
	FrameBytes         int
	CatchupUnavailable bool
}
type realtimeService struct {
	server             *Server
	mu                 sync.Mutex
	negotiations       map[string]negotiation
	peers              map[*hubPeer]bool
	presences          map[int64]presence
	plays              map[int64]*playSession
	scoreNotifications map[int64]*time.Timer
}

func newRealtimeService(server *Server) *realtimeService {
	return &realtimeService{server: server, negotiations: map[string]negotiation{}, peers: map[*hubPeer]bool{}, presences: map[int64]presence{}, plays: map[int64]*playSession{}, scoreNotifications: map[int64]*time.Timer{}}
}

func (h *realtimeService) serve(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/signalr/"), "/"), "/")
	hub := parts[0]
	if hub != "metadata" && hub != "spectator" {
		apiError(w, 501, "This realtime hub is not implemented.")
		return
	}
	p := current(r)
	if len(parts) == 2 && parts[1] == "negotiate" {
		if r.Method != http.MethodPost {
			methodError(w, "POST")
			return
		}
		if !h.server.allow("negotiate:"+idKey(p.Account.ID), 60, time.Minute) {
			apiError(w, 429, "Too many connections.")
			return
		}
		connectionID, err := newToken()
		if err != nil {
			h.server.respondError(w, err)
			return
		}
		h.mu.Lock()
		for id, value := range h.negotiations {
			if !h.server.clock().Before(value.Expires) {
				delete(h.negotiations, id)
			}
		}
		h.negotiations[connectionID] = negotiation{UserID: p.Account.ID, TokenHash: tokenHash(p.Token), Hub: hub, Expires: h.server.clock().Add(time.Minute)}
		h.mu.Unlock()
		writeJSON(w, 200, map[string]any{"negotiateVersion": 1, "connectionId": connectionID, "connectionToken": connectionID,
			"availableTransports": []any{map[string]any{"transport": "WebSockets", "transferFormats": []string{"Text", "Binary"}}}})
		return
	}
	if len(parts) != 1 || r.Method != http.MethodGet {
		apiError(w, 404, "Unknown realtime endpoint.")
		return
	}
	if id := r.URL.Query().Get("id"); id != "" {
		h.mu.Lock()
		value, exists := h.negotiations[id]
		valid := exists && value.UserID == p.Account.ID && value.TokenHash == tokenHash(p.Token) && value.Hub == hub && h.server.clock().Before(value.Expires)
		if valid {
			delete(h.negotiations, id)
		}
		h.mu.Unlock()
		if !valid {
			apiError(w, 404, "Connection negotiation expired.")
			return
		}
	}
	conn, err := socketUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	peer := &hubPeer{service: h, conn: conn, userID: p.Account.ID, username: p.Account.Username, token: p.Token, hub: hub, output: make(chan hubPacket, 256), friends: map[int64]bool{}, watching: map[int64]bool{}}
	defer conn.Close()
	conn.SetReadLimit(maxHubMessage)
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	_, initial, err := conn.ReadMessage()
	if err != nil {
		return
	}
	separator := bytes.IndexByte(initial, 0x1e)
	if separator < 0 {
		return
	}
	var handshake struct {
		Protocol string `json:"protocol"`
		Version  int    `json:"version"`
	}
	if json.Unmarshal(initial[:separator], &handshake) != nil || handshake.Version < 1 || handshake.Version > 2 ||
		(handshake.Protocol != "messagepack" && handshake.Protocol != "json") || (hub == "spectator" && handshake.Protocol != "messagepack") {
		conn.WriteMessage(websocket.TextMessage, []byte("{\"error\":\"Unsupported hub protocol\"}\x1e"))
		return
	}
	peer.protocol = handshake.Protocol
	if err := conn.WriteMessage(websocket.TextMessage, []byte("{}\x1e")); err != nil {
		return
	}
	h.mu.Lock()
	// Keep a single publisher/presence connection for a user and hub.
	for previous := range h.peers {
		if previous.userID == peer.userID && previous.hub == peer.hub {
			previous.conn.Close()
		}
	}
	h.peers[peer] = true
	if hub == "metadata" {
		h.presences[peer.userID] = presence{Status: int64(2)}
	} else {
		watchers := []any{}
		for watcher := range h.peers {
			if watcher.hub == "spectator" && watcher.watching[peer.userID] {
				watchers = append(watchers, []any{watcher.userID, watcher.username})
			}
		}
		if len(watchers) > 0 {
			peer.invoke("UserStartedWatching", watchers)
		}
	}
	h.mu.Unlock()
	done := make(chan struct{})
	defer func() { close(done); h.remove(peer) }()
	go peer.writeLoop(done)
	conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	pending := append([]byte{}, initial[separator+1:]...)
	for {
		for len(pending) > 0 {
			message, consumed, err := peer.decode(pending)
			if err != nil {
				return
			}
			if consumed == 0 {
				break
			}
			pending = pending[consumed:]
			if len(message) > 0 && !peer.handle(r.Context(), message) {
				return
			}
		}
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}
		conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		if len(pending)+len(payload) > maxHubMessage+5 {
			return
		}
		pending = append(pending, payload...)
	}
}

func (p *hubPeer) send(message []any) {
	p.sendBatch([][]any{message})
}
func (p *hubPeer) sendBatch(messages [][]any) {
	select {
	case p.output <- hubPacket{Messages: messages}:
	default:
		p.conn.Close()
	}
}
func (p *hubPeer) invoke(target string, args ...any) {
	p.send([]any{1, map[string]any{}, nil, target, args, []any{}})
}

func (p *hubPeer) writeLoop(done <-chan struct{}) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case packet := <-p.output:
			for _, message := range packet.Messages {
				if err := p.write(message); err != nil {
					p.conn.Close()
					return
				}
			}
		case <-ticker.C:
			if _, ok := p.service.server.state.authenticate(p.token, p.service.server.clock()); !ok {
				p.conn.Close()
				return
			}
			if err := p.write([]any{6}); err != nil {
				p.conn.Close()
				return
			}
		}
	}
}

func (p *hubPeer) write(message []any) error {
	p.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if p.protocol == "json" {
		value := map[string]any{"type": intValue(message[0])}
		switch intValue(message[0]) {
		case 1:
			value["target"], value["arguments"] = message[3], message[4]
		case 3:
			value["invocationId"] = message[2]
			if intValue(message[3]) == 1 {
				value["error"] = message[4]
			} else if intValue(message[3]) == 3 {
				value["result"] = message[4]
			}
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		return p.conn.WriteMessage(websocket.TextMessage, append(encoded, 0x1e))
	}
	encoded, err := msgpack.Marshal(message)
	if err != nil {
		return err
	}
	prefix := []byte{}
	length := len(encoded)
	for length >= 128 {
		prefix = append(prefix, byte(length)|0x80)
		length >>= 7
	}
	prefix = append(prefix, byte(length))
	return p.conn.WriteMessage(websocket.BinaryMessage, append(prefix, encoded...))
}

// decode handles both fragmented messages and multiple messages in one WebSocket frame.
func (p *hubPeer) decode(buffer []byte) ([]any, int, error) {
	if p.protocol == "json" {
		end := bytes.IndexByte(buffer, 0x1e)
		if end < 0 {
			return nil, 0, nil
		}
		var input struct {
			Type         int    `json:"type"`
			InvocationID string `json:"invocationId"`
			Target       string `json:"target"`
			Arguments    []any  `json:"arguments"`
		}
		if err := json.Unmarshal(buffer[:end], &input); err != nil {
			return nil, 0, err
		}
		return []any{input.Type, map[string]any{}, input.InvocationID, input.Target, input.Arguments}, end + 1, nil
	}
	length, prefix := 0, 0
	for i, value := range buffer {
		if i >= 5 {
			return nil, 0, errors.New("invalid hub frame length")
		}
		length |= int(value&127) << (7 * i)
		if value&128 == 0 {
			prefix = i + 1
			break
		}
	}
	if prefix == 0 {
		if len(buffer) >= 5 {
			return nil, 0, errors.New("invalid hub frame length")
		}
		return nil, 0, nil
	}
	if length < 1 || length > maxHubMessage {
		return nil, 0, errors.New("hub message too large")
	}
	if len(buffer) < prefix+length {
		return nil, 0, nil
	}
	var message []any
	decoder := msgpack.NewDecoder(bytes.NewReader(buffer[prefix : prefix+length]))
	decoder.SetMapDecoder(decodeHubMap)
	if err := decoder.Decode(&message); err != nil {
		return nil, 0, err
	}
	return message, prefix + length, nil
}

func decodeHubMap(decoder *msgpack.Decoder) (any, error) {
	length, err := decoder.DecodeMapLen()
	if err != nil {
		return nil, err
	}
	if length < 0 {
		return nil, nil
	}
	if length > 65536 {
		return nil, errors.New("hub map is too large")
	}
	result := make(map[any]any, length)
	for index := 0; index < length; index++ {
		key, err := decoder.DecodeInterface()
		if err != nil {
			return nil, err
		}
		switch key.(type) {
		case string, int8, int16, int32, int64, uint8, uint16, uint32, uint64, bool:
		default:
			return nil, errors.New("invalid hub map key")
		}
		value, err := decoder.DecodeInterface()
		if err != nil {
			return nil, err
		}
		result[key] = value
	}
	return result, nil
}

func intValue(value any) int64 { n, _ := strconv.ParseInt(fmt.Sprint(value), 10, 64); return n }

func (p *hubPeer) handle(ctx context.Context, message []any) bool {
	if len(message) == 0 {
		return false
	}
	switch intValue(message[0]) {
	case 6:
		return true
	case 7:
		return false
	case 1:
	default:
		return false
	}
	if len(message) < 5 {
		return false
	}
	invocation, _ := message[2].(string)
	target, ok := message[3].(string)
	if !ok {
		return false
	}
	args, ok := message[4].([]any)
	if !ok {
		return false
	}
	if _, ok := p.service.server.state.authenticate(p.token, p.service.server.clock()); !ok {
		return false
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var result any
	var err error
	if p.hub == "metadata" {
		result, err = p.metadata(callCtx, target, args)
	} else {
		result, err = p.spectator(callCtx, target, args)
	}
	if invocation != "" {
		if err != nil {
			p.send([]any{3, map[string]any{}, invocation, 1, err.Error()})
		} else if result != nil {
			p.send([]any{3, map[string]any{}, invocation, 3, result})
		} else {
			p.send([]any{3, map[string]any{}, invocation, 2})
		}
	}
	return true
}

func (p *hubPeer) metadata(ctx context.Context, target string, args []any) (any, error) {
	h := p.service
	switch target {
	case "GetChangesSince":
		if len(args) != 1 {
			return nil, errors.New("Invalid arguments")
		}
		queue := intValue(args[0])
		if queue < 0 {
			queue = 0
		}
		if p.protocol == "json" {
			return map[string]any{"BeatmapSetIDs": []int{}, "LastProcessedQueueID": queue}, nil
		}
		return []any{[]int{}, queue}, nil
	case "UpdateActivity", "UpdateStatus":
		if len(args) != 1 {
			return nil, errors.New("Invalid arguments")
		}
		if target == "UpdateStatus" && args[0] != nil && (intValue(args[0]) < 0 || intValue(args[0]) > 2) {
			return nil, errors.New("Invalid status")
		}
		h.mu.Lock()
		value := h.presences[p.userID]
		if target == "UpdateActivity" {
			value.Activity = args[0]
		} else {
			value.Status = args[0]
		}
		h.presences[p.userID] = value
		h.broadcastPresence(p.userID, value)
		h.mu.Unlock()
		return nil, nil
	case "BeginWatchingUserPresence", "RefreshFriends":
		relations, err := h.server.repo.Friends(ctx, p.userID)
		if err != nil {
			return nil, errors.New("Could not read friends")
		}
		friends := map[int64]bool{}
		for _, relation := range relations {
			friends[relation.TargetID] = true
		}
		for target, kind := range h.server.state.relationOverrides(p.userID) {
			id, _ := strconv.ParseInt(target, 10, 64)
			if kind == "friend" {
				friends[id] = true
			} else {
				delete(friends, id)
			}
		}
		h.mu.Lock()
		p.watchPresence = true
		p.friends = friends
		for id, value := range h.presences {
			p.deliverPresence(id, value)
		}
		h.mu.Unlock()
		return nil, nil
	case "EndWatchingUserPresence":
		h.mu.Lock()
		p.watchPresence = false
		h.mu.Unlock()
		return nil, nil
	case "BeginWatchingMultiplayerRoom", "EndWatchingMultiplayerRoom":
		return nil, errors.New("Multiplayer is not implemented")
	default:
		return nil, errors.New("Unknown metadata method")
	}
}

// All presence helpers below are called while holding realtimeService.mu.
func (p *hubPeer) deliverPresence(id int64, value presence) {
	var data any
	if value.Status != nil && intValue(value.Status) != 0 {
		if p.protocol == "json" {
			data = map[string]any{"Activity": value.Activity, "Status": value.Status}
		} else {
			data = []any{value.Activity, value.Status}
		}
	}
	if p.watchPresence {
		p.invoke("UserPresenceUpdated", id, data)
	}
	if p.friends[id] {
		p.invoke("FriendPresenceUpdated", id, data)
	}
}
func (h *realtimeService) broadcastPresence(id int64, value presence) {
	for peer := range h.peers {
		if peer.hub == "metadata" {
			peer.deliverPresence(id, value)
		}
	}
}

func (p *hubPeer) spectator(ctx context.Context, target string, args []any) (any, error) {
	h := p.service
	if target == "StartWatchingUser" || target == "EndWatchingUser" {
		if len(args) != 1 || intValue(args[0]) <= 0 || intValue(args[0]) == p.userID {
			return nil, errors.New("Invalid spectator target")
		}
		id := intValue(args[0])
		account, err := h.server.repo.AccountByID(ctx, id)
		if err != nil || account.Privileges&3 != 3 {
			return nil, errors.New("User not found")
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if target == "StartWatchingUser" {
			if len(p.watching) >= 64 {
				return nil, errors.New("Too many subscriptions")
			}
			p.watching[id] = true
			if play := h.plays[id]; play != nil {
				if play.CatchupUnavailable {
					return nil, errors.New("This play exceeds the catch-up buffer; spectating will begin on the next play")
				}
				batch := [][]any{{1, map[string]any{}, nil, "UserBeganPlaying", []any{id, play.State}, []any{}}}
				for _, frame := range play.Frames {
					batch = append(batch, []any{1, map[string]any{}, nil, "UserSentFrames", []any{id, frame}, []any{}})
				}
				p.sendBatch(batch)
			}
			for peer := range h.peers {
				if peer.userID == id && peer.hub == "spectator" {
					peer.invoke("UserStartedWatching", []any{[]any{p.userID, p.username}})
				}
			}
		} else {
			delete(p.watching, id)
			for peer := range h.peers {
				if peer.userID == id && peer.hub == "spectator" {
					peer.invoke("UserEndedWatching", p.userID)
				}
			}
		}
		return nil, nil
	}
	switch target {
	case "BeginPlaySession", "BeginPlaySessionV2":
		if len(args) != 2 {
			return nil, errors.New("Invalid play session")
		}
		state, ok := args[1].([]any)
		if !ok || len(state) < 5 {
			return nil, errors.New("Invalid spectator state")
		}
		token := intValue(args[0])
		if token > 0 {
			ticket, exists := h.server.state.ticket(token)
			if !exists || ticket.UserID != p.userID || ticket.BeatmapID != intValue(state[0]) || int64(ticket.RulesetID) != intValue(state[1]) || !h.server.clock().Before(ticket.ExpiresAt) {
				return nil, errors.New("Invalid play token")
			}
		}
		h.mu.Lock()
		h.plays[p.userID] = &playSession{Peer: p, Token: token, State: state, Frames: []any{}}
		for peer := range h.peers {
			if peer.hub == "spectator" && peer.watching[p.userID] {
				peer.invoke("UserBeganPlaying", p.userID, state)
			}
		}
		h.mu.Unlock()
		return nil, nil
	case "SendFrameData", "SendFrameDataV2", "EndPlaySession", "EndPlaySessionV2":
		v2 := strings.HasSuffix(target, "V2")
		if (!v2 && len(args) != 1) || (v2 && len(args) != 2) {
			return nil, errors.New("Invalid spectator arguments")
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		play := h.plays[p.userID]
		if play == nil || play.Peer != p || (v2 && intValue(args[0]) != play.Token) {
			return nil, errors.New("No matching play session")
		}
		payload := args[len(args)-1]
		if strings.HasPrefix(target, "SendFrameData") {
			encoded, err := msgpack.Marshal(payload)
			if err != nil {
				return nil, errors.New("Invalid frame data")
			}
			// Keep a bounded catch-up window; this relay does not create downloadable .osr files.
			if len(play.Frames) < 4096 && play.FrameBytes+len(encoded) <= 8*maxHubMessage {
				play.Frames = append(play.Frames, payload)
				play.FrameBytes += len(encoded)
			} else {
				play.CatchupUnavailable = true
			}
			for peer := range h.peers {
				if peer.hub == "spectator" && peer.watching[p.userID] {
					peer.invoke("UserSentFrames", p.userID, payload)
				}
			}
		} else {
			state := payload
			if v2 {
				final := append([]any{}, play.State...)
				final[3] = payload
				state = final
			}
			for peer := range h.peers {
				if peer.hub == "spectator" && peer.watching[p.userID] {
					peer.invoke("UserFinishedPlaying", p.userID, state)
				}
			}
			delete(h.plays, p.userID)
			if timer := h.scoreNotifications[play.Token]; timer != nil && timer.Stop() {
				// The client ends play after receiving its score ID and schedules
				// the statistics subscription on the game thread.
				timer.Reset(300 * time.Millisecond)
			}
		}
		return nil, nil
	default:
		return nil, errors.New("Unknown spectator method")
	}
}

func (h *realtimeService) remove(peer *hubPeer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.peers, peer)
	if play := h.plays[peer.userID]; play != nil && play.Peer == peer {
		state := append([]any{}, play.State...)
		state[3] = int64(5)
		for watcher := range h.peers {
			if watcher.hub == "spectator" && watcher.watching[peer.userID] {
				watcher.invoke("UserFinishedPlaying", peer.userID, state)
			}
		}
		delete(h.plays, peer.userID)
	}
	if peer.hub == "metadata" {
		for other := range h.peers {
			if other.hub == "metadata" && other.userID == peer.userID {
				return
			}
		}
		delete(h.presences, peer.userID)
		h.broadcastPresence(peer.userID, presence{})
	}
	if peer.hub == "spectator" {
		for watched := range peer.watching {
			for other := range h.peers {
				if other.hub == "spectator" && other.userID == watched {
					other.invoke("UserEndedWatching", peer.userID)
				}
			}
		}
	}
}

func (h *realtimeService) isOnline(id int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	value, ok := h.presences[id]
	return ok && value.Status != nil && intValue(value.Status) != 0
}
func (h *realtimeService) scoreProcessed(userID, scoreID int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.scoreNotifications == nil || h.scoreNotifications[scoreID] != nil {
		return
	}
	// An active play can acknowledge the HTTP result via EndPlaySession. Keep
	// a timeout for reconnects and clients that finish spectating first.
	delay := time.Second
	if play := h.plays[userID]; play != nil && play.Token == scoreID {
		delay = 3 * time.Second
	}
	h.scoreNotifications[scoreID] = time.AfterFunc(delay, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.scoreNotifications == nil {
			return
		}
		delete(h.scoreNotifications, scoreID)
		for peer := range h.peers {
			if peer.hub == "spectator" && (peer.userID == userID || peer.watching[userID]) {
				peer.invoke("UserScoreProcessed", userID, scoreID)
			}
		}
		h.server.logger.Printf("lazer.score_processed user_id=%d score_id=%d", userID, scoreID)
	})
}
func (h *realtimeService) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, timer := range h.scoreNotifications {
		timer.Stop()
	}
	h.scoreNotifications = nil
	for peer := range h.peers {
		peer.conn.Close()
	}
}
