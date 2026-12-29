// Command matrix-bridge connects one Matrix room to one kagent agent.
//
// The room's main timeline is one agent session and every Matrix thread is its
// own. When the agent wants to use a tool that needs approval, the bridge shows
// the exact call in the room and waits for the owner's reaction.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"maunium.net/go/mautrix/id"
)

// Config is read from the environment.
type Config struct {
	HomeserverURL string
	ServerName    string
	Owner         id.UserID // the only person the bridge listens to
	ASToken       string    // logs the bot in; Tuwunel has no password login
	PickleKey     string    // encrypts the Matrix keys at rest
	BotLocalpart  string
	BotName       string
	KagentURL     string
	KagentAgent   string // namespace/name
	KagentToken   string // file holding a ServiceAccount token
	MCPToken      string
	DataDir       string
	Listen        string

	MaxActive       int
	MaxTasksPerHour int
	ApprovalTTL     time.Duration
	TurnTimeout     time.Duration

	// AlwaysAllow maps a tool to the argument naming what it acts on. Only these
	// tools can ever get an "always allow" rule, and a rule covers one value of
	// that argument. Every other tool asks each time.
	AlwaysAllow map[string]string
}

func loadConfig() (Config, error) {
	var errs []error
	need := func(key string) string {
		v := os.Getenv(key)
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", key))
		}
		return v
	}
	opt := func(key, def string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		return def
	}
	number := func(key string, def int) int {
		n, err := strconv.Atoi(opt(key, strconv.Itoa(def)))
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("%s must be a positive number", key))
		}
		return n
	}
	duration := func(key string, def time.Duration) time.Duration {
		d, err := time.ParseDuration(opt(key, def.String()))
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("%s must be a positive duration", key))
		}
		return d
	}
	c := Config{
		HomeserverURL:   need("HOMESERVER_URL"),
		ServerName:      need("SERVER_NAME"),
		Owner:           id.UserID(need("OWNER")),
		ASToken:         need("AS_TOKEN"),
		PickleKey:       need("PICKLE_KEY"),
		BotLocalpart:    opt("BOT_LOCALPART", "juno"),
		BotName:         opt("BOT_NAME", "Juno (AI agent)"),
		KagentURL:       need("KAGENT_URL"),
		KagentAgent:     need("KAGENT_AGENT"),
		KagentToken:     need("KAGENT_TOKEN_FILE"),
		MCPToken:        need("MCP_TOKEN"),
		DataDir:         opt("DATA_DIR", "/data"),
		Listen:          opt("LISTEN", ":8080"),
		MaxActive:       number("MAX_ACTIVE", 2),
		MaxTasksPerHour: number("MAX_TASKS_PER_HOUR", 10),
		ApprovalTTL:     duration("APPROVAL_TTL", 12*time.Hour),
		TurnTimeout:     duration("TURN_TIMEOUT", time.Hour),
	}
	if raw := os.Getenv("ALWAYS_ALLOW"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.AlwaysAllow); err != nil {
			errs = append(errs, fmt.Errorf("ALWAYS_ALLOW must be a JSON object of tool to argument name: %w", err))
		}
	}
	if _, _, err := c.Owner.Parse(); c.Owner != "" && err != nil {
		errs = append(errs, fmt.Errorf("OWNER must be a full Matrix ID: %w", err))
	}
	return c, errors.Join(errs...)
}

func run(ctx context.Context, cfg Config) error {
	store, err := openStore(filepath.Join(cfg.DataDir, "bridge.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	agent, err := newAgentClient(ctx, cfg)
	if err != nil {
		return err
	}
	room, err := newMatrixRoom(ctx, cfg, store)
	if err != nil {
		return fmt.Errorf("matrix: %w", err)
	}
	defer room.Close()

	bridge := newBridge(ctx, cfg, store, agent, room)
	room.OnMessage, room.OnReaction, room.OnUndecryptable = bridge.HandleMessage, bridge.HandleReaction, bridge.HandleUndecryptable

	mux := http.NewServeMux()
	mux.Handle("/mcp", bridge.MCPHandler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if since := time.Since(room.LastSync()); since > 3*time.Minute {
			http.Error(w, "no Matrix sync for "+since.Round(time.Second).String(), http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	server := &http.Server{Addr: cfg.Listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	failed := make(chan error, 2)
	go func() { failed <- server.ListenAndServe() }()
	go func() { failed <- room.Sync(ctx) }()
	bridge.Start()
	slog.Info("bridge is running", "room", room.ID, "agent", cfg.KagentAgent)

	select {
	case <-ctx.Done():
		err = nil
	case err = <-failed:
	}
	stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(stop)
	bridge.Wait(5 * time.Second)
	return err
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg); err != nil && ctx.Err() == nil {
		slog.Error("bridge stopped", "error", err)
		os.Exit(1)
	}
}
