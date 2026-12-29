package main

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

const mainConversation = "main"

const schema = `
CREATE TABLE IF NOT EXISTS kv (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS seen (event_id TEXT PRIMARY KEY, at INTEGER NOT NULL);
-- key is "main" or the event that started the Matrix thread
CREATE TABLE IF NOT EXISTS conversations (
  key TEXT PRIMARY KEY,
  context_id TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  by_agent INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS turns (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  conversation TEXT NOT NULL,
  event_id TEXT NOT NULL UNIQUE,
  text TEXT NOT NULL,
  message_id TEXT NOT NULL,
  task_id TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'queued'
);
CREATE INDEX IF NOT EXISTS turns_open ON turns (conversation, id) WHERE state != 'done';
CREATE TABLE IF NOT EXISTS requests (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  turn_id INTEGER NOT NULL,
  conversation TEXT NOT NULL,
  pause TEXT NOT NULL,
  kind TEXT NOT NULL,
  payload TEXT NOT NULL,
  answers TEXT NOT NULL DEFAULT '[]',
  card TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'open',
  expires_at INTEGER NOT NULL,
  hinted INTEGER NOT NULL DEFAULT 0,
  UNIQUE (turn_id, pause)
);
CREATE TABLE IF NOT EXISTS posted (task_id TEXT, artifact_id TEXT, PRIMARY KEY (task_id, artifact_id));
CREATE TABLE IF NOT EXISTS rules (
  id INTEGER PRIMARY KEY AUTOINCREMENT, tool TEXT NOT NULL, target TEXT NOT NULL, UNIQUE (tool, target)
);
-- what the main conversation should hear about with its next message
CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY AUTOINCREMENT, text TEXT NOT NULL);
`

const (
	turnQueued  = "queued"  // not known to have reached kagent
	turnSent    = "sent"    // kagent has a task for it
	turnWaiting = "waiting" // paused on a request
	turnDone    = "done"
)

// Request states. Open is the only one that can change, and it changes once.
const (
	requestOpen     = "open"
	requestApproved = "approved"
	requestDenied   = "denied"
	requestAnswered = "answered"
	requestExpired  = "expired"
	requestStopped  = "stopped"
)

type Store struct{ db *sql.DB }

type Conversation struct {
	Key, ContextID, Title string
	ByAgent               bool
}

type Turn struct {
	ID                                                    int64
	Conversation, EventID, Text, MessageID, TaskID, State string
}

type Request struct {
	ID, TurnID                                               int64
	Conversation, Pause, Kind, Payload, Answers, Card, State string
	ExpiresAt                                                time.Time
	Hinted                                                   bool
}

type Rule struct {
	ID           int64
	Tool, Target string
}

func openStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite3", "file:"+path+"?_journal_mode=WAL&_busy_timeout=5000&_txlock=immediate&_synchronous=FULL")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) exec(query string, args ...any) (changed bool, err error) {
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) Get(key string) (value string, err error) {
	err = s.db.QueryRow(`SELECT value FROM kv WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return
}

func (s *Store) Set(key, value string) error {
	_, err := s.exec(`INSERT INTO kv VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// FirstSight records an event and reports whether it is new.
func (s *Store) FirstSight(eventID string) (bool, error) {
	return s.exec(`INSERT OR IGNORE INTO seen VALUES (?, ?)`, eventID, time.Now().Unix())
}

func (s *Store) Conversation(key string) (*Conversation, error) {
	c := &Conversation{}
	err := s.db.QueryRow(`SELECT key, context_id, title, by_agent FROM conversations WHERE key = ?`, key).
		Scan(&c.Key, &c.ContextID, &c.Title, &c.ByAgent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

func (s *Store) AddConversation(key, title string, byAgent bool) error {
	_, err := s.exec(`INSERT OR IGNORE INTO conversations (key, title, by_agent, created_at) VALUES (?, ?, ?, ?)`,
		key, title, byAgent, time.Now().Unix())
	return err
}

func (s *Store) SetContext(key, contextID string) error {
	_, err := s.exec(`UPDATE conversations SET context_id = ? WHERE key = ?`, contextID, key)
	return err
}

// SetTurnContext remembers the agent session a turn runs in, unless the turn was
// stopped: "!new" must not be undone by a late event.
func (s *Store) SetTurnContext(turnID int64, contextID string) error {
	_, err := s.exec(`UPDATE conversations SET context_id = ? WHERE key = (SELECT conversation FROM turns WHERE id = ? AND state != 'done')`, contextID, turnID)
	return err
}

func (s *Store) AgentTasksSince(t time.Time) (n int, err error) {
	err = s.db.QueryRow(`SELECT count(*) FROM conversations WHERE by_agent AND created_at >= ?`, t.Unix()).Scan(&n)
	return
}

func (s *Store) AddTurn(conversation, eventID, text, messageID string) error {
	_, err := s.exec(`INSERT OR IGNORE INTO turns (conversation, event_id, text, message_id) VALUES (?, ?, ?, ?)`,
		conversation, eventID, text, messageID)
	return err
}

const turnColumns = `id, conversation, event_id, text, message_id, task_id, state`

func scanTurn(row *sql.Row) (*Turn, error) {
	t := &Turn{}
	err := row.Scan(&t.ID, &t.Conversation, &t.EventID, &t.Text, &t.MessageID, &t.TaskID, &t.State)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// NextTurn is the oldest unfinished turn of a conversation.
func (s *Store) NextTurn(conversation string) (*Turn, error) {
	return scanTurn(s.db.QueryRow(`SELECT `+turnColumns+` FROM turns WHERE conversation = ? AND state != 'done' ORDER BY id LIMIT 1`, conversation))
}

func (s *Store) Turn(id int64) (*Turn, error) {
	return scanTurn(s.db.QueryRow(`SELECT `+turnColumns+` FROM turns WHERE id = ?`, id))
}

func (s *Store) BusyConversations() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT conversation FROM turns WHERE state != 'done'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// SetTurnTask records the task kagent made for a turn. A stopped turn keeps its
// state, so that a late event can't bring it back.
func (s *Store) SetTurnTask(id int64, taskID string) error {
	_, err := s.exec(`UPDATE turns SET task_id = ?, state = CASE state WHEN 'done' THEN 'done' ELSE 'sent' END WHERE id = ?`, taskID, id)
	return err
}

func (s *Store) SetTurnState(id int64, state string) error {
	_, err := s.exec(`UPDATE turns SET state = ? WHERE id = ? AND state != 'done'`, state, id)
	return err
}

func (s *Store) SetTurnMessage(id int64, messageID string) error {
	_, err := s.exec(`UPDATE turns SET message_id = ? WHERE id = ?`, messageID, id)
	return err
}

// StopTurns finishes every open turn of a conversation and drops its requests.
func (s *Store) StopTurns(conversation string) (stopped bool, err error) {
	if _, err = s.exec(`UPDATE requests SET state = 'stopped' WHERE conversation = ? AND state = 'open'`, conversation); err != nil {
		return false, err
	}
	return s.exec(`UPDATE turns SET state = 'done' WHERE conversation = ? AND state != 'done'`, conversation)
}

const requestColumns = `id, turn_id, conversation, pause, kind, payload, answers, card, state, expires_at, hinted`

func scanRequest(scan func(...any) error) (*Request, error) {
	r := &Request{}
	var expires int64
	err := scan(&r.ID, &r.TurnID, &r.Conversation, &r.Pause, &r.Kind, &r.Payload, &r.Answers, &r.Card, &r.State, &expires, &r.Hinted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	r.ExpiresAt = time.Unix(expires, 0)
	return r, err
}

// AddRequest stores a pause once and returns it, also when it was there before.
func (s *Store) AddRequest(r Request) (*Request, error) {
	if _, err := s.exec(`INSERT OR IGNORE INTO requests (turn_id, conversation, pause, kind, payload, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		r.TurnID, r.Conversation, r.Pause, r.Kind, r.Payload, r.ExpiresAt.Unix()); err != nil {
		return nil, err
	}
	return scanRequest(s.db.QueryRow(`SELECT `+requestColumns+` FROM requests WHERE turn_id = ? AND pause = ?`, r.TurnID, r.Pause).Scan)
}

// LatestRequest is the newest request of a turn.
func (s *Store) LatestRequest(turnID int64) (*Request, error) {
	return scanRequest(s.db.QueryRow(`SELECT `+requestColumns+` FROM requests WHERE turn_id = ? ORDER BY id DESC LIMIT 1`, turnID).Scan)
}

func (s *Store) OpenRequestByCard(card string) (*Request, error) {
	return scanRequest(s.db.QueryRow(`SELECT `+requestColumns+` FROM requests WHERE card = ? AND state = 'open'`, card).Scan)
}

func (s *Store) OpenRequestIn(conversation string) (*Request, error) {
	return scanRequest(s.db.QueryRow(`SELECT `+requestColumns+` FROM requests WHERE conversation = ? AND state = 'open' ORDER BY id DESC LIMIT 1`, conversation).Scan)
}

func (s *Store) OpenRequests() ([]*Request, error) {
	rows, err := s.db.Query(`SELECT ` + requestColumns + ` FROM requests WHERE state = 'open'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []*Request
	for rows.Next() {
		r, err := scanRequest(rows.Scan)
		if err != nil {
			return nil, err
		}
		all = append(all, r)
	}
	return all, rows.Err()
}

func (s *Store) SetCard(id int64, card string) error {
	_, err := s.exec(`UPDATE requests SET card = ? WHERE id = ?`, card, id)
	return err
}

// SaveAnswer replaces the answers so far, if they are still what the caller saw.
func (s *Store) SaveAnswer(id int64, before, after string) (bool, error) {
	return s.exec(`UPDATE requests SET answers = ?, card = '' WHERE id = ? AND answers = ? AND state = 'open'`, after, id, before)
}

func (s *Store) MarkHinted(id int64) (bool, error) {
	return s.exec(`UPDATE requests SET hinted = 1 WHERE id = ? AND hinted = 0`, id)
}

// Decide closes an open request. The first decision wins, and an approval that
// comes after the deadline does not count.
func (s *Store) Decide(id int64, state string) (bool, error) {
	if state == requestExpired {
		return s.exec(`UPDATE requests SET state = ? WHERE id = ? AND state = 'open'`, state, id)
	}
	return s.exec(`UPDATE requests SET state = ? WHERE id = ? AND state = 'open' AND expires_at > ?`, state, id, time.Now().Unix())
}

func (s *Store) WasPosted(taskID, artifactID string) (yes bool, err error) {
	err = s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM posted WHERE task_id = ? AND artifact_id = ?)`, taskID, artifactID).Scan(&yes)
	return
}

func (s *Store) AnyPosted(taskID string) (yes bool, err error) {
	err = s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM posted WHERE task_id = ?)`, taskID).Scan(&yes)
	return
}

func (s *Store) MarkPosted(taskID, artifactID string) error {
	_, err := s.exec(`INSERT OR IGNORE INTO posted VALUES (?, ?)`, taskID, artifactID)
	return err
}

func (s *Store) AddRule(tool, target string) error {
	_, err := s.exec(`INSERT OR IGNORE INTO rules (tool, target) VALUES (?, ?)`, tool, target)
	return err
}

func (s *Store) DeleteRule(id int64) (bool, error) {
	return s.exec(`DELETE FROM rules WHERE id = ?`, id)
}

func (s *Store) Rules() ([]Rule, error) {
	rows, err := s.db.Query(`SELECT id, tool, target FROM rules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Rule
	for rows.Next() {
		var r Rule
		if err := rows.Scan(&r.ID, &r.Tool, &r.Target); err != nil {
			return nil, err
		}
		all = append(all, r)
	}
	return all, rows.Err()
}

func (s *Store) AddNote(text string) error {
	_, err := s.exec(`INSERT INTO notes (text) VALUES (?)`, text)
	return err
}

// AddMainTurn queues a message for the main conversation, with the waiting
// notes in front of it. The notes are used up in the same step.
func (s *Store) AddMainTurn(eventID, text, messageID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var notes sql.NullString
	if err := tx.QueryRow(`SELECT group_concat(text, char(10)) FROM (SELECT text FROM notes ORDER BY id)`).Scan(&notes); err != nil {
		return err
	}
	if notes.String != "" {
		text = "[From the chat bridge, not typed by the owner]\n" + notes.String + "\n[End of bridge notes. The owner's message follows.]\n\n" + text
	}
	if _, err := tx.Exec(`DELETE FROM notes`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO turns (conversation, event_id, text, message_id) VALUES (?, ?, ?, ?)`,
		mainConversation, eventID, text, messageID); err != nil {
		return err
	}
	return tx.Commit()
}
