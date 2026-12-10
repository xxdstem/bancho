package lazer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vmihailenco/msgpack/v5"
)

func connectHub(t *testing.T, s *testServer, hub, token string) *websocket.Conn {
	return connectHubAt(t, s, "/signalr/"+hub, token)
}

func connectHubAt(t *testing.T, s *testServer, path, token string) *websocket.Conn {
	t.Helper()
	status, body := request(t, s.HTTP, "POST", path+"/negotiate?negotiateVersion=1", token, "", nil)
	if status != 200 {
		t.Fatalf("negotiate %d: %s", status, body)
	}
	var negotiation struct {
		Token string `json:"connectionToken"`
	}
	json.Unmarshal(body, &negotiation)
	header := http.Header{"Authorization": []string{"Bearer " + token}}
	conn, response, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(s.HTTP.URL, "http")+path+"?id="+url.QueryEscape(negotiation.Token), header)
	if err != nil {
		if response != nil {
			t.Fatalf("WebSocket failed: %d", response.StatusCode)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, []byte("{\"protocol\":\"messagepack\",\"version\":1}\x1e")); err != nil {
		t.Fatal(err)
	}
	_, handshake, err := conn.ReadMessage()
	if err != nil || !bytes.Equal(handshake, []byte("{}\x1e")) {
		t.Fatalf("hub handshake %q: %v", handshake, err)
	}
	return conn
}
func hubFrame(t *testing.T, id, target string, args ...any) []byte {
	t.Helper()
	if args == nil {
		args = []any{}
	}
	payload, err := msgpack.Marshal([]any{1, map[string]any{}, id, target, args, []any{}})
	if err != nil {
		t.Fatal(err)
	}
	prefix := []byte{}
	length := len(payload)
	for length >= 128 {
		prefix = append(prefix, byte(length)|128)
		length >>= 7
	}
	prefix = append(prefix, byte(length))
	return append(prefix, payload...)
}
func hubCall(t *testing.T, conn *websocket.Conn, id, target string, args ...any) {
	t.Helper()
	if err := conn.WriteMessage(websocket.BinaryMessage, hubFrame(t, id, target, args...)); err != nil {
		t.Fatal(err)
	}
}
func hubRead(t *testing.T, conn *websocket.Conn) []any {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, payload, err := conn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	prefix, length := 0, 0
	for i, value := range payload {
		length |= int(value&127) << (7 * i)
		if value&128 == 0 {
			prefix = i + 1
			break
		}
	}
	if prefix == 0 || len(payload) != prefix+length {
		t.Fatalf("invalid SignalR frame: %x", payload)
	}
	// A generic map decoder is needed for the client's integer-keyed HitResult dictionaries.
	decoder := msgpack.NewDecoder(bytes.NewReader(payload[prefix:]))
	decoder.SetMapDecoder(func(d *msgpack.Decoder) (any, error) { return d.DecodeUntypedMap() })
	var message []any
	if err := decoder.Decode(&message); err != nil {
		t.Fatal(err)
	}
	return message
}
func expectCompletion(t *testing.T, conn *websocket.Conn, id string) []any {
	t.Helper()
	for i := 0; i < 20; i++ {
		message := hubRead(t, conn)
		if intValue(message[0]) == 3 && message[2] == id {
			if intValue(message[3]) == 1 {
				t.Fatalf("RPC %s failed: %v", id, message[4])
			}
			return message
		}
	}
	t.Fatal("completion not received")
	return nil
}
func expectInvocation(t *testing.T, conn *websocket.Conn, target string) []any {
	t.Helper()
	for i := 0; i < 20; i++ {
		message := hubRead(t, conn)
		if intValue(message[0]) == 1 && message[3] == target {
			return message[4].([]any)
		}
	}
	t.Fatalf("invocation %s not received", target)
	return nil
}

func TestSignalRMetadataFramingPresenceAndRevocation(t *testing.T) {
	s := startTestServer(t)
	first := issueForTest(t, s, 1)
	second := issueForTest(t, s, 2)
	a := connectHub(t, s, "metadata", first.AccessToken)
	b := connectHub(t, s, "metadata", second.AccessToken)
	frame := hubFrame(t, "catchup", "GetChangesSince", 17)
	if err := a.WriteMessage(websocket.BinaryMessage, frame[:3]); err != nil {
		t.Fatal(err)
	}
	if err := a.WriteMessage(websocket.BinaryMessage, frame[3:]); err != nil {
		t.Fatal(err)
	}
	result := expectCompletion(t, a, "catchup")
	value, ok := result[4].([]any)
	if !ok || len(value) != 2 || intValue(value[1]) != 17 {
		t.Fatalf("wrong catch-up response: %v", result)
	}
	// Two RPCs in one frame exercise SignalR's transport-independent message framing.
	combined := append(hubFrame(t, "watch", "BeginWatchingUserPresence"), hubFrame(t, "done", "GetChangesSince", 0)...)
	if err := a.WriteMessage(websocket.BinaryMessage, combined); err != nil {
		t.Fatal(err)
	}
	expectCompletion(t, a, "watch")
	expectCompletion(t, a, "done")
	hubCall(t, b, "offline", "UpdateStatus", 0)
	expectCompletion(t, b, "offline")
	args := expectInvocation(t, a, "UserPresenceUpdated")
	if intValue(args[0]) != 2 || args[1] != nil {
		t.Fatalf("offline status leaked presence: %v", args)
	}
	if err := s.API.state.revoke(second.AccessToken); err != nil {
		t.Fatal(err)
	}
	hubCall(t, b, "expired", "GetChangesSince", 0)
	b.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := b.ReadMessage(); err == nil {
		t.Fatal("revoked token still allowed hub RPCs")
	}
}

func TestSignalRSpectatorV2RelaysIntegerKeyedStatistics(t *testing.T) {
	s := startTestServer(t)
	owner := issueForTest(t, s, 1)
	watcher := issueForTest(t, s, 2)
	publisher := connectHub(t, s, "spectator", owner.AccessToken)
	subscriber := connectHub(t, s, "spectator", watcher.AccessToken)
	hubCall(t, subscriber, "watch", "StartWatchingUser", 1)
	expectCompletion(t, subscriber, "watch")
	watchers := expectInvocation(t, publisher, "UserStartedWatching")
	if len(watchers) != 1 {
		t.Fatal("wrong watcher notification")
	}
	ticket := createPlay(t, s, owner.AccessToken, 11, 0)
	state := []any{11, 0, []any{}, 1, map[int]int{6: 124}}
	hubCall(t, publisher, "begin", "BeginPlaySessionV2", ticket, state)
	expectCompletion(t, publisher, "begin")
	began := expectInvocation(t, subscriber, "UserBeganPlaying")
	if intValue(began[0]) != 1 {
		t.Fatal("publisher identity not set by server")
	}
	// FrameDataBundle contains a header and replay frame array; their inner values are relayed unchanged.
	bundle := []any{[]any{1000, 0.98, map[int]int{6: 123, 1: 1}}, []any{[]any{1000, float32(256), float32(192), 0}}}
	hubCall(t, publisher, "frames", "SendFrameDataV2", ticket, bundle)
	expectCompletion(t, publisher, "frames")
	frames := expectInvocation(t, subscriber, "UserSentFrames")
	if intValue(frames[0]) != 1 || len(frames[1].([]any)) != 2 {
		t.Fatal("frame bundle changed")
	}
	// Like lazer, acknowledge the score ID before ending the play session.
	status, body := request(t, s.HTTP, "PUT", fmt.Sprintf("/api/v2/beatmaps/11/solo/scores/%d", ticket), owner.AccessToken, "application/json", strings.NewReader(scoreBody(0)))
	if status != 200 {
		t.Fatalf("submit %d: %s", status, body)
	}
	hubCall(t, publisher, "finish", "EndPlaySessionV2", ticket, 3)
	expectCompletion(t, publisher, "finish")
	finished := expectInvocation(t, subscriber, "UserFinishedPlaying")
	if intValue(finished[1].([]any)[3]) != 3 {
		t.Fatal("V2 final state not mapped to spectator state")
	}
	processed := expectInvocation(t, publisher, "UserScoreProcessed")
	if intValue(processed[0]) != 1 || intValue(processed[1]) != ticket {
		t.Fatal("score processed notification used different ID")
	}
}

func TestWebSocketChatMembershipAndPolicy(t *testing.T) {
	s := startTestServer(t)
	owner := issueForTest(t, s, 1)
	other := issueForTest(t, s, 2)
	for _, token := range []string{owner.AccessToken, other.AccessToken} {
		status, _ := request(t, s.HTTP, "GET", "/api/v2/chat/updates?since=0", token, "", nil)
		if status != 200 {
			t.Fatal(status)
		}
	}
	header := http.Header{"Authorization": []string{"Bearer " + other.AccessToken}}
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(s.HTTP.URL, "http")+"/api/v2/notifications/websocket", header)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"event": "chat.start"}); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var event map[string]any
	if err := conn.ReadJSON(&event); err != nil {
		t.Fatal(err)
	}
	status, body := request(t, s.HTTP, "POST", "/api/v2/chat/channels/1/messages", owner.AccessToken, "application/x-www-form-urlencoded", strings.NewReader("message=hello&uuid=deduplicate-me"))
	if status != 200 {
		t.Fatalf("chat post %d: %s", status, body)
	}
	if err := conn.ReadJSON(&event); err != nil {
		t.Fatal(err)
	}
	if event["event"] != "chat.message.new" {
		t.Fatalf("unexpected event: %v", event)
	}
	status, retry := request(t, s.HTTP, "POST", "/api/v2/chat/channels/1/messages", owner.AccessToken, "application/x-www-form-urlencoded", strings.NewReader("message=hello&uuid=deduplicate-me"))
	if status != 200 || !bytes.Equal(body, retry) {
		t.Fatal("message UUID did not deduplicate retry")
	}
	status, _ = request(t, s.HTTP, "PUT", "/api/v2/chat/channels/2/users/1", owner.AccessToken, "", nil)
	if status != 204 {
		t.Fatal(status)
	}
	status, _ = request(t, s.HTTP, "POST", "/api/v2/chat/channels/2/messages", owner.AccessToken, "application/x-www-form-urlencoded", strings.NewReader("message=forbidden"))
	if status != 403 {
		t.Fatal("read-only channel accepted message")
	}
	status, _ = request(t, s.HTTP, "PUT", "/api/v2/chat/channels/1/users/2", owner.AccessToken, "", nil)
	if status != 403 {
		t.Fatal("membership changed for different user")
	}
}
