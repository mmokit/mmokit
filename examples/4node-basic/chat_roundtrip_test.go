package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/ext/auth"
	"github.com/mmokit/mmokit/ext/auth/authtest"
	"github.com/mmokit/mmokit/ext/chat"
	"github.com/mmokit/mmokit/ext/chat/chattest"
	pkguniverse "github.com/mmokit/mmokit/pkg/universe"
)

// TestChatRoundTrip sends a chat message from one player and receives it on
// another, through a started all-in-one 4node-basic process: HTTP register,
// cookie-bound WebSocket upgrade, the gateway's session-enter event, the
// ChatSendRequest typed op on channel 0x01, and the ChatMessageEvent fanout on
// channel 0x00. Chat and auth run over in-memory repositories so the test needs
// no database; everything else is the production path. It runs under both
// --inproc-transport values: the gateway reaches the local host over the
// in-memory transport under either (MOD-2.5a).
func TestChatRoundTrip(t *testing.T) {
	for _, transport := range []string{"direct", "mesh"} {
		t.Run(transport, func(t *testing.T) { testChatRoundTrip(t, transport) })
	}
}

func testChatRoundTrip(t *testing.T, transport string) {
	process, base := startAllPreset(t, transport, nil)
	alice := connectChatClient(t, process, base, "alice")
	bob := connectChatClient(t, process, base, "bob")

	// Session enter hydrates each client with the default channels; the
	// hydration is also the signal that chat has the player online.
	var hydrated chat.ChatChannelsHydratedEvent
	alice.awaitEvent(t, &hydrated)
	world := ""
	for _, c := range hydrated.Channels {
		if c.Slug == "world" {
			world = c.ChannelID
		}
	}
	if world == "" {
		t.Fatalf("alice's hydration has no world channel: %+v", hydrated.Channels)
	}
	bob.awaitEvent(t, &chat.ChatChannelsHydratedEvent{})

	const body = "hello from alice"
	alice.sendOp(t, 1, &chat.ChatSendRequest{ChannelID: world, Body: body})

	var resp chat.ChatSendResponse
	alice.awaitOpResponse(t, 1, &resp)
	if resp.ErrorCode != 0 {
		t.Fatalf("ChatSendResponse error %d: %s", resp.ErrorCode, resp.ErrorMessage)
	}

	var msg chat.ChatMessageEvent
	bob.awaitEvent(t, &msg)
	if msg.Body != body || msg.ChannelID != world || msg.SenderUsername != "alice" || msg.MsgID != resp.MsgID {
		t.Fatalf("bob received %+v, want body %q on %s from alice with msg ID %s", msg, body, world, resp.MsgID)
	}
}

// startAllPreset starts an all-in-one 4node-basic process under the named
// --inproc-transport value, with chat and auth over in-memory repositories,
// and returns it with its HTTP address. register, when set, runs before Start.
func startAllPreset(t *testing.T, transport string, register func(*mmokit.Process)) (*mmokit.Process, string) {
	t.Helper()
	port := freePort(t)
	process := mmokit.New(mmokit.Config{
		Name:            "basic",
		Mode:            "all",
		CellsX:          CellsX,
		CellsY:          CellsY,
		CellSize:        CellSize,
		TickRate:        TickRate,
		AoIRadius:       AoIRadius,
		Headless:        true,
		HTTPPort:        port,
		ControlListen:   "127.0.0.1:0",
		InprocTransport: transport,
	})
	mmokit.RegisterKind[PlayerComponents](process, KindPlayer, "Player")
	mmokit.RegisterKind[BotComponents](process, KindBot, "Bot")
	if err := auth.Register(process, auth.ServiceOpts{Repository: authtest.NewMock()}); err != nil {
		t.Fatal(err)
	}
	opts := chatOpts()
	opts.Repository = chattest.NewMock()
	if err := chat.Register(process, opts); err != nil {
		t.Fatal(err)
	}
	addGameSystems(process)
	if register != nil {
		register(process)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		process.Start(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("process did not stop")
		}
	})
	return process, fmt.Sprintf("127.0.0.1:%d", port)
}

// chatClient is one authenticated WebSocket player connection.
type chatClient struct {
	conn *websocket.Conn
	// pending holds events already read from a batched 0x00 frame but not
	// yet consumed.
	pending []typedEvent
}

type typedEvent struct {
	typeID uint32
	body   []byte
}

// connectChatClient registers username over HTTP, then upgrades a WebSocket
// carrying the session cookie and the schema fingerprint, as a browser client
// does. The fingerprint is read after registration succeeds: Build computes it,
// and the listener answering proves Build has run.
func connectChatClient(t *testing.T, process *mmokit.Process, base, username string) *chatClient {
	t.Helper()
	cookie := registerPlayer(t, base, username)
	fingerprint := mmokit.FormatSchemaFingerprint(process.SchemaFingerprint())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hdr := http.Header{}
	hdr.Set("Cookie", cookie.Name+"="+cookie.Value)
	conn, _, err := websocket.Dial(ctx, "ws://"+base+"/ws?schema="+fingerprint, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("%s: dial: %v", username, err)
	}
	conn.SetReadLimit(1 << 20)
	t.Cleanup(func() { _ = conn.CloseNow() })
	return &chatClient{conn: conn}
}

// registerPlayer POSTs /auth/register, retrying while the listener or the
// auth routes are not up yet, and returns the session cookie.
func registerPlayer(t *testing.T, base, username string) *http.Cookie {
	t.Helper()
	body := fmt.Sprintf(`{"username":%q,"password":"hunter22-password"}`, username)
	// The listener and its routes come up on real time: retry to a deadline.
	deadline := time.Now().Add(10 * time.Second)
	retry := time.NewTicker(20 * time.Millisecond)
	defer retry.Stop()
	for {
		req, err := http.NewRequest(http.MethodPost, "http://"+base+"/auth/register", bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if errors.Is(err, syscall.ECONNREFUSED) && time.Now().Before(deadline) {
			<-retry.C
			continue
		}
		if err != nil {
			t.Fatalf("register %s: %v", username, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound && time.Now().Before(deadline) {
			<-retry.C
			continue
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("register %s: status %d", username, resp.StatusCode)
		}
		for _, c := range resp.Cookies() {
			if c.Value != "" {
				return c
			}
		}
		t.Fatalf("register %s: no session cookie", username)
	}
}

// sendOp writes one typed-op request frame on channel 0x01.
func (c *chatClient) sendOp(t *testing.T, requestID uint64, req any) {
	t.Helper()
	body, err := pkguniverse.ReflectMarshal(req)
	if err != nil {
		t.Fatal(err)
	}
	frame := pkguniverse.EncodeTypedOpFrame(mmokit.TypeIDOf(reflect.TypeOf(req).Elem()), requestID, body)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.conn.Write(ctx, websocket.MessageBinary, frame); err != nil {
		t.Fatalf("write op: %v", err)
	}
}

// awaitEvent reads until a typed event of out's type arrives and decodes it
// into out, skipping every other frame.
func (c *chatClient) awaitEvent(t *testing.T, out any) {
	t.Helper()
	want := mmokit.TypeIDOf(reflect.TypeOf(out).Elem())
	deadline := time.Now().Add(5 * time.Second)
	for {
		for i, ev := range c.pending {
			if ev.typeID == want {
				c.pending = c.pending[i+1:]
				if err := pkguniverse.ReflectUnmarshal(ev.body, out); err != nil {
					t.Fatalf("decode %T: %v", out, err)
				}
				return
			}
		}
		c.pending = c.pending[:0]
		frame := c.read(t, deadline, fmt.Sprintf("%T", out))
		if len(frame) > 0 && frame[0] == 0x00 {
			c.pending = splitEvents(t, frame[1:])
		}
	}
}

// awaitOpResponse reads until the typed-op response for requestID arrives and
// decodes it into out.
func (c *chatClient) awaitOpResponse(t *testing.T, requestID uint64, out any) {
	t.Helper()
	want := mmokit.TypeIDOf(reflect.TypeOf(out).Elem())
	deadline := time.Now().Add(5 * time.Second)
	for {
		frame := c.read(t, deadline, fmt.Sprintf("%T", out))
		if len(frame) == 0 || frame[0] != 0x01 {
			continue
		}
		typeID, reqID, body, err := pkguniverse.DecodeTypedOpFrame(frame[1:])
		if err != nil {
			t.Fatal(err)
		}
		if reqID != requestID {
			continue
		}
		if typeID != want {
			t.Fatalf("response to request %d has type ID %#x, want %T (%#x)", requestID, typeID, out, want)
		}
		if err := pkguniverse.ReflectUnmarshal(body, out); err != nil {
			t.Fatalf("decode %T: %v", out, err)
		}
		return
	}
}

func (c *chatClient) read(t *testing.T, deadline time.Time, waitingFor string) []byte {
	t.Helper()
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	_, frame, err := c.conn.Read(ctx)
	if err != nil {
		t.Fatalf("waiting for %s: %v", waitingFor, err)
	}
	return frame
}

// splitEvents splits a 0x00 payload into its [typeID u32][len u32][body]
// records; a frame may batch several.
func splitEvents(t *testing.T, payload []byte) []typedEvent {
	t.Helper()
	var out []typedEvent
	for len(payload) > 0 {
		if len(payload) < 8 {
			t.Fatalf("truncated event header: %d bytes", len(payload))
		}
		id := binary.LittleEndian.Uint32(payload[0:4])
		n := int(binary.LittleEndian.Uint32(payload[4:8]))
		if len(payload)-8 < n {
			t.Fatalf("event %#x declares %d body bytes, %d remain", id, n, len(payload)-8)
		}
		out = append(out, typedEvent{typeID: id, body: payload[8 : 8+n]})
		payload = payload[8+n:]
	}
	return out
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}
