package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"maunium.net/go/mautrix/format"
)

type startTaskInput struct {
	Title        string `json:"title" jsonschema:"a short title for the task, at most 80 characters"`
	Instructions string `json:"instructions" jsonschema:"everything the task needs to know; it can't see this conversation"`
}

// MCPHandler serves the one tool the agent gets from the bridge.
func (b *Bridge) MCPHandler() http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "matrix-bridge", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name: "start_task",
		Description: "Start a side task in its own thread, with a separate session that works in parallel. " +
			"Use it for work that would take long or fill this conversation. The owner sees the thread. " +
			"You get a note with the outcome in the main conversation once it finishes, so don't wait for it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in startTaskInput) (*mcp.CallToolResult, any, error) {
		if err := b.StartTask(ctx, in.Title, in.Instructions); err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Started in its own thread. You'll get a note when it finishes."}}}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	want := []byte("Bearer " + b.cfg.MCPToken)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		handler.ServeHTTP(w, r)
	})
}

// StartTask opens a thread and gives it its own agent session.
func (b *Bridge) StartTask(ctx context.Context, title, instructions string) error {
	title, instructions = strings.Join(strings.Fields(title), " "), strings.TrimSpace(instructions)
	if title == "" || len([]rune(title)) > 80 {
		return errors.New("the title must have 1 to 80 characters")
	}
	if instructions == "" || len(instructions) > maxMessage {
		return fmt.Errorf("the instructions must have 1 to %d characters", maxMessage)
	}
	b.taskLimit.Lock()
	defer b.taskLimit.Unlock()
	recent, err := b.store.AgentTasksSince(time.Now().Add(-time.Hour))
	if err != nil {
		return errors.New("the bridge could not start the task")
	}
	if recent >= b.cfg.MaxTasksPerHour {
		return fmt.Errorf("only %d side tasks may start per hour; do the work here or ask the owner", b.cfg.MaxTasksPerHour)
	}
	root, err := b.room.Send(ctx, "", "", markdown("🧵 **"+format.EscapeMarkdown(title)+"**\n\n"+instructions))
	if err != nil {
		return errors.New("the bridge could not post the thread")
	}
	key := root.String()
	if err := b.store.AddConversation(key, title, true); err != nil {
		return errors.New("the bridge could not start the task")
	}
	text := "[Side task started by you in the main conversation, not typed by the owner. Title: " + title + "]\n\n" + instructions
	if err := b.store.AddTurn(key, "task:"+key, text, messageID("task:"+key)); err != nil {
		return errors.New("the bridge could not start the task")
	}
	b.kick(key)
	return nil
}
