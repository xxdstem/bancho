package lazer

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

type Message struct {
	ID        int64     `json:"message_id"`
	ChannelID int64     `json:"channel_id"`
	SenderID  int64     `json:"sender_id"`
	Sender    User      `json:"sender"`
	Content   string    `json:"content"`
	IsAction  bool      `json:"is_action"`
	Timestamp time.Time `json:"timestamp"`
	UUID      string    `json:"uuid"`
}
type chatSocket struct {
	userID     int64
	token      string
	conn       *websocket.Conn
	output     chan any
	subscribed bool
}
type chatService struct {
	server   *Server
	mu       sync.Mutex
	joined   map[int64]map[int64]bool
	messages []Message
	nextID   int64
	sockets  map[*chatSocket]bool
}

func newChatService(server *Server) *chatService {
	return &chatService{server: server, joined: map[int64]map[int64]bool{}, nextID: time.Now().UnixMilli() * 1000, messages: []Message{}, sockets: map[*chatSocket]bool{}}
}

func (c *chatService) channels(ctx context.Context, userID int64) ([]Channel, error) {
	channels, err := c.server.repo.Channels(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.joined[userID] == nil {
		c.joined[userID] = map[int64]bool{}
		for _, channel := range channels {
			if channel.Name == "#osu" {
				c.joined[userID][channel.ID] = true
			}
		}
	}
	for i := range channels {
		for _, joined := range c.joined {
			if joined[channels[i].ID] {
				channels[i].ActiveUserCount++
			}
		}
		for j := len(c.messages) - 1; j >= 0; j-- {
			if c.messages[j].ChannelID == channels[i].ID {
				id := c.messages[j].ID
				channels[i].LastMessageID = &id
				break
			}
		}
	}
	return channels, nil
}

func (c *chatService) serve(w http.ResponseWriter, r *http.Request, parts []string) {
	owner := current(r).Account.ID
	if len(parts) == 2 && parts[1] == "ack" {
		if r.Method != http.MethodPost {
			methodError(w, "POST")
			return
		}
		writeJSON(w, 200, map[string]any{"silences": []any{}})
		return
	}
	channels, err := c.channels(r.Context(), owner)
	if err != nil {
		c.server.respondError(w, err)
		return
	}
	if len(parts) == 2 && parts[1] == "updates" {
		if r.Method != http.MethodGet {
			methodError(w, "GET")
			return
		}
		since, err := optionalInt(r.URL.Query().Get("since"))
		if err != nil {
			apiError(w, 422, "Invalid message cursor.")
			return
		}
		presence := []Channel{}
		messages := []Message{}
		filter, _ := optionalInt(r.URL.Query().Get("channel"))
		c.mu.Lock()
		for _, channel := range channels {
			if c.joined[owner][channel.ID] {
				presence = append(presence, channel)
			}
		}
		for _, message := range c.messages {
			if message.ID > since && c.joined[owner][message.ChannelID] && (filter == 0 || message.ChannelID == filter) {
				messages = append(messages, message)
			}
		}
		c.mu.Unlock()
		writeJSON(w, 200, map[string]any{"presence": presence, "messages": messages})
		return
	}
	if len(parts) == 2 && parts[1] == "channels" {
		if r.Method != http.MethodGet {
			apiError(w, 501, "Private and group channels are not implemented.")
			return
		}
		writeJSON(w, 200, channels)
		return
	}
	if len(parts) < 3 || parts[1] != "channels" {
		apiError(w, 404, "Unknown chat endpoint.")
		return
	}
	id, ok := positiveID(parts[2])
	var channel *Channel
	for i := range channels {
		if channels[i].ID == id {
			channel = &channels[i]
			break
		}
	}
	if !ok || channel == nil {
		apiError(w, 404, "Channel not found.")
		return
	}
	if len(parts) == 3 && r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"channel": channel, "users": []User{}})
		return
	}
	if len(parts) == 5 && parts[3] == "users" {
		userID, ok := positiveID(parts[4])
		if !ok || userID != owner {
			apiError(w, 403, "You may only change your own channel membership.")
			return
		}
		if r.Method != http.MethodPut && r.Method != http.MethodDelete {
			methodError(w, "PUT, DELETE")
			return
		}
		c.mu.Lock()
		if r.Method == http.MethodPut {
			c.joined[owner][id] = true
		} else {
			delete(c.joined[owner], id)
		}
		c.mu.Unlock()
		event := "chat.channel.join"
		if r.Method == http.MethodDelete {
			event = "chat.channel.part"
		}
		c.mu.Lock()
		for socket := range c.sockets {
			if socket.userID == owner && socket.subscribed {
				select {
				case socket.output <- map[string]any{"event": event, "data": channel}:
				default:
					socket.conn.Close()
				}
			}
		}
		c.mu.Unlock()
		w.WriteHeader(204)
		return
	}
	if len(parts) == 5 && parts[3] == "mark-as-read" && r.Method == http.MethodPut {
		w.WriteHeader(204)
		return
	}
	if len(parts) != 4 || parts[3] != "messages" {
		apiError(w, 404, "Unknown chat endpoint.")
		return
	}
	c.mu.Lock()
	joined := c.joined[owner][id]
	c.mu.Unlock()
	if !joined {
		apiError(w, 403, "Join the channel first.")
		return
	}
	if r.Method == http.MethodGet {
		c.mu.Lock()
		messages := []Message{}
		for _, message := range c.messages {
			if message.ChannelID == id {
				messages = append(messages, message)
			}
		}
		c.mu.Unlock()
		if len(messages) > 100 {
			messages = messages[len(messages)-100:]
		}
		writeJSON(w, 200, messages)
		return
	}
	if r.Method != http.MethodPost {
		methodError(w, "GET, POST")
		return
	}
	if !channel.Writable || current(r).Account.SilenceEnd > c.server.clock().Unix() {
		apiError(w, 403, "You cannot post to this channel.")
		return
	}
	if !c.server.allow("chat:"+idKey(owner), 30, time.Minute) {
		apiError(w, 429, "Too many messages.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var input struct {
		Content  string `json:"message"`
		IsAction bool   `json:"is_action"`
		UUID     string `json:"uuid"`
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if err := decodeJSON(r, &input); err != nil {
			apiError(w, 400, "Malformed message.")
			return
		}
	} else {
		if err := r.ParseMultipartForm(8192); err != nil && err != http.ErrNotMultipart {
			apiError(w, 400, "Malformed message.")
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		input.Content, input.UUID = r.FormValue("message"), r.FormValue("uuid")
		input.IsAction, _ = strconv.ParseBool(r.FormValue("is_action"))
	}
	if strings.TrimSpace(input.Content) == "" || !utf8.ValidString(input.Content) || utf8.RuneCountInString(input.Content) > 500 || strings.ContainsAny(input.Content, "\x00\r\n") || len(input.UUID) > 128 {
		apiError(w, 422, "Message must contain between 1 and 500 characters.")
		return
	}
	sender, err := c.server.user(r.Context(), owner, 0)
	if err != nil {
		c.server.respondError(w, err)
		return
	}
	c.mu.Lock()
	if input.UUID != "" {
		for _, existing := range c.messages {
			if existing.SenderID == owner && existing.UUID == input.UUID && existing.ChannelID == id {
				c.mu.Unlock()
				writeJSON(w, 200, existing)
				return
			}
		}
	}
	c.nextID++
	message := Message{ID: c.nextID, ChannelID: id, SenderID: owner, Sender: sender, Content: input.Content, IsAction: input.IsAction, Timestamp: c.server.clock().UTC(), UUID: input.UUID}
	c.messages = append(c.messages, message)
	if len(c.messages) > 3000 {
		c.messages = append([]Message{}, c.messages[len(c.messages)-3000:]...)
	}
	event := map[string]any{"event": "chat.message.new", "data": map[string]any{"messages": []Message{message}, "users": []User{sender}}}
	for socket := range c.sockets {
		if socket.subscribed && c.joined[socket.userID][id] {
			select {
			case socket.output <- event:
			default:
				socket.conn.Close()
			}
		}
	}
	c.mu.Unlock()
	writeJSON(w, 200, message)
}

func optionalInt(value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	return strconv.ParseInt(value, 10, 64)
}

var socketUpgrader = websocket.Upgrader{ReadBufferSize: 4096, WriteBufferSize: 4096}

func (c *chatService) websocket(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodError(w, "GET")
		return
	}
	conn, err := socketUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	p := current(r)
	socket := &chatSocket{userID: p.Account.ID, token: p.Token, conn: conn, output: make(chan any, 64)}
	c.mu.Lock()
	c.sockets[socket] = true
	c.mu.Unlock()
	done := make(chan struct{})
	defer func() { close(done); conn.Close(); c.mu.Lock(); delete(c.sockets, socket); c.mu.Unlock() }()
	conn.SetReadLimit(16384)
	conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(90 * time.Second)) })
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case event := <-socket.output:
				conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := conn.WriteJSON(event); err != nil {
					conn.Close()
					return
				}
			case <-ticker.C:
				if _, ok := c.server.state.authenticate(socket.token, c.server.clock()); !ok {
					conn.Close()
					return
				}
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
					conn.Close()
					return
				}
			}
		}
	}()
	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var request struct {
			Event string `json:"event"`
		}
		if json.Unmarshal(payload, &request) != nil {
			return
		}
		if request.Event == "chat.start" || request.Event == "chat.end" {
			c.mu.Lock()
			socket.subscribed = request.Event == "chat.start"
			c.mu.Unlock()
			select {
			case socket.output <- map[string]any{"event": request.Event}:
			default:
				return
			}
		}
	}
}

func (c *chatService) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for socket := range c.sockets {
		socket.conn.Close()
	}
}
