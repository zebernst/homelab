# matrix-bridge

Lets you chat with one kagent agent from Matrix. It signs in to Matrix as the agent's own bot account, opens one encrypted room with you, and passes messages between that room and kagent.

It contains no AI. It decides where a message goes, shows what the agent says, and stands between the agent and any tool that needs your approval.

```mermaid
flowchart LR
  you["You (Element)"] <-->|encrypted room| tuwunel["Tuwunel"]
  tuwunel <--> bridge["matrix-bridge"]
  bridge -->|messages and approvals| kagent
  kagent --> agent["Agent session"]
  agent -->|start_task| bridge
  bridge --- db[("SQLite on /data")]
```

## Using it

| In the room | What happens |
| --- | --- |
| Write in the main chat | Continues the one long-running conversation |
| Start a thread on a message | Opens a side conversation with its own memory. It gets the text of the message it started from |
| React ✅ or ❌ to a card | Allows or refuses the tool call on it |
| React ♾️ to a card | Allows it and stops asking for that tool on that target. Only offered for tools in `ALWAYS_ALLOW` |
| React with a number, or type | Answers a question from the agent |
| `!stop` | Stops the work in this conversation and drops its queued messages |
| `!new` | Forgets this conversation and starts over |
| `!rules`, `!forget 2` | Lists the always-allow rules, deletes rule 2 |
| `!help` | Shows this in the room |

Edits, images and files don't reach the agent.

## What happens to a message

A message and everything the agent does with it is called a **turn**. Each conversation runs its turns one at a time, in order. Different conversations run side by side, up to `MAX_ACTIVE`.

1. The message arrives and is decrypted. Anything not from `OWNER`, or not encrypted, is ignored.
2. It is saved as a `queued` turn in SQLite, so a restart can't lose it from there on.
3. It goes to kagent, which creates a task. The turn becomes `sent`.
4. Each finished piece of text from the agent is posted right away. Its reasoning and tool calls are not.
5. If the agent needs something from you, the turn becomes `waiting` and a card appears.
6. When the task ends, the turn is `done` and the next one starts.

After a restart, the bridge asks kagent how each unfinished turn stands and continues from there. Every message has a fixed ID derived from its cause, so sending it again doesn't run the agent or post a reply twice.

## Approvals

kagent decides which tools need approval, from `requireApproval` in the agent's template. The bridge shows the request and returns the answer.

- The card is built from the real tool name and arguments. The agent's own description is not on it.
- Hidden and text-reversing characters are spelled out, so a card can't look different from what will run.
- A call too long to show in full is refused.
- The first answer counts. No answer within `APPROVAL_TTL` means no.
- Only the reaction on the card counts. Typing "yes" doesn't approve anything.
- A rule covers one tool on one target, such as `light_on` for `kitchen`. The agent can't create rules, and a tool missing from `ALWAYS_ALLOW` can never have one.

While a card waits, its conversation is paused and new messages in it are queued. Threads keep working.

## Side tasks

The bridge offers the agent one tool, `start_task`, over MCP at `/mcp`. It opens a new thread with its own session and the instructions the agent wrote. When the task finishes, the main chat gets a short notice, and the agent gets the outcome along with your next message there. `MAX_TASKS_PER_HOUR` limits how many it can start.

## Encryption

- The room is encrypted when it is created, and the bridge refuses to post if it isn't.
- Reactions are not encrypted, because that is how Matrix apps send them. The homeserver sees the emoji, not the card.
- The bot signs its own device, so clients don't warn about it.
- Its keys are in `/data/crypto.db`, locked with `PICKLE_KEY`. If the volume is lost, the bot gets a new device in the same room, but its conversations, waiting cards and rules are gone.

## The code

| File | What it does |
| --- | --- |
| `main.go` | Reads the settings, connects the parts, serves `/healthz` and `/mcp` |
| `matrix.go` | Everything Matrix: signing in, encryption, the room, sending, and how text and cards look |
| `kagent.go` | Everything kagent: sending messages, reading tasks, and the format of approval requests and answers |
| `bridge.go` | The logic in between: commands, cards, rules, and running turns |
| `mcp.go` | The `start_task` tool |
| `store.go` | The SQLite tables and queries |
| `harness_test.go` | Test setup: a real Tuwunel, a stand-in for kagent, and an encrypted Matrix client playing you |
| `bridge_test.go` | The tests, one per behavior above |

To follow one message through the code, start at `HandleMessage` in `bridge.go`, which saves the turn. Then read `step`, which runs it: `drive` talks to kagent, `finish` posts the result, and `pause` makes the card. `HandleReaction` is where your answer comes in.

## Settings

All are environment variables.

| Name | Default | Meaning |
| --- | --- | --- |
| `HOMESERVER_URL` | required | Where to reach Tuwunel |
| `SERVER_NAME` | required | The part after the colon in Matrix IDs |
| `OWNER` | required | The only Matrix ID the bridge listens to |
| `AS_TOKEN` | required | Signs the bot in. Same value as in Tuwunel's appservice registration |
| `PICKLE_KEY` | required | Locks the bot's Matrix keys. Don't change it |
| `KAGENT_URL` | required | Where to reach the kagent controller |
| `KAGENT_AGENT` | required | The agent, as `namespace/name` |
| `KAGENT_TOKEN_FILE` | required | ServiceAccount token with audience `kagent-invocation` |
| `MCP_TOKEN` | required | What the agent must present to use `start_task` |
| `BOT_LOCALPART` | `juno` | The bot's Matrix username, also the room's alias |
| `BOT_NAME` | `Juno (AI agent)` | The bot's display name |
| `ALWAYS_ALLOW` | none | Tools that may get an ♾️ rule, as `{"light_on": "room"}`: tool, then the argument that names the target |
| `APPROVAL_TTL` | `12h` | How long a card waits before it counts as no |
| `MAX_ACTIVE` | `2` | Turns that may run at once |
| `MAX_TASKS_PER_HOUR` | `10` | Side tasks the agent may start |
| `TURN_TIMEOUT` | `1h` | When to give up on a turn, not counting the wait for an answer |
| `DATA_DIR` | `/data` | Where the two SQLite files go |
| `LISTEN` | `:8080` | Address for `/healthz` and `/mcp` |

## Tests

The image build runs them, so a failing test means no image. To run them yourself, point `TUWUNEL_BIN` at a Tuwunel binary. Without it, only the few tests that need no homeserver run.

```bash
TUWUNEL_BIN=/path/to/tuwunel go test -race ./...
```

After a change, raise `VERSION` in `docker-bake.hcl`.
