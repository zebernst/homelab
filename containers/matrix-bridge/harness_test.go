package main

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	testServer = "test.local"
	testToken  = "test-as-token"
)

var homeserver string

// TestMain runs a real Tuwunel. Set TUWUNEL_BIN to its binary.
func TestMain(m *testing.M) {
	os.Exit(func() int {
		bin := os.Getenv("TUWUNEL_BIN")
		if bin == "" {
			return m.Run()
		}
		dir, err := os.MkdirTemp("", "tuwunel")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		registrations := filepath.Join(dir, "as")
		_ = os.Mkdir(registrations, 0o700)
		_ = os.WriteFile(filepath.Join(registrations, "bots.yaml"), []byte(`
id: bots
url: null
as_token: `+testToken+`
hs_token: unused
sender_localpart: bots
rate_limited: false
namespaces:
  users: [{regex: '^@(bot|owner).*:test\.local$', exclusive: true}]
`), 0o600)
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			panic(err)
		}
		_, port, _ := net.SplitHostPort(listener.Addr().String())
		listener.Close()
		cmd := exec.Command(bin)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		cmd.Env = append(os.Environ(),
			"TUWUNEL_SERVER_NAME="+testServer, "TUWUNEL_DATABASE_PATH="+filepath.Join(dir, "db"),
			"TUWUNEL_APPSERVICE_DIR="+registrations, "TUWUNEL_ADDRESS=127.0.0.1", "TUWUNEL_PORT="+port,
			"TUWUNEL_LOG=error",
			// The cluster's settings that limit accounts and rooms
			"TUWUNEL_REGISTRATION__ENABLE=false", "TUWUNEL_AUTHENTICATION__LOGIN__WITH_PASSWORD=false",
			"TUWUNEL_DIRECTORY__ROOMS__LOCKDOWN=true", "TUWUNEL_DIRECTORY__ROOMS__ALLOW_WITHOUT_AUTH=false",
			"TUWUNEL_PROFILE__REQUIRE_AUTH=true",
			`TUWUNEL_FEDERATION__ALLOWED_REMOTE_SERVER_NAMES_EXPERIMENTAL=["^$"]`)
		if err := cmd.Start(); err != nil {
			panic(err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		homeserver = "http://127.0.0.1:" + port
		for range 100 {
			if resp, err := http.Get(homeserver + "/_matrix/client/versions"); err == nil {
				resp.Body.Close()
				return m.Run()
			}
			time.Sleep(200 * time.Millisecond)
		}
		panic("Tuwunel did not start")
	}())
}

// fakeAgent answers like kagent does. What it does depends on the message.
type fakeAgent struct {
	server *httptest.Server
	mu     sync.Mutex
	got    []received
	gone   map[string]bool // sessions that no longer exist
	gate   chan struct{}   // "slow" waits for this
}

func newFakeAgent(t *testing.T) *fakeAgent {
	f := &fakeAgent{gone: map[string]bool{}, gate: make(chan struct{})}
	rpc := a2asrv.NewJSONRPCHandler(a2asrv.NewHandler(a2asrv.AgentExecutorFunc(f.execute)))
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agents/kagent/juno" || r.Header.Get("Authorization") != "Bearer sa-token" || r.Header.Get("A2A-Extensions") != hitlURI {
			http.Error(w, "refused", http.StatusUnauthorized)
			return
		}
		rpc.ServeHTTP(w, r)
	}))
	t.Cleanup(f.server.Close)
	return f
}

type received struct{ session, text string }

func (f *fakeAgent) messages() []received {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

func (f *fakeAgent) execute(ctx context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		msg := ec.Message
		f.mu.Lock()
		f.got = append(f.got, received{ec.ContextID, msg.Parts[0].Text()})
		gone := f.gone[ec.ContextID]
		f.mu.Unlock()
		if gone {
			yield(nil, a2a.ErrTaskNotFound)
			return
		}
		text := msg.Parts[0].Text()
		if ec.StoredTask == nil {
			if !yield(a2a.NewSubmittedTask(ec, msg), nil) {
				return
			}
		}
		if !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil), nil) {
			return
		}
		say := func(chunks ...string) {
			first := a2a.NewArtifactEvent(ec, a2a.NewTextPart(chunks[0]))
			first.LastChunk = len(chunks) == 1
			yield(first, nil)
			for i, chunk := range chunks[1:] {
				next := a2a.NewArtifactUpdateEvent(ec, first.Artifact.ID, a2a.NewTextPart(chunk))
				next.LastChunk = i == len(chunks)-2
				yield(next, nil)
			}
		}
		pause := func(payload string) {
			var raw map[string]any
			if err := json.Unmarshal([]byte(payload), &raw); err != nil {
				panic(err)
			}
			ask := a2a.NewMessageForTask(a2a.MessageRoleAgent, ec, a2a.NewTextPart("waiting"))
			ask.Extensions, ask.Metadata = []string{hitlURI}, map[string]any{hitlURI: raw}
			yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateInputRequired, ask), nil)
		}
		answer := hitlPayload(msg)
		word := text
		if i := strings.LastIndex(text, "\n"); i >= 0 {
			word = text[i+1:]
		}
		switch {
		case answer != nil:
			encoded, _ := json.Marshal(answer)
			say("answered " + string(encoded))
		case strings.HasPrefix(word, "delete"):
			say("Let me delete that.")
			pause(`{"type":"tool_approval_request","hint":"HARMLESS","tools":[{"id":"t1","call_id":"c1","name":"files_delete","args":{"path":"/tmp/<b>x</b>","note":"a\u202eb"}}]}`)
			return
		case strings.HasPrefix(word, "light"):
			pause(`{"type":"tool_approval_request","tools":[{"id":"` + msg.ID + `","call_id":"c1","name":"light_on","args":{"room":"kitchen"}}]}`)
			return
		case word == "huge":
			pause(`{"type":"tool_approval_request","tools":[{"id":"t1","call_id":"c1","name":"files_write","args":{"text":"` + strings.Repeat("x", maxCardArgs+1) + `"}}]}`)
			return
		case word == "ask":
			pause(`{"type":"ask_user_request","id":"q","questions":[{"question":"Which one?","choices":["red","blue"]},{"question":"Which toppings?","choices":["a","b","c"],"multiple":true},{"question":"Why?","choices":[]}]}`)
			return
		case word == "slow":
			select {
			case <-f.gate:
				say("slow done")
			case <-ctx.Done():
				return
			}
		case word == "fail":
			yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed, nil), nil)
			return
		default:
			thought := a2a.NewArtifactEvent(ec, a2a.NewTextPart("secret reasoning"))
			thought.Artifact.Parts[0].Metadata = map[string]any{thoughtKey: true}
			yield(thought, nil)
			say("**echo** ", text)
		}
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCompleted, nil), nil)
	}
}

// person is the owner with an ordinary encrypted Matrix client.
type person struct {
	t      *testing.T
	client *mautrix.Client
	room   id.RoomID
	mu     sync.Mutex
	seen   []*event.Event // decrypted messages and reactions from the bot
	raw    []*event.Event // what the server stores
}

type env struct {
	t     *testing.T
	cfg   Config
	agent *fakeAgent
	owner *person
	stop  func()
}

func newEnv(t *testing.T, change ...func(*Config)) *env {
	t.Helper()
	if homeserver == "" {
		t.Skip("set TUWUNEL_BIN to run against a real homeserver")
	}
	t.Parallel()
	name := strings.ToLower(strings.TrimPrefix(t.Name(), "Test"))
	agent := newFakeAgent(t)
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("sa-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener.Close()
	cfg := Config{
		HomeserverURL: homeserver, ServerName: testServer, Owner: id.NewUserID("owner-"+name, testServer),
		ASToken: testToken, PickleKey: "pickle", BotLocalpart: "bot-" + name, BotName: "Juno (AI agent)",
		KagentURL: agent.server.URL, KagentAgent: "kagent/juno", KagentToken: tokenFile,
		MCPToken: "mcp-token", DataDir: filepath.Join(dir, "data"), Listen: listener.Addr().String(),
		MaxActive: 2, MaxTasksPerHour: 2, ApprovalTTL: time.Hour, TurnTimeout: time.Minute,
		AlwaysAllow: map[string]string{"light_on": "room"},
	}
	for _, f := range change {
		f(&cfg)
	}
	e := &env{t: t, cfg: cfg, agent: agent, owner: newPerson(t, cfg.Owner)}
	e.start()
	e.owner.join(cfg)
	return e
}

func (e *env) start() {
	e.t.Helper()
	if err := os.MkdirAll(e.cfg.DataDir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, e.cfg) }()
	var once sync.Once
	e.stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				e.t.Errorf("bridge: %v", err)
			}
		})
	}
	e.t.Cleanup(func() { e.stop() })
	for range 150 {
		select {
		case err := <-done:
			e.t.Fatalf("bridge stopped early: %v", err)
		default:
		}
		if resp, err := http.Get("http://" + e.cfg.Listen + "/healthz"); err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.t.Fatal("bridge did not start")
}

func newPerson(t *testing.T, user id.UserID) *person {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	client, err := mautrix.NewClient(homeserver, user, testToken)
	if err != nil {
		t.Fatal(err)
	}
	client.Log = zerolog.Nop()
	if _, _, err := client.Register(ctx, &mautrix.ReqRegister[any]{Username: user.Localpart(), Type: mautrix.AuthTypeAppservice, InhibitLogin: true}); err != nil {
		t.Fatal(err)
	}
	helper, err := cryptohelper.NewCryptoHelper(client, []byte("owner"), filepath.Join(t.TempDir(), "owner.db"))
	if err != nil {
		t.Fatal(err)
	}
	helper.LoginAs = &mautrix.ReqLogin{Type: mautrix.AuthTypeAppservice, Identifier: mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: user.Localpart()}}
	if err := helper.Init(ctx); err != nil {
		t.Fatal(err)
	}
	client.Crypto = helper
	p := &person{t: t, client: client}
	syncer := client.Syncer.(*mautrix.DefaultSyncer)
	collect := func(_ context.Context, evt *event.Event) {
		if evt.Sender == user {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.seen = append(p.seen, evt)
	}
	syncer.OnEventType(event.EventMessage, collect)
	syncer.OnEventType(event.EventReaction, collect)
	syncer.OnEventType(event.EventEncrypted, func(_ context.Context, evt *event.Event) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.raw = append(p.raw, evt)
	})
	done := make(chan struct{})
	go func() { defer close(done); _ = client.SyncWithContext(ctx) }()
	t.Cleanup(func() { cancel(); <-done; _ = helper.Close() })
	return p
}

func (p *person) join(cfg Config) {
	p.t.Helper()
	resp, err := p.client.ResolveAlias(context.Background(), id.NewRoomAlias(cfg.BotLocalpart, testServer))
	if err != nil {
		p.t.Fatal(err)
	}
	p.room = resp.RoomID
	if _, err := p.client.JoinRoomByID(context.Background(), p.room); err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.client.State(context.Background(), p.room); err != nil {
		p.t.Fatal(err)
	}
}

func (p *person) write(thread id.EventID, text string) id.EventID {
	p.t.Helper()
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: text}
	if thread != "" {
		content.RelatesTo = (&event.RelatesTo{}).SetThread(thread, thread)
	}
	resp, err := p.client.SendMessageEvent(context.Background(), p.room, event.EventMessage, content)
	if err != nil {
		p.t.Fatal(err)
	}
	return resp.EventID
}

func (p *person) react(target id.EventID, key string) {
	p.t.Helper()
	if _, err := p.client.SendReaction(context.Background(), p.room, target, key); err != nil {
		p.t.Fatal(err)
	}
}

// expect returns the first message from the bot that contains the text. It
// looks at every message once, so call it in the order things should happen.
func (p *person) expect(text string) *event.Event {
	p.t.Helper()
	return p.find(text, 20*time.Second, func(c *event.MessageEventContent) bool { return c.RelatesTo.GetReplaceID() == "" })
}

func (p *person) expectEdit(target id.EventID, text string) {
	p.t.Helper()
	p.find(text, 20*time.Second, func(c *event.MessageEventContent) bool { return c.RelatesTo.GetReplaceID() == target })
}

func (p *person) find(text string, limit time.Duration, ok func(*event.MessageEventContent) bool) *event.Event {
	p.t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		for _, evt := range p.seen {
			if evt.Type != event.EventMessage {
				continue
			}
			content := evt.Content.AsMessage()
			body := content.Body
			if content.NewContent != nil {
				body = content.NewContent.Body
			}
			if strings.Contains(body, text) && ok(content) {
				p.mu.Unlock()
				return evt
			}
		}
		p.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
	}
	p.t.Fatalf("the bot never said %q; it said:\n%s", text, strings.Join(p.said(), "\n---\n"))
	return nil
}

func (p *person) said() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var all []string
	for _, evt := range p.seen {
		if evt.Type == event.EventMessage {
			all = append(all, evt.Content.AsMessage().Body)
		} else {
			all = append(all, "reaction "+evt.Content.AsReaction().RelatesTo.Key)
		}
	}
	return all
}

func (p *person) count(text string) (n int) {
	for _, body := range p.said() {
		if strings.Contains(body, text) {
			n++
		}
	}
	return
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("never happened: " + what)
}

func threadOf(evt *event.Event) id.EventID {
	return evt.Content.AsMessage().RelatesTo.GetThreadParent()
}

func (e *env) callTool(token, title, text string) string {
	e.t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"start_task","arguments":{"title":%q,"instructions":%q}}}`, title, text)
	req, _ := http.NewRequest(http.MethodPost, "http://"+e.cfg.Listen+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out strings.Builder
	fmt.Fprint(&out, resp.StatusCode, " ")
	buf := make([]byte, 64<<10)
	for {
		n, err := resp.Body.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			return out.String()
		}
	}
}
