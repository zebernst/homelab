package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func TestChat(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "hello <img src=x>")
	reply := e.owner.expect("echo")
	content := reply.Content.AsMessage()
	if !strings.Contains(content.FormattedBody, "<strong>echo</strong> hello &lt;img") {
		t.Errorf("unexpected HTML: %s", content.FormattedBody)
	}
	if threadOf(reply) != "" {
		t.Error("a main reply landed in a thread")
	}
	e.owner.write("", "again")
	e.owner.expect("echo** again")
	got := e.agent.messages()
	if len(got) != 2 || got[0].session == "" || got[0].session != got[1].session {
		t.Errorf("both messages should share a session: %+v", got)
	}
	if e.owner.count("secret reasoning") != 0 {
		t.Error("the agent's reasoning was posted")
	}

	// Everything readable must have arrived encrypted.
	messages, err := e.owner.client.Messages(context.Background(), e.owner.room, "", "", mautrix.DirectionBackward, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	encrypted := 0
	for _, evt := range messages.Chunk {
		if evt.Type.Type == event.EventMessage.Type {
			t.Errorf("a message is stored in plain text: %s", evt.ID)
		}
		if evt.Type.Type == event.EventEncrypted.Type {
			encrypted++
		}
	}
	if encrypted < 4 {
		t.Errorf("only %d encrypted messages", encrypted)
	}

	// The bot's device is vouched for by its account, so clients trust it.
	keys, err := e.owner.client.QueryKeys(context.Background(), &mautrix.ReqQueryKeys{DeviceKeys: mautrix.DeviceKeysRequest{reply.Sender: {}}})
	if err != nil {
		t.Fatal(err)
	}
	ownKeys := keys.SelfSigningKeys[reply.Sender]
	selfSigning := ownKeys.FirstKey()
	for device, info := range keys.DeviceKeys[reply.Sender] {
		if info.Signatures[reply.Sender][id.NewKeyID(id.KeyAlgorithmEd25519, selfSigning.String())] == "" {
			t.Errorf("device %s is not cross-signed", device)
		}
	}
}

func TestPlainTextIsIgnored(t *testing.T) {
	e := newEnv(t)
	_, err := e.owner.client.SendMessageEvent(context.Background(), e.owner.room, event.EventMessage,
		&event.MessageEventContent{MsgType: event.MsgText, Body: "injected"}, mautrix.ReqSendEvent{DontEncrypt: true})
	if err != nil {
		t.Fatal(err)
	}
	e.owner.write("", "real")
	e.owner.expect("echo** real")
	if got := e.agent.messages(); len(got) != 1 {
		t.Errorf("the agent got %d messages", len(got))
	}
}

func TestApproval(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "delete it")
	e.owner.expect("Let me delete that.")
	card := e.owner.expect("May I do this?")
	body := card.Content.AsMessage().Body
	for _, want := range []string{"files_delete", `"/tmp/<b>x</b>"`, `a\u{202e}b`} {
		if !strings.Contains(body, want) {
			t.Errorf("the card lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "HARMLESS") || strings.Contains(body, "♾") {
		t.Errorf("the card should show the call and offer no standing rule:\n%s", body)
	}
	if !slices.Contains(card.Content.AsMessage().Mentions.UserIDs, e.cfg.Owner) {
		t.Error("the card doesn't notify the owner")
	}
	eventually(t, "the card has both reactions", func() bool {
		return e.owner.count("reaction ✅") == 1 && e.owner.count("reaction ❌") == 1
	})

	// Neither a message nor an infinity sign counts as an answer.
	e.owner.write("", "yes")
	e.owner.expect("after you answer the card")
	e.owner.react(card.ID, "♾️")

	// A thread works while the main chat waits.
	root := e.owner.write("", "waiting too")
	side := e.owner.write(root, "side question")
	reply := e.owner.expect("side question")
	if threadOf(reply) != root {
		t.Errorf("the thread's reply is in %q, want %q (asked in %s)", threadOf(reply), root, side)
	}
	if got := e.agent.messages(); len(got) != 2 || got[0].session == got[1].session || !strings.Contains(got[1].text, "> waiting too") {
		t.Errorf("the thread should have its own session and know its first message: %+v", got)
	}

	e.owner.react(card.ID, "✅")
	answered := e.owner.expect("answered ")
	if !strings.Contains(answered.Content.AsMessage().Body, `"approved":true,"id":"t1"`) {
		t.Errorf("wrong answer: %s", answered.Content.AsMessage().Body)
	}
	e.owner.expectEdit(card.ID, "✅ Approved")
	e.owner.react(card.ID, "❌") // too late
	e.owner.expect("echo** yes")
	e.owner.expect("echo** waiting too")
	if n := e.owner.count("answered "); n != 1 {
		t.Errorf("the agent was answered %d times", n)
	}
}

func TestRefusal(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "delete it")
	card := e.owner.expect("May I do this?")
	e.owner.react(card.ID, "❌")
	if body := e.owner.expect("answered ").Content.AsMessage().Body; !strings.Contains(body, `"approved":false`) || !strings.Contains(body, "said no") {
		t.Errorf("wrong answer: %s", body)
	}
	e.owner.expectEdit(card.ID, "❌ Refused")
}

func TestSilenceMeansNo(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ApprovalTTL = 2 * time.Second })
	e.owner.write("", "delete it")
	card := e.owner.expect("May I do this?")
	time.Sleep(3 * time.Second)
	e.owner.react(card.ID, "✅") // after the deadline, before the sweep
	evt := e.owner.find("answered ", 40*time.Second, func(*event.MessageEventContent) bool { return true })
	if body := evt.Content.AsMessage().Body; !strings.Contains(body, `"approved":false`) || !strings.Contains(body, "Nobody answered") {
		t.Errorf("wrong answer: %s", body)
	}
	e.owner.expectEdit(card.ID, "Expired")
}

func TestAlwaysAllow(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "light 1")
	card := e.owner.expect("light_on on kitchen")
	e.owner.react(card.ID, "♾️")
	e.owner.expect("answered ")
	e.owner.write("", "light 2")
	e.owner.expect("under your rule 1")
	eventually(t, "the second call runs", func() bool { return e.owner.count("answered ") == 2 })
	e.owner.write("", "!rules")
	e.owner.expect("1: `light_on` for `kitchen`")
	e.owner.write("", "!forget 1")
	e.owner.expect("Deleted rule 1")
	e.owner.write("", "light 3")
	eventually(t, "it asks again", func() bool { return e.owner.count("light_on on kitchen, whatever") == 2 })
}

func TestTooLongToShow(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "huge")
	e.owner.expect("too long to show")
	if body := e.owner.expect("answered ").Content.AsMessage().Body; !strings.Contains(body, `"approved":false`) {
		t.Errorf("wrong answer: %s", body)
	}
}

func TestQuestions(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "ask")
	first := e.owner.expect("Which one?")
	e.owner.react(first.ID, "2️⃣")
	e.owner.expectEdit(first.ID, "💬 blue")
	e.owner.expect("Which toppings?")
	e.owner.write("", "9")
	e.owner.expect("from 1 to 3")
	e.owner.write("", "1, 3")
	e.owner.expect("Why?")
	e.owner.write("", "no reason")
	if body := e.owner.expect("answered ").Content.AsMessage().Body; !strings.Contains(body, `"answers":[{"answer":["blue"]},{"answer":["a","c"]},{"answer":["no reason"]}]`) {
		t.Errorf("wrong answers: %s", body)
	}
}

func TestRestart(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "delete it")
	card := e.owner.expect("May I do this?")
	root := e.owner.write("", "for later")
	e.owner.write(root, "slow")
	eventually(t, "the slow turn is running", func() bool { return len(e.agent.messages()) == 2 })
	e.stop()
	e.owner.react(card.ID, "✅") // while the bridge is down
	close(e.agent.gate)
	e.start()
	e.owner.expect(`"approved":true`)
	if got := e.owner.expect("slow done"); threadOf(got) != root {
		t.Error("the thread's answer went elsewhere")
	}
	e.owner.expect("echo** for later")
	for _, text := range []string{"Let me delete that.", "slow done", "answered "} {
		if n := e.owner.count(text); n != 1 {
			t.Errorf("%q was posted %d times", text, n)
		}
	}
	if n := len(e.agent.messages()); n != 4 {
		t.Errorf("the agent ran %d times, want 4", n)
	}
}

func TestLostVolume(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "before")
	e.owner.expect("echo** before")
	e.stop()
	if err := os.RemoveAll(e.cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	e.start()
	// The owner's client has to notice the bot's new device first.
	time.Sleep(2 * time.Second)
	e.owner.write("", "after")
	e.owner.expect("echo** after")
	if n := e.owner.count("before"); n != 1 {
		t.Errorf("the old message was answered %d times", n)
	}
	rooms, err := e.owner.client.JoinedRooms(context.Background())
	if err != nil || len(rooms.JoinedRooms) != 1 {
		t.Errorf("rooms: %v, %v", rooms, err)
	}
}

func TestStopAndNew(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "slow")
	eventually(t, "the turn is running", func() bool { return len(e.agent.messages()) == 1 })
	e.owner.write("", "!stop")
	e.owner.expect("Stopped.")
	e.owner.write("", "next")
	e.owner.expect("echo** next")
	e.owner.write("", "!new")
	e.owner.expect("Fresh start")
	e.owner.write("", "clean")
	e.owner.expect("echo** clean")
	got := e.agent.messages()
	if len(got) != 3 || got[0].session != got[1].session || got[1].session == got[2].session {
		t.Errorf("wrong sessions: %+v", got)
	}

	e.owner.write("", "delete it")
	card := e.owner.expect("May I do this?")
	e.owner.write("", "!stop")
	e.owner.expectEdit(card.ID, "⏹ Stopped")
	e.owner.react(card.ID, "✅")
	e.owner.write("", "fail")
	e.owner.expect("on the agent's side")
	if e.owner.count("answered ") != 0 || e.owner.count("slow done") != 0 {
		t.Error("stopped work went on")
	}
}

func TestExpiredSession(t *testing.T) {
	e := newEnv(t)
	e.owner.write("", "one")
	e.owner.expect("echo** one")
	e.agent.mu.Lock()
	e.agent.gone[e.agent.got[0].session] = true
	e.agent.mu.Unlock()
	e.owner.write("", "two")
	e.owner.expect("starting fresh")
	e.owner.expect("echo** two")
}

func TestStartTask(t *testing.T) {
	e := newEnv(t)
	if got := e.callTool("wrong", "x", "y"); !strings.HasPrefix(got, "401") {
		t.Errorf("a bad token got %s", got)
	}
	if got := e.callTool("mcp-token", "Look *things* up", "find it"); !strings.HasPrefix(got, "200") || strings.Contains(got, "isError\":true") {
		t.Fatalf("start_task: %s", got)
	}
	root := e.owner.expect("🧵 **Look")
	reply := e.owner.expect("echo")
	if threadOf(reply) != root.ID {
		t.Error("the task doesn't run in its own thread")
	}
	e.owner.expect("🧵 Finished: Look *things* up")
	e.owner.write("", "what happened?")
	e.owner.expect("what happened?")
	got := e.agent.messages()
	if last := got[len(got)-1].text; !strings.Contains(last, "has finished") || !strings.Contains(last, "find it") {
		t.Errorf("the main conversation wasn't told: %s", last)
	}
	e.callTool("mcp-token", "second", "go")
	if got := e.callTool("mcp-token", "third", "go"); !strings.Contains(got, "only 2 side tasks") {
		t.Errorf("no limit: %s", got)
	}
}

func TestSplit(t *testing.T) {
	text := "intro\n```go\n" + strings.Repeat("line of code\n", 30) + "```\nend é" + strings.Repeat("é", 200)
	parts := split(text, 150)
	if len(parts) < 4 {
		t.Fatalf("only %d parts", len(parts))
	}
	for _, part := range parts {
		if len(part) > 170 || strings.Count(part, "```")%2 != 0 || strings.ContainsRune(part, '\ufffd') {
			t.Errorf("bad part (%d bytes): %q", len(part), part)
		}
	}
	if got := split("short", 100); len(got) != 1 || got[0] != "short" {
		t.Errorf("got %q", got)
	}
}

func TestConfig(t *testing.T) {
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "OWNER is required") {
		t.Errorf("got %v", err)
	}
}
