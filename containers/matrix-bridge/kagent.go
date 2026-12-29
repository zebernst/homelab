package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/errordetails"
)

// The kagent human-in-the-loop extension. These types mirror
// github.com/kagent-dev/kagent/go/api/a2a, which has no tagged releases.
const (
	hitlURI    = "https://kagent.dev/extensions/hitl/v1"
	thoughtKey = "kagent.dev/a2a/thought"

	kindApproval = "tool_approval_request"
	kindQuestion = "ask_user_request"
	kindURL      = "url_elicitation_request"
)

type hitlTool struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Args           map[string]any `json:"args"`
	URLElicitation *hitlURL       `json:"url_elicitation,omitempty"`
}

type hitlQuestion struct {
	Question string   `json:"question"`
	Choices  []string `json:"choices"`
	Multiple bool     `json:"multiple"`
}

type hitlURL struct {
	Server  string `json:"server"`
	Message string `json:"message"`
	URL     string `json:"url"`
}

// hitlRequest is any of the three requests, told apart by Type.
type hitlRequest struct {
	Type   string     `json:"type"`
	ID     string     `json:"id"`
	Hint   string     `json:"hint"`
	Tools  []hitlTool `json:"tools"`
	Nested *struct {
		SubagentName string     `json:"subagent_name"`
		Tools        []hitlTool `json:"tools"`
	} `json:"nested"`
	Questions []hitlQuestion `json:"questions"`
	hitlURL
}

// decides is what the answer must cover: a child agent's calls, if there are any.
func (r *hitlRequest) decides() []hitlTool {
	if r.Nested != nil {
		return r.Nested.Tools
	}
	return r.Tools
}

func hitlPayload(msg *a2a.Message) map[string]any {
	if msg == nil {
		return nil
	}
	raw, _ := msg.Metadata[hitlURI].(map[string]any)
	return raw
}

// parsePause reads what a paused task is waiting for. The key names this pause,
// so that an answer can't be applied to a later one.
func parsePause(task *a2a.Task) (req *hitlRequest, payload, key string, err error) {
	raw := hitlPayload(task.Status.Message)
	if raw == nil {
		return nil, "", "", errors.New("the agent paused without saying what it needs")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, "", "", err
	}
	req, err = decodeRequest(string(encoded))
	if err != nil {
		return nil, "", "", err
	}
	sum := sha256.Sum256(encoded)
	return req, string(encoded), hex.EncodeToString(sum[:8]), nil
}

func decodeRequest(payload string) (*hitlRequest, error) {
	req := &hitlRequest{}
	if err := json.Unmarshal([]byte(payload), req); err != nil {
		return nil, err
	}
	switch {
	case req.Type == kindApproval && len(req.decides()) > 0:
	case req.Type == kindQuestion && len(req.Questions) > 0:
	case req.Type == kindURL && req.URL != "":
	default:
		return nil, fmt.Errorf("the agent sent a %q request the bridge can't show", req.Type)
	}
	return req, nil
}

// response builds the owner's answer to a closed request.
func response(r *Request) (map[string]any, error) {
	req, err := decodeRequest(r.Payload)
	if err != nil {
		return nil, err
	}
	reason := "The owner said no. Don't retry this or work around it; ask what to do instead."
	if r.State == requestExpired {
		reason = "Nobody answered in time, which counts as no. Don't retry this until the owner writes again."
	}
	switch req.Type {
	case kindApproval:
		var approvals []map[string]any
		for _, tool := range req.decides() {
			approval := map[string]any{"id": tool.ID, "approved": r.State == requestApproved}
			if r.State != requestApproved {
				approval["rejection_reason"] = reason
			}
			approvals = append(approvals, approval)
		}
		return map[string]any{"type": "tool_approval_response", "approvals": approvals}, nil
	case kindURL:
		action := "decline"
		if r.State == requestApproved {
			action = "accept"
		}
		return map[string]any{"type": "url_elicitation_response", "id": req.ID, "action": action}, nil
	default:
		var given [][]string
		if err := json.Unmarshal([]byte(r.Answers), &given); err != nil {
			return nil, err
		}
		answers := make([]map[string]any, len(req.Questions))
		for i := range answers {
			answer := []string{"(no answer)"}
			if i < len(given) {
				answer = given[i]
			}
			answers[i] = map[string]any{"answer": answer}
		}
		return map[string]any{"type": "ask_user_response", "id": req.ID, "answers": answers}, nil
	}
}

// Agent talks to one kagent agent over A2A.
type Agent struct{ client *a2aclient.Client }

type agentTransport struct {
	tokenFile string
	next      http.RoundTripper
}

// RoundTrip reads the token each time, because Kubernetes replaces it hourly.
func (t agentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := os.ReadFile(t.tokenFile)
	if err != nil {
		return nil, err
	}
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("A2A-Extensions", hitlURI)
	return t.next.RoundTrip(req)
}

func newAgentClient(ctx context.Context, cfg Config) (*Agent, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	client, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{{
		URL:             strings.TrimRight(cfg.KagentURL, "/") + "/agents/" + cfg.KagentAgent,
		ProtocolBinding: a2a.TransportProtocolJSONRPC,
		ProtocolVersion: a2a.Version,
	}}, a2aclient.WithJSONRPCTransport(&http.Client{Transport: agentTransport{cfg.KagentToken, transport}}))
	if err != nil {
		return nil, fmt.Errorf("kagent client: %w", err)
	}
	return &Agent{client}, nil
}

func (a *Agent) Send(ctx context.Context, msg *a2a.Message) iter.Seq2[a2a.Event, error] {
	return a.client.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: msg})
}

func (a *Agent) Task(ctx context.Context, taskID string) (*a2a.Task, error) {
	return a.client.GetTask(ctx, &a2a.GetTaskRequest{ID: a2a.TaskID(taskID)})
}

func (a *Agent) Cancel(ctx context.Context, taskID string) error {
	_, err := a.client.CancelTask(ctx, &a2a.CancelTaskRequest{ID: a2a.TaskID(taskID)})
	return err
}

func openingMessage(messageID, contextID, text string) *a2a.Message {
	return &a2a.Message{ID: messageID, Role: a2a.MessageRoleUser, ContextID: contextID, Parts: a2a.ContentParts{a2a.NewTextPart(text)}}
}

func answerMessage(messageID, contextID, taskID string, payload map[string]any) *a2a.Message {
	return &a2a.Message{
		ID: messageID, Role: a2a.MessageRoleUser, ContextID: contextID, TaskID: a2a.TaskID(taskID),
		Extensions: []string{hitlURI}, Metadata: map[string]any{hitlURI: payload},
		Parts: a2a.ContentParts{a2a.NewTextPart("The owner answered.")},
	}
}

// notAccepted reports that kagent refused a message before acting on it, so
// sending it again is safe.
func notAccepted(err error) bool {
	var e *a2a.Error
	if !errors.As(err, &e) {
		return false
	}
	return slices.ContainsFunc(e.TypedDetails, func(d *errordetails.Typed) bool {
		encoded, _ := json.Marshal(d.Value["metadata"])
		return strings.Contains(string(encoded), `"KAGENT_SEND_NOT_ACCEPTED"`)
	})
}

func settled(task *a2a.Task) bool { return task.Status.State.Terminal() || paused(task) }

func paused(task *a2a.Task) bool {
	return task.Status.State == a2a.TaskStateInputRequired || task.Status.State == a2a.TaskStateAuthRequired
}

// answerText is what the agent said, without its reasoning or tool calls.
func answerText(parts a2a.ContentParts) string {
	var b strings.Builder
	for _, part := range parts {
		if thought, _ := part.Metadata[thoughtKey].(bool); !thought {
			b.WriteString(part.Text())
		}
	}
	return strings.TrimSpace(b.String())
}
