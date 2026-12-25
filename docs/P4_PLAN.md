# P4: agent interface

Status: local stage built 2026-12-17; not yet tried with a real assistant.

An assistant connected to HCI can draft, preview and ask for publication. Only the owner, signed in to the editor,
can publish.

## Local stage (this work)

| Part | Decision |
|---|---|
| Agent credential | Static token with actor type `agent` and scopes `read`, `draft`, `request_publish` |
| Enforcement | Agents may call only routes on an allow list; the publishing service also refuses them |
| Approval | A publication request pins one revision and one destination. It is decided only in the editor; the API has no approve route |
| Stale requests | Approval is refused when the post changed after the request |
| Review | The agent may attach its review notes; the editor shows them as the agent's words |
| MCP | `cmd/mcp`, stdio, a client of the REST API, loopback addresses only |

## Not in this stage

- Remote MCP server and OAuth sign-in. Built later: see [Assistants](GUIDE.md#assistants) and DECISIONS 205 to 209.
- Connected-apps page and token revocation in the interface: remove the token and restart.
- Approval alerts by email or chat (channel not chosen).
- Agents cannot upload pictures.

## Connecting an assistant (local, Compose)

1. Add an agent token to `deploy/compose/.env` (generate one, do not share it):

   ```bash
   echo "HCI_AGENT_TOKEN=$(openssl rand -hex 24)" >> deploy/compose/.env
   ```

2. Rebuild:

   ```bash
   docker compose -f deploy/compose/docker-compose.yml -f deploy/compose/docker-compose.build.yml --profile admin up -d --build
   ```

3. Build the connector:

   ```bash
   go build -o bin/hci-mcp ./cmd/mcp
   ```

4. Register it, for Claude Code:

   ```bash
   claude mcp add hci --env HCI_AGENT_TOKEN="$(grep '^HCI_AGENT_TOKEN=' deploy/compose/.env | cut -d= -f2)" -- "$PWD/bin/hci-mcp"
   ```

Ask the assistant to draft a post and request publication, then open **Approvals** in the editor (port 8082).
