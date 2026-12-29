package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	yes    = "✅"
	no     = "❌"
	always = "♾" // clients add a variation selector, which the bridge strips

	maxCardArgs = 12000
	maxTarget   = 200
)

var numbers = []string{"1⃣", "2⃣", "3⃣", "4⃣", "5⃣", "6⃣", "7⃣", "8⃣", "9⃣"}

// display is the emoji form of a key that the bridge compares without its
// variation selector.
func display(key string) string {
	if key == always {
		return key + "\ufe0f"
	}
	if rest, ok := strings.CutSuffix(key, "\u20e3"); ok {
		return rest + "\ufe0f\u20e3"
	}
	return key
}

const helpText = `**How this works**
- This room is one ongoing conversation. Start a thread on any message for a side task with its own memory. Side tasks keep going while the main chat waits.
- When I need your OK, I post a card. React ✅ to allow it or ❌ to refuse. No answer means no.

**Commands** (they apply to the main chat or the thread you send them in)
- ` + "`!stop`" + ` stops what I'm doing
- ` + "`!new`" + ` starts a fresh conversation here
- ` + "`!rules`" + ` lists your always-allow rules
- ` + "`!forget 2`" + ` deletes rule 2`

type Bridge struct {
	ctx   context.Context
	cfg   Config
	store *Store
	agent *Agent
	room  *MatrixRoom
	slots chan struct{} // how many agent turns run at once

	mu      sync.Mutex
	workers map[string]*worker
	typing  int
	wg      sync.WaitGroup

	taskLimit sync.Mutex
	pollEvery time.Duration
	quiet     time.Duration // how long a stream may say nothing before polling
}

// worker runs the turns of one conversation, one after another.
type worker struct {
	again  bool
	turn   int64
	cancel context.CancelFunc
}

func newBridge(ctx context.Context, cfg Config, store *Store, agent *Agent, room *MatrixRoom) *Bridge {
	return &Bridge{
		ctx: ctx, cfg: cfg, store: store, agent: agent, room: room,
		slots: make(chan struct{}, cfg.MaxActive), workers: map[string]*worker{},
		pollEvery: 3 * time.Second, quiet: 2 * time.Minute,
	}
}

// Start picks up what was unfinished when the bridge last stopped.
func (b *Bridge) Start() {
	keys, err := b.store.BusyConversations()
	if err != nil {
		slog.Error("could not read unfinished work", "error", err)
	}
	for _, key := range keys {
		b.kick(key)
	}
	b.wg.Go(func() {
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			b.expire()
			b.mu.Lock()
			typing := b.typing > 0
			b.mu.Unlock()
			if typing {
				b.room.Typing(b.ctx, true)
			}
			select {
			case <-b.ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
}

// Wait gives running work a moment to notice that the bridge is stopping.
func (b *Bridge) Wait(limit time.Duration) {
	done := make(chan struct{})
	go func() { b.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

// ---- What the owner does ----

func (b *Bridge) HandleMessage(msg Message) {
	fresh, err := b.store.FirstSight(msg.EventID.String())
	if err != nil {
		slog.Error("could not record a message", "event", msg.EventID, "error", err)
	}
	if !fresh || err != nil {
		return
	}
	b.wg.Go(func() { b.room.MarkRead(b.ctx, msg.EventID) })
	if err := b.handleMessage(msg); err != nil {
		slog.Error("could not handle a message", "event", msg.EventID, "error", err)
		b.say(msg.Thread, "error:"+msg.EventID.String(), notice("Something went wrong in the bridge, so I didn't get that message. Please send it again."))
	}
}

func (b *Bridge) handleMessage(msg Message) error {
	reply := func(text string) { b.say(msg.Thread, "reply:"+msg.EventID.String(), notice(text)) }
	if !msg.IsText {
		reply("I can only read text for now, so I didn't get that one.")
		return nil
	}
	if msg.Text == "" {
		return nil
	}
	key := mainConversation
	if msg.Thread != "" {
		key = msg.Thread.String()
	}
	if strings.HasPrefix(msg.Text, "!") {
		return b.command(key, msg, reply)
	}
	if req, err := b.store.OpenRequestIn(key); err != nil {
		return err
	} else if req != nil {
		if req.Kind == kindQuestion {
			return b.answerTyped(req, msg, reply)
		}
		if first, err := b.store.MarkHinted(req.ID); err != nil {
			return err
		} else if first {
			reply("I'll read this after you answer the card above (✅ or ❌). `!stop` drops it instead.")
		}
	}
	if key == mainConversation {
		if err := b.store.AddConversation(key, "", false); err != nil {
			return err
		}
		if err := b.store.AddMainTurn(msg.EventID.String(), msg.Text, messageID(msg.EventID.String())); err != nil {
			return err
		}
	} else {
		text := msg.Text
		conv, err := b.store.Conversation(key)
		if err != nil {
			return err
		}
		if conv == nil {
			if root, err := b.room.Text(b.ctx, msg.Thread); err != nil {
				slog.Warn("could not read the message a thread started from", "event", msg.Thread, "error", err)
			} else {
				text = "[This is a side conversation about the following message]\n" + quote(root) + "\n\n" + text
			}
			if err := b.store.AddConversation(key, "", false); err != nil {
				return err
			}
		}
		if err := b.store.AddTurn(key, msg.EventID.String(), text, messageID(msg.EventID.String())); err != nil {
			return err
		}
	}
	b.kick(key)
	return nil
}

func (b *Bridge) command(key string, msg Message, reply func(string)) error {
	fields := strings.Fields(msg.Text)
	switch strings.ToLower(fields[0]) {
	case "!help":
		reply(helpText)
	case "!stop":
		stopped, err := b.stop(key)
		if err != nil {
			return err
		}
		if stopped {
			reply("Stopped.")
		} else {
			reply("Nothing is running here.")
		}
	case "!new":
		if _, err := b.stop(key); err != nil {
			return err
		}
		if err := b.store.SetContext(key, ""); err != nil {
			return err
		}
		reply("Fresh start. I no longer remember what was said here before.")
	case "!rules":
		rules, err := b.store.Rules()
		if err != nil {
			return err
		}
		if len(rules) == 0 {
			reply("There are no always-allow rules. I ask every time.")
			return nil
		}
		lines := []string{"I don't ask before these:"}
		for _, rule := range rules {
			lines = append(lines, fmt.Sprintf("- %d: `%s` for `%s`", rule.ID, rule.Tool, rule.Target))
		}
		reply(strings.Join(append(lines, "", "`!forget <number>` deletes one."), "\n"))
	case "!forget":
		var n int64
		if len(fields) == 2 {
			n, _ = strconv.ParseInt(fields[1], 10, 64)
		}
		if deleted, err := b.store.DeleteRule(n); err != nil {
			return err
		} else if deleted {
			reply(fmt.Sprintf("Deleted rule %d. I'll ask again from now on.", n))
		} else {
			reply("There is no such rule. `!rules` lists them.")
		}
	default:
		reply("I don't know that command. `!help` lists them.")
	}
	return nil
}

// stop ends all work in a conversation and closes its open card.
func (b *Bridge) stop(key string) (bool, error) {
	turn, err := b.store.NextTurn(key)
	if err != nil {
		return false, err
	}
	req, err := b.store.OpenRequestIn(key)
	if err != nil {
		return false, err
	}
	stopped, err := b.store.StopTurns(key)
	if err != nil || !stopped {
		return stopped, err
	}
	if req != nil {
		b.closeCard(req, "⏹ Stopped")
	}
	b.wg.Go(func() { b.cancelTurn(key, turn) })
	return true, nil
}

// cancelTurn tells kagent to stop. A turn that was only just sent has no task
// yet, so it waits for one rather than leave the agent running unseen.
func (b *Bridge) cancelTurn(key string, turn *Turn) {
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if w := b.workers[key]; w != nil && w.turn == turn.ID && w.cancel != nil {
			w.cancel()
		}
	}()
	for range 30 {
		current, err := b.store.Turn(turn.ID)
		if err == nil && current.TaskID != "" {
			if err = b.agent.Cancel(b.ctx, current.TaskID); err == nil || errors.Is(err, a2a.ErrTaskNotFound) || errors.Is(err, a2a.ErrTaskNotCancelable) {
				return
			}
		}
		b.mu.Lock()
		w := b.workers[key]
		running := w != nil && w.turn == turn.ID
		b.mu.Unlock()
		if !running && (current == nil || current.TaskID == "") {
			return // never sent
		}
		if !b.sleep(b.ctx, time.Second) {
			return
		}
	}
	slog.Warn("could not cancel a task", "turn", turn.ID)
}

func (b *Bridge) HandleReaction(target id.EventID, key string) {
	req, err := b.store.OpenRequestByCard(target.String())
	if err != nil || req == nil {
		if err != nil {
			slog.Error("could not look up a card", "error", err)
		}
		return
	}
	parsed, err := decodeRequest(req.Payload)
	if err != nil {
		slog.Error("unreadable request", "error", err)
		return
	}
	if req.Kind == kindQuestion {
		question, given, err := currentQuestion(req, parsed)
		if err != nil || question == nil || question.Multiple {
			return
		}
		if i := slices.Index(numbers, key); i >= 0 && i < len(question.Choices) {
			err = b.answer(req, parsed, given, []string{question.Choices[i]})
		}
		if err != nil {
			slog.Error("could not save an answer", "error", err)
		}
		return
	}
	switch key {
	case yes:
		b.decide(req, requestApproved, "✅ Approved")
	case no:
		b.decide(req, requestDenied, "❌ Refused")
	case always:
		tool, target, ok := b.canAlwaysAllow(parsed)
		if !ok {
			return
		}
		if b.decide(req, requestApproved, fmt.Sprintf("♾️ Approved, and I won't ask again for %s on %s", tool, target)) {
			if err := b.store.AddRule(tool, target); err != nil {
				slog.Error("could not save a rule", "error", err)
			}
		}
	}
}

func (b *Bridge) HandleUndecryptable(event id.EventID) {
	if fresh, err := b.store.FirstSight(event.String()); err == nil && fresh {
		b.say("", "undecryptable:"+event.String(), notice("I couldn't decrypt your last message. Please send it again."))
	}
}

// decide closes a request once and lets the agent carry on.
func (b *Bridge) decide(req *Request, state, outcome string) bool {
	won, err := b.store.Decide(req.ID, state)
	if err != nil {
		slog.Error("could not save a decision", "request", req.ID, "error", err)
	}
	if !won || err != nil {
		return false
	}
	slog.Info("request closed", "request", req.ID, "state", state)
	b.closeCard(req, outcome)
	b.kick(req.Conversation)
	return true
}

func (b *Bridge) expire() {
	open, err := b.store.OpenRequests()
	if err != nil {
		slog.Error("could not read open requests", "error", err)
		return
	}
	for _, req := range open {
		if time.Now().After(req.ExpiresAt) {
			b.decide(req, requestExpired, "⌛ Expired without an answer, so I didn't do it")
		}
	}
}

// ---- Questions ----

// currentQuestion is the first question that has no answer yet.
func currentQuestion(req *Request, parsed *hitlRequest) (*hitlQuestion, [][]string, error) {
	var given [][]string
	if err := json.Unmarshal([]byte(req.Answers), &given); err != nil {
		return nil, nil, err
	}
	if len(given) >= len(parsed.Questions) {
		return nil, given, nil
	}
	return &parsed.Questions[len(given)], given, nil
}

func (b *Bridge) answerTyped(req *Request, msg Message, reply func(string)) error {
	parsed, err := decodeRequest(req.Payload)
	if err != nil {
		return err
	}
	question, given, err := currentQuestion(req, parsed)
	if err != nil || question == nil {
		return err
	}
	answer, problem := readAnswer(question, msg.Text)
	if problem != "" {
		reply(problem)
		return nil
	}
	return b.answer(req, parsed, given, answer)
}

// readAnswer takes numbers from the list of choices, or the text as it is.
func readAnswer(question *hitlQuestion, text string) (answer []string, problem string) {
	fields := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' })
	for _, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil {
			return []string{text}, ""
		}
		if len(question.Choices) == 0 {
			return []string{text}, ""
		}
		if n < 1 || n > len(question.Choices) {
			return nil, fmt.Sprintf("Please pick a number from 1 to %d, or write your answer in words.", len(question.Choices))
		}
		if choice := question.Choices[n-1]; !slices.Contains(answer, choice) {
			answer = append(answer, choice)
		}
	}
	if len(answer) > 1 && !question.Multiple {
		return nil, "Please pick just one."
	}
	if len(answer) == 0 {
		return []string{text}, ""
	}
	return answer, ""
}

func (b *Bridge) answer(req *Request, parsed *hitlRequest, given [][]string, answer []string) error {
	after, err := json.Marshal(append(given, answer))
	if err != nil {
		return err
	}
	saved, err := b.store.SaveAnswer(req.ID, req.Answers, string(after))
	if err != nil || !saved {
		return err
	}
	b.closeCard(req, "💬 "+strings.Join(answer, ", "))
	if len(given)+1 < len(parsed.Questions) {
		req.Answers, req.Card = string(after), ""
		return b.showCard(b.ctx, req)
	}
	req.Card = ""
	b.decide(req, requestAnswered, "")
	return nil
}

// ---- Cards ----

// canAlwaysAllow names the tool and target a standing rule would cover. Only
// tools listed in the configuration qualify.
func (b *Bridge) canAlwaysAllow(req *hitlRequest) (tool, target string, ok bool) {
	if req.Type != kindApproval || len(req.decides()) != 1 || req.decides()[0].URLElicitation != nil {
		return "", "", false
	}
	call := req.decides()[0]
	arg, listed := b.cfg.AlwaysAllow[call.Name]
	if !listed {
		return "", "", false
	}
	target, _ = call.Args[arg].(string)
	if target == "" || len(target) > maxTarget || visible(target) != target {
		return "", "", false
	}
	return call.Name, target, true
}

func (b *Bridge) ruleFor(req *hitlRequest) *Rule {
	tool, target, ok := b.canAlwaysAllow(req)
	if !ok {
		return nil
	}
	rules, err := b.store.Rules()
	if err != nil {
		slog.Error("could not read the rules", "error", err)
		return nil
	}
	for _, rule := range rules {
		if rule.Tool == tool && rule.Target == target {
			return &rule
		}
	}
	return nil
}

func describeCalls(calls []hitlTool) []cardBlock {
	var blocks []cardBlock
	for _, call := range calls {
		args := ""
		if len(call.Args) > 0 {
			var text strings.Builder
			encoder := json.NewEncoder(&text)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(call.Args); err != nil {
				args = err.Error()
			} else {
				args = strings.TrimSpace(text.String())
			}
		}
		if call.URLElicitation != nil {
			args = strings.TrimSpace(args + "\n\nOpen this first: " + call.URLElicitation.URL)
		}
		blocks = append(blocks, cardBlock{call.Name, args})
	}
	return blocks
}

// buildCard draws a request from the real tool call. It doesn't use the
// agent's own description of it, except as a labelled quote.
func (b *Bridge) buildCard(req *Request, parsed *hitlRequest) (card, []string) {
	deadline := "No answer by the deadline (" + shortDuration(b.cfg.ApprovalTTL) + ") means no."
	switch parsed.Type {
	case kindQuestion:
		question, given, _ := currentQuestion(req, parsed)
		if question == nil {
			return card{}, nil
		}
		c := card{title: "❓ Question"}
		if len(parsed.Questions) > 1 {
			c.title += fmt.Sprintf(" %d of %d", len(given)+1, len(parsed.Questions))
		}
		lines := []string{question.Question}
		for i, choice := range question.Choices {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, choice))
		}
		c.intro = strings.Join(lines, "\n")
		switch {
		case len(question.Choices) == 0:
			c.footer = "Type your answer here."
			return c, nil
		case question.Multiple:
			c.footer = "Type the numbers you want, such as 1, 3, or answer in words."
			return c, nil
		}
		c.footer = "React with a number, or type your answer."
		return c, numbers[:min(len(question.Choices), len(numbers))]
	case kindURL:
		return card{
			title:  "🔗 Something to do in your browser",
			intro:  strings.TrimSpace(parsed.Server + " asks: " + parsed.Message),
			blocks: []cardBlock{{"Open", parsed.URL}},
			footer: "React ✅ once it's done, or ❌ to refuse. " + deadline,
		}, []string{yes, no}
	}
	c := card{title: "🔐 May I do this?", blocks: describeCalls(parsed.decides())}
	if parsed.Nested != nil {
		c.intro = "Asked by the agent " + parsed.Nested.SubagentName + "."
	}
	c.footer = "React ✅ to allow it or ❌ to refuse. " + deadline
	keys := []string{yes, no}
	if tool, target, ok := b.canAlwaysAllow(parsed); ok {
		c.footer += fmt.Sprintf(" ♾️ allows it and stops asking for %s on %s, whatever the other details.", tool, target)
		keys = append(keys, always)
	}
	return c, keys
}

func shortDuration(d time.Duration) string {
	text := strings.TrimSuffix(d.String(), "0s")
	return strings.TrimSuffix(text, "0m")
}

func (b *Bridge) showCard(ctx context.Context, req *Request) error {
	parsed, err := decodeRequest(req.Payload)
	if err != nil {
		return err
	}
	c, keys := b.buildCard(req, parsed)
	event, err := b.post(ctx, thread(req.Conversation), fmt.Sprintf("card:%d:%s:%s", req.ID, req.Pause, req.Answers), c.content(b.cfg.Owner))
	if err != nil {
		return err
	}
	if err := b.store.SetCard(req.ID, event.String()); err != nil {
		return err
	}
	for _, key := range keys {
		if err := b.room.React(ctx, event, display(key)); err != nil {
			slog.Warn("could not add a reaction to a card", "error", err) // the card's text still explains it
		}
	}
	return nil
}

func (b *Bridge) closeCard(req *Request, outcome string) {
	if req.Card == "" || outcome == "" {
		return
	}
	parsed, err := decodeRequest(req.Payload)
	if err != nil {
		return
	}
	c, _ := b.buildCard(req, parsed)
	c.title, c.footer = outcome, ""
	target := id.EventID(req.Card)
	b.wg.Go(func() {
		if err := b.room.Edit(b.ctx, target, c.content("")); err != nil {
			slog.Warn("could not update a card", "error", err)
		}
	})
}

// ---- Running turns ----

func (b *Bridge) kick(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.workers[key]; w != nil {
		w.again = true
		return
	}
	w := &worker{}
	b.workers[key] = w
	b.wg.Go(func() { b.work(key, w) })
}

func (b *Bridge) work(key string, w *worker) {
	for {
		progressed, err := b.step(key, w)
		if err != nil {
			slog.Error("a turn could not continue", "conversation", key, "error", err)
			b.sleep(b.ctx, 10*time.Second)
			progressed = true
		}
		b.mu.Lock()
		if b.ctx.Err() != nil || (!progressed && !w.again) {
			delete(b.workers, key)
			b.mu.Unlock()
			return
		}
		w.again = false
		b.mu.Unlock()
	}
}

// step moves the oldest turn of a conversation as far as it can go. It reports
// false when there is nothing to do until the owner acts.
func (b *Bridge) step(key string, w *worker) (bool, error) {
	turn, err := b.store.NextTurn(key)
	if err != nil || turn == nil {
		return false, err
	}
	var req *Request
	if turn.State == turnWaiting {
		if req, err = b.store.LatestRequest(turn.ID); err != nil {
			return false, err
		}
		if req == nil {
			return true, b.store.SetTurnState(turn.ID, turnSent)
		}
		if req.State == requestOpen {
			if req.Card == "" { // stopped between saving the request and showing it
				return false, b.showCard(b.ctx, req)
			}
			return false, nil
		}
	}

	select {
	case b.slots <- struct{}{}:
	case <-b.ctx.Done():
		return false, nil
	}
	defer func() { <-b.slots }()
	if turn, err = b.store.Turn(turn.ID); err != nil {
		return false, err
	} else if turn.State == turnDone {
		return true, nil // stopped while it waited for a slot
	}
	ctx, cancel := context.WithTimeout(b.ctx, b.cfg.TurnTimeout)
	defer cancel()
	b.mu.Lock()
	w.turn, w.cancel = turn.ID, cancel
	b.typing++
	b.mu.Unlock()
	b.room.Typing(ctx, true)
	defer func() {
		b.mu.Lock()
		w.turn, w.cancel = 0, nil
		b.typing--
		idle := b.typing == 0
		b.mu.Unlock()
		if idle {
			b.room.Typing(b.ctx, false)
		}
	}()

	task, err := b.drive(ctx, turn, req)
	if b.ctx.Err() != nil {
		return false, nil // picked up again after the restart
	}
	if current, readErr := b.store.Turn(turn.ID); readErr != nil {
		return false, readErr
	} else if current.State == turnDone {
		return true, nil // stopped meanwhile
	}
	if ctx.Err() != nil {
		return true, b.fail(turn, "That took longer than "+shortDuration(b.cfg.TurnTimeout)+", so I stopped it.")
	}
	if err != nil {
		slog.Error("turn failed", "turn", turn.ID, "error", err)
		return true, b.fail(turn, "I couldn't finish that because the agent service had a problem. Please send it again.")
	}
	return b.finish(turn, task)
}

func (b *Bridge) fail(turn *Turn, text string) error {
	if current, err := b.store.Turn(turn.ID); err == nil && current.TaskID != "" {
		if err := b.agent.Cancel(b.ctx, current.TaskID); err != nil {
			slog.Warn("could not cancel a task", "task", current.TaskID, "error", err)
		}
	}
	if _, err := b.post(b.ctx, thread(turn.Conversation), "fail:"+turn.EventID, notice(text)); err != nil {
		return err
	}
	return b.end(turn, "It failed: "+text)
}

var errSessionGone = errors.New("the agent session no longer exists")

// drive gets a turn to its next stopping point: finished, failed or paused.
func (b *Bridge) drive(ctx context.Context, turn *Turn, req *Request) (*a2a.Task, error) {
	conv, err := b.store.Conversation(turn.Conversation)
	if err != nil {
		return nil, err
	}
	if conv == nil {
		return nil, errors.New("the turn has no conversation")
	}
	if req != nil {
		payload, err := response(req)
		if err != nil {
			return nil, err
		}
		msg := answerMessage(messageID(fmt.Sprintf("answer:%s:%s", turn.TaskID, req.Pause)), conv.ContextID, turn.TaskID, payload)
		return b.follow(ctx, turn, msg, req.Pause)
	}
	if turn.TaskID != "" {
		return b.follow(ctx, turn, nil, "")
	}
	task, err := b.follow(ctx, turn, openingMessage(turn.MessageID, conv.ContextID, turn.Text), "")
	if errors.Is(err, errSessionGone) && conv.ContextID != "" {
		b.say(thread(turn.Conversation), "session-gone:"+turn.EventID, notice("My earlier conversation here has expired, so I'm starting fresh."))
		if err := b.store.SetTurnContext(turn.ID, ""); err != nil {
			return nil, err
		}
		turn.MessageID = messageID(turn.MessageID)
		if err := b.store.SetTurnMessage(turn.ID, turn.MessageID); err != nil {
			return nil, err
		}
		return b.follow(ctx, turn, openingMessage(turn.MessageID, "", turn.Text), "")
	}
	return task, err
}

// follow sends msg, if there is one, and watches the task until it settles.
// answered is the pause that msg answers.
//
// The stream shows progress; the stored task is what counts. An opening message
// can be repeated with the same ID. An answer can't, so it is only sent again
// when the task still shows the same pause.
func (b *Bridge) follow(ctx context.Context, turn *Turn, msg *a2a.Message, answered string) (*a2a.Task, error) {
	failures, busy := 0, time.Now().Add(10*time.Minute)
	for ctx.Err() == nil {
		if msg != nil {
			err := b.stream(ctx, turn, msg)
			switch {
			case err == nil:
			case notAccepted(err):
				if time.Now().After(busy) {
					return nil, err
				}
				b.sleep(ctx, time.Second)
				continue
			case errors.Is(err, a2a.ErrTaskNotFound) && turn.TaskID == "":
				return nil, errSessionGone
			default:
				slog.Warn("lost the agent's stream", "turn", turn.ID, "error", err)
			}
			if turn.TaskID == "" {
				if failures++; failures > 5 {
					return nil, fmt.Errorf("the message didn't get through: %w", err)
				}
				b.sleep(ctx, time.Duration(failures)*b.pollEvery)
				continue
			}
			if answered == "" {
				msg = nil // accepted; from here on only look
			}
		}
		task, err := b.agent.Task(ctx, turn.TaskID)
		if err != nil {
			if errors.Is(err, a2a.ErrTaskNotFound) {
				return nil, err
			}
			if failures++; failures > 60 {
				return nil, err
			}
			b.sleep(ctx, b.pollEvery)
			continue
		}
		failures = 0
		if paused(task) && answered != "" {
			if _, _, key, err := parsePause(task); err == nil && key == answered {
				if msg == nil {
					return nil, errors.New("the agent didn't take the answer")
				}
				b.sleep(ctx, b.pollEvery) // not taken yet: send it again
				if time.Now().After(busy) {
					msg = nil
				}
				continue
			}
		}
		if settled(task) {
			return task, nil
		}
		msg = nil
		b.sleep(ctx, b.pollEvery)
	}
	return nil, ctx.Err()
}

// stream sends a message, remembers the task it becomes and posts each piece of
// text as soon as it is complete.
func (b *Bridge) stream(ctx context.Context, turn *Turn, msg *a2a.Message) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silence := time.AfterFunc(b.quiet, func() { cancel(errors.New("the stream went quiet")) })
	defer silence.Stop()
	texts := map[a2a.ArtifactID]a2a.ContentParts{}
	for ev, err := range b.agent.Send(ctx, msg) {
		if err != nil {
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			return err
		}
		silence.Reset(b.quiet)
		if info := ev.TaskInfo(); info.TaskID != "" && turn.TaskID != string(info.TaskID) {
			if err := b.store.SetTurnTask(turn.ID, string(info.TaskID)); err != nil {
				return err
			}
			if err := b.store.SetTurnContext(turn.ID, info.ContextID); err != nil {
				return err
			}
			turn.TaskID = string(info.TaskID)
		}
		if update, ok := ev.(*a2a.TaskArtifactUpdateEvent); ok && update.Artifact != nil {
			artifact := update.Artifact
			if !update.Append {
				texts[artifact.ID] = nil
			}
			texts[artifact.ID] = append(texts[artifact.ID], artifact.Parts...)
			if update.LastChunk {
				if err := b.postArtifact(ctx, turn, artifact.ID, texts[artifact.ID]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (b *Bridge) postArtifact(ctx context.Context, turn *Turn, artifact a2a.ArtifactID, parts a2a.ContentParts) error {
	text := answerText(parts)
	if text == "" {
		return nil
	}
	if posted, err := b.store.WasPosted(turn.TaskID, string(artifact)); err != nil || posted {
		return err
	}
	if current, err := b.store.Turn(turn.ID); err != nil || current.State == turnDone {
		return err // stopped: say nothing more
	}
	for i, part := range split(text, maxMessage) {
		if _, err := b.post(ctx, thread(turn.Conversation), fmt.Sprintf("text:%s:%s:%d", turn.TaskID, artifact, i), markdown(part)); err != nil {
			return err
		}
	}
	return b.store.MarkPosted(turn.TaskID, string(artifact))
}

// finish shows the outcome of a settled task.
func (b *Bridge) finish(turn *Turn, task *a2a.Task) (bool, error) {
	last := ""
	for _, artifact := range task.Artifacts {
		if err := b.postArtifact(b.ctx, turn, artifact.ID, artifact.Parts); err != nil {
			return false, err
		}
		if text := answerText(artifact.Parts); text != "" {
			last = text
		}
	}
	if paused(task) {
		return b.pause(turn, task)
	}
	switch task.Status.State {
	case a2a.TaskStateCompleted:
		if last == "" && task.Status.Message != nil {
			last = answerText(task.Status.Message.Parts)
		}
		if posted, err := b.store.AnyPosted(turn.TaskID); err != nil {
			return false, err
		} else if !posted {
			content := notice("Done. (There was no reply text.)")
			if last != "" {
				content = markdown(last)
			}
			if _, err := b.post(b.ctx, thread(turn.Conversation), "end:"+turn.EventID, content); err != nil {
				return false, err
			}
		}
		return true, b.end(turn, "It ended with: "+last)
	case a2a.TaskStateCanceled:
		return true, b.end(turn, "It was stopped.")
	default:
		slog.Error("the agent failed", "task", turn.TaskID, "state", task.Status.State)
		text := "Something went wrong on the agent's side and it stopped early. You can ask again."
		if _, err := b.post(b.ctx, thread(turn.Conversation), "end:"+turn.EventID, notice(text)); err != nil {
			return false, err
		}
		return true, b.end(turn, "It failed.")
	}
}

// end closes a turn. The main conversation hears about side tasks it started.
func (b *Bridge) end(turn *Turn, outcome string) error {
	conv, err := b.store.Conversation(turn.Conversation)
	if err != nil {
		return err
	}
	if conv.ByAgent && strings.HasPrefix(turn.EventID, "task:") {
		if runes := []rune(outcome); len(runes) > 1500 {
			outcome = string(runes[:1500]) + "…"
		}
		if err := b.store.AddNote(fmt.Sprintf("The side task %q that you started has finished.\n%s", conv.Title, quote(outcome))); err != nil {
			return err
		}
		b.say("", "finished:"+turn.EventID, notice("🧵 Finished: "+conv.Title))
	}
	return b.store.SetTurnState(turn.ID, turnDone)
}

// pause turns what the agent is waiting for into a card, or into an answer when
// no card is needed.
func (b *Bridge) pause(turn *Turn, task *a2a.Task) (bool, error) {
	parsed, payload, key, err := parsePause(task)
	if err != nil {
		slog.Error("unusable pause", "task", turn.TaskID, "error", err)
		return true, b.fail(turn, "The agent asked for something I can't show you, so I stopped it.")
	}
	req, err := b.store.AddRequest(Request{
		TurnID: turn.ID, Conversation: turn.Conversation, Pause: key, Kind: parsed.Type,
		Payload: payload, ExpiresAt: time.Now().Add(b.cfg.ApprovalTTL),
	})
	if err != nil {
		return false, err
	}
	if err := b.store.SetTurnState(turn.ID, turnWaiting); err != nil {
		return false, err
	}
	if req.State != requestOpen {
		return true, nil
	}
	say := func(text string) error {
		_, err := b.post(b.ctx, thread(turn.Conversation), fmt.Sprintf("auto:%d", req.ID), notice(text))
		return err
	}
	if rule := b.ruleFor(parsed); rule != nil {
		if err := say(fmt.Sprintf("♾️ Used `%s` on `%s` under your rule %d.", rule.Tool, rule.Target, rule.ID)); err != nil {
			return false, err
		}
		_, err := b.store.Decide(req.ID, requestApproved)
		return true, err
	}
	size := 0
	for _, block := range describeCalls(parsed.decides()) {
		size += len(visible(block.label)) + len(visible(block.code))
	}
	if size > maxCardArgs {
		// A card that shows only part of the call would ask for a blind yes.
		if err := say("I refused a request on your behalf because it was too long to show you in full."); err != nil {
			return false, err
		}
		_, err := b.store.Decide(req.ID, requestDenied)
		return true, err
	}
	return false, b.showCard(b.ctx, req)
}

// ---- Small things ----

// post sends to the room and keeps trying for a while. Repeats are harmless
// because each one carries the same transaction ID.
func (b *Bridge) post(ctx context.Context, thread id.EventID, txn string, content *event.MessageEventContent) (id.EventID, error) {
	var err error
	for attempt := range 6 {
		var sent id.EventID
		if sent, err = b.room.Send(ctx, thread, txn, content); err == nil {
			return sent, nil
		}
		if !b.sleep(ctx, time.Duration(attempt+1)*2*time.Second) {
			break
		}
	}
	return "", fmt.Errorf("post to the room: %w", err)
}

// say posts something that may get lost without harm.
func (b *Bridge) say(thread id.EventID, txn string, content *event.MessageEventContent) {
	b.wg.Go(func() {
		if _, err := b.post(b.ctx, thread, txn, content); err != nil {
			slog.Warn("a message was not posted", "error", err)
		}
	})
}

func (b *Bridge) sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func thread(conversation string) id.EventID {
	if conversation == mainConversation {
		return ""
	}
	return id.EventID(conversation)
}

// messageID derives a message's ID from what caused it, so that sending it
// again after a crash can't run the agent twice.
func messageID(cause string) string {
	sum := sha256.Sum256([]byte("matrix-bridge:" + cause))
	return hex.EncodeToString(sum[:16])
}

func quote(text string) string {
	return "> " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n> ")
}
