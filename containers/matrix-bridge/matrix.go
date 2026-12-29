package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/format"
	"maunium.net/go/mautrix/id"
)

// maxMessage keeps an encrypted message under Matrix's 64 KiB event limit. The
// text is sent twice (plain and HTML) and grows by a third when encrypted.
const maxMessage = 12000

// Message is one thing the owner wrote.
type Message struct {
	EventID id.EventID
	Thread  id.EventID // empty in the main timeline
	Text    string
	IsText  bool
}

// MatrixRoom is the bot's account and its single encrypted room.
type MatrixRoom struct {
	ID id.RoomID

	OnMessage       func(Message)
	OnReaction      func(target id.EventID, key string)
	OnUndecryptable func(id.EventID)

	cfg      Config
	client   *mautrix.Client
	crypto   *cryptohelper.CryptoHelper
	since    time.Time
	lastSync atomic.Int64
}

func newMatrixRoom(ctx context.Context, cfg Config, store *Store) (*MatrixRoom, error) {
	client, err := mautrix.NewClient(cfg.HomeserverURL, id.NewUserID(cfg.BotLocalpart, cfg.ServerName), cfg.ASToken)
	if err != nil {
		return nil, err
	}
	client.Log = zerolog.New(os.Stderr).Level(zerolog.WarnLevel).With().Timestamp().Logger()
	client.DefaultHTTPRetries = 4
	_, _, err = client.Register(ctx, &mautrix.ReqRegister[any]{
		Username: cfg.BotLocalpart, Type: mautrix.AuthTypeAppservice, InhibitLogin: true,
	})
	if err != nil && !errors.Is(err, mautrix.MUserInUse) {
		return nil, fmt.Errorf("register the bot: %w", err)
	}

	helper, err := cryptohelper.NewCryptoHelper(client, []byte(cfg.PickleKey), filepath.Join(cfg.DataDir, "crypto.db"))
	if err != nil {
		return nil, err
	}
	helper.LoginAs = &mautrix.ReqLogin{
		Type:                     mautrix.AuthTypeAppservice,
		Identifier:               mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: cfg.BotLocalpart},
		InitialDeviceDisplayName: "matrix-bridge",
	}
	if err := helper.Init(ctx); err != nil {
		return nil, fmt.Errorf("log in: %w", err)
	}
	client.Crypto = helper
	m := &MatrixRoom{cfg: cfg, client: client, crypto: helper}
	m.lastSync.Store(time.Now().Unix())
	if err := m.crossSign(ctx); err != nil {
		return nil, fmt.Errorf("sign the bot's device: %w", err)
	}
	if err := client.SetDisplayName(ctx, cfg.BotName); err != nil {
		return nil, fmt.Errorf("set the display name: %w", err)
	}
	if err := m.openRoom(ctx, store); err != nil {
		return nil, err
	}

	syncer := client.Syncer.(*mautrix.DefaultSyncer)
	syncer.OnSync(func(context.Context, *mautrix.RespSync, string) bool {
		m.lastSync.Store(time.Now().Unix())
		return true
	})
	syncer.OnEventType(event.EventMessage, m.onMessage)
	syncer.OnEventType(event.EventReaction, m.onReaction)
	helper.DecryptErrorCallback = func(evt *event.Event, err error) {
		slog.Warn("could not decrypt an event", "event", evt.ID, "error", err)
		if m.fromOwner(evt) {
			m.OnUndecryptable(evt.ID)
		}
	}
	return m, nil
}

// crossSign makes the bot's device one that its account vouches for. Clients
// warn about, or refuse to talk to, devices that aren't. The keys are kept on
// the server, locked with the pickle key, so a lost volume can be recovered.
func (m *MatrixRoom) crossSign(ctx context.Context) error {
	mach := m.crypto.Machine()
	if _, verified, err := mach.GetOwnVerificationStatus(ctx); err != nil {
		return err
	} else if verified {
		return nil
	}
	sum := sha256.Sum256([]byte("cross-signing:" + m.cfg.PickleKey))
	passphrase := hex.EncodeToString(sum[:])
	keyID, keyData, err := mach.SSSS.GetDefaultKeyData(ctx)
	if err == nil {
		key, err := keyData.VerifyPassphrase(keyID, passphrase)
		if err != nil {
			return fmt.Errorf("the stored signing keys don't match PICKLE_KEY: %w", err)
		}
		if err := mach.FetchCrossSigningKeysFromSSSS(ctx, key); err != nil {
			return err
		}
	} else if _, _, err := mach.GenerateAndUploadCrossSigningKeys(ctx, nil, passphrase); err != nil {
		return err
	}
	if err := mach.SignOwnDevice(ctx, mach.OwnIdentity()); err != nil {
		return err
	}
	return mach.SignOwnMasterKey(ctx)
}

func (m *MatrixRoom) openRoom(ctx context.Context, store *Store) error {
	saved, err := store.Get("room")
	if err != nil {
		return err
	}
	m.ID = id.RoomID(saved)
	alias := id.NewRoomAlias(m.cfg.BotLocalpart, m.cfg.ServerName)
	if m.ID == "" {
		resp, err := m.client.ResolveAlias(ctx, alias)
		switch {
		case err == nil:
			m.ID = resp.RoomID
		case !errors.Is(err, mautrix.MNotFound):
			return fmt.Errorf("look up %s: %w", alias, err)
		default:
			created, err := m.client.CreateRoom(ctx, &mautrix.ReqCreateRoom{
				Preset:          "private_chat",
				RoomAliasName:   m.cfg.BotLocalpart,
				Name:            strings.TrimSpace(strings.Split(m.cfg.BotName, "(")[0]),
				Topic:           "One ongoing conversation. Start a thread for a side task. Send !help for commands.",
				Invite:          []id.UserID{m.cfg.Owner},
				IsDirect:        true,
				CreationContent: map[string]any{"m.federate": false},
				InitialState: []*event.Event{{
					Type:    event.StateEncryption,
					Content: event.Content{Parsed: &event.EncryptionEventContent{Algorithm: id.AlgorithmMegolmV1}},
				}},
				PowerLevelOverride: &event.PowerLevelsEventContent{InvitePtr: new(100)},
			})
			if err != nil {
				return fmt.Errorf("create the room: %w", err)
			}
			m.ID = created.RoomID
		}
		if err := store.Set("room", m.ID.String()); err != nil {
			return err
		}
		// Anything older belongs to a bridge whose state is gone.
		if err := store.Set("since", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	since, err := store.Get("since")
	if err != nil {
		return err
	}
	if m.since, err = time.Parse(time.RFC3339Nano, since); err != nil {
		return err
	}
	if _, err := m.client.State(ctx, m.ID); err != nil { // also fills the state store
		return fmt.Errorf("read the state of %s: %w", m.ID, err)
	}
	if err := m.requireEncrypted(ctx); err != nil {
		return err
	}
	members, err := m.client.StateStore.GetRoomJoinedOrInvitedMembers(ctx, m.ID)
	if err != nil {
		return err
	}
	owner := false
	for _, user := range members {
		switch user {
		case m.cfg.Owner:
			owner = true
		case m.client.UserID:
		default:
			return fmt.Errorf("%s is in the room, which is only for %s", user, m.cfg.Owner)
		}
	}
	if !owner {
		if _, err := m.client.InviteUser(ctx, m.ID, &mautrix.ReqInviteUser{UserID: m.cfg.Owner}); err != nil {
			return fmt.Errorf("invite the owner: %w", err)
		}
	}
	return nil
}

func (m *MatrixRoom) requireEncrypted(ctx context.Context) error {
	encrypted, err := m.client.StateStore.IsEncrypted(ctx, m.ID)
	if err == nil && !encrypted {
		err = fmt.Errorf("room %s is not encrypted", m.ID)
	}
	return err
}

func (m *MatrixRoom) LastSync() time.Time            { return time.Unix(m.lastSync.Load(), 0) }
func (m *MatrixRoom) Sync(ctx context.Context) error { return m.client.SyncWithContext(ctx) }
func (m *MatrixRoom) Close()                         { _ = m.crypto.Close() }

func (m *MatrixRoom) fromOwner(evt *event.Event) bool {
	return evt.RoomID == m.ID && evt.Sender == m.cfg.Owner && !time.UnixMilli(evt.Timestamp).Before(m.since)
}

func (m *MatrixRoom) onMessage(_ context.Context, evt *event.Event) {
	if !m.fromOwner(evt) {
		return
	}
	if evt.Mautrix.EventSource&event.SourceDecrypted == 0 {
		slog.Warn("ignored an unencrypted message", "event", evt.ID)
		return
	}
	content := evt.Content.AsMessage()
	if content.RelatesTo.GetReplaceID() != "" {
		return // edits don't reach the agent
	}
	isText := content.MsgType == event.MsgText || content.MsgType == event.MsgNotice || content.MsgType == event.MsgEmote
	m.OnMessage(Message{
		EventID: evt.ID,
		Thread:  content.RelatesTo.GetThreadParent(),
		Text:    strings.TrimSpace(content.Body),
		IsText:  isText,
	})
}

// onReaction also sees reactions that aren't encrypted, because Matrix clients
// send them that way. The server still vouches for who sent them.
func (m *MatrixRoom) onReaction(_ context.Context, evt *event.Event) {
	if m.fromOwner(evt) {
		rel := evt.Content.AsReaction().RelatesTo
		m.OnReaction(rel.EventID, strings.ReplaceAll(rel.Key, "\ufe0f", ""))
	}
}

// Send posts an encrypted message. The transaction ID makes a repeat harmless.
// It never falls back to plain text.
func (m *MatrixRoom) Send(ctx context.Context, thread id.EventID, txn string, content *event.MessageEventContent) (id.EventID, error) {
	if err := m.requireEncrypted(ctx); err != nil {
		return "", err
	}
	if thread != "" {
		content.RelatesTo = (&event.RelatesTo{}).SetThread(thread, thread)
	}
	return m.send(ctx, txn, content)
}

// Edit replaces an earlier message of the bot.
func (m *MatrixRoom) Edit(ctx context.Context, target id.EventID, content *event.MessageEventContent) error {
	if err := m.requireEncrypted(ctx); err != nil {
		return err
	}
	content.SetEdit(target)
	_, err := m.send(ctx, "", content)
	return err
}

func (m *MatrixRoom) send(ctx context.Context, txn string, content *event.MessageEventContent) (id.EventID, error) {
	extra := mautrix.ReqSendEvent{}
	if txn != "" {
		sum := sha256.Sum256([]byte(txn))
		extra.TransactionID = hex.EncodeToString(sum[:16])
	}
	resp, err := m.client.SendMessageEvent(ctx, m.ID, event.EventMessage, content, extra)
	if err != nil {
		return "", err
	}
	return resp.EventID, nil
}

func (m *MatrixRoom) React(ctx context.Context, target id.EventID, key string) error {
	_, err := m.client.SendReaction(ctx, m.ID, target, key)
	return err
}

func (m *MatrixRoom) MarkRead(ctx context.Context, target id.EventID) {
	_ = m.client.MarkRead(ctx, m.ID, target)
}

func (m *MatrixRoom) Typing(ctx context.Context, on bool) {
	_, _ = m.client.UserTyping(ctx, m.ID, on, 30*time.Second)
}

// Text returns what a message in the room says.
func (m *MatrixRoom) Text(ctx context.Context, target id.EventID) (string, error) {
	evt, err := m.client.GetEvent(ctx, m.ID, target)
	if err != nil {
		return "", err
	}
	evt.RoomID = m.ID
	if evt.Sender != m.cfg.Owner && evt.Sender != m.client.UserID {
		return "", fmt.Errorf("unexpected sender %s", evt.Sender)
	}
	if err := evt.Content.ParseRaw(evt.Type); err != nil {
		return "", err
	}
	if evt.Type != event.EventEncrypted {
		return "", errors.New("the message is not encrypted")
	}
	if evt, err = m.crypto.Decrypt(ctx, evt); err != nil {
		return "", err
	}
	if evt.Type != event.EventMessage {
		return "", fmt.Errorf("a %s has no text", evt.Type.Type)
	}
	return evt.Content.AsMessage().Body, nil
}

// markdown renders text from the agent. HTML in it is shown, not interpreted,
// and it never notifies anyone by name.
func markdown(text string) *event.MessageEventContent {
	content := format.RenderMarkdown(text, true, false)
	content.Body = text
	content.Mentions = &event.Mentions{}
	return &content
}

func notice(text string) *event.MessageEventContent {
	content := markdown(text)
	content.MsgType = event.MsgNotice
	return content
}

// visible spells out characters that would otherwise hide or reorder text on an
// approval card.
func visible(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r == '\n' || r == '\t' || !unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Zl, unicode.Zp) {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "\\u{%x}", r)
		}
	}
	return b.String()
}

// card is a message built by the bridge that asks the owner for something.
type card struct {
	title  string
	intro  string
	blocks []cardBlock
	footer string
}

type cardBlock struct{ label, code string }

func (c card) content(owner id.UserID) *event.MessageEventContent {
	var body, rich strings.Builder
	fmt.Fprintf(&body, "%s\n", c.title)
	fmt.Fprintf(&rich, "<p><strong>%s</strong></p>", html.EscapeString(c.title))
	para := func(text string) {
		if text != "" {
			fmt.Fprintf(&body, "\n%s\n", text)
			fmt.Fprintf(&rich, "<p>%s</p>", strings.ReplaceAll(html.EscapeString(text), "\n", "<br>"))
		}
	}
	para(visible(c.intro))
	for _, block := range c.blocks {
		label, code := visible(block.label), visible(block.code)
		fmt.Fprintf(&body, "\n%s\n%s\n", label, code)
		fmt.Fprintf(&rich, "<p><code>%s</code></p>", html.EscapeString(label))
		if code != "" {
			fmt.Fprintf(&rich, "<pre><code>%s</code></pre>", html.EscapeString(code))
		}
	}
	para(c.footer)
	content := &event.MessageEventContent{
		MsgType: event.MsgText, Body: strings.TrimSpace(body.String()),
		Format: event.FormatHTML, FormattedBody: rich.String(),
		Mentions: &event.Mentions{},
	}
	if owner != "" {
		content.Mentions.UserIDs = []id.UserID{owner}
	}
	return content
}

// split cuts long text at line breaks and keeps code blocks closed.
func split(text string, limit int) []string {
	var parts []string
	var current strings.Builder
	fence := ""
	flush := func() {
		if strings.TrimSpace(current.String()) == "" {
			return
		}
		if fence != "" {
			current.WriteString("```\n")
		}
		parts = append(parts, strings.TrimRight(current.String(), "\n"))
		current.Reset()
		if fence != "" {
			current.WriteString(fence + "\n")
		}
	}
	for _, line := range strings.Split(text, "\n") {
		for len(line) > limit/2 {
			cut := limit / 2
			for cut > 0 && line[cut]&0xC0 == 0x80 {
				cut--
			}
			if current.Len()+cut > limit {
				flush()
			}
			current.WriteString(line[:cut] + "\n")
			line = line[cut:]
		}
		if current.Len()+len(line) > limit {
			flush()
		}
		current.WriteString(line + "\n")
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "```") {
			if fence == "" {
				fence = trimmed
			} else {
				fence = ""
			}
		}
	}
	fence = ""
	flush()
	return parts
}
