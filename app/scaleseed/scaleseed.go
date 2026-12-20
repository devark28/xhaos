// Package scaleseed fills a database with a realistic, large workspace: many
// agents with long histories (some compacted), memories, channels, boards,
// secrets with grants, usage rows, skills and nodes. It exists to measure and
// guard the first page load (see cmd/scaleseed and backend's first-load
// budget test). Every name and text in it is made up.
package scaleseed

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// Scale says how much to seed. Default is about the live server's size.
type Scale struct {
	Agents        int // all agents, subagents included
	Terminated    int // how many of them are terminated
	MinEvents     int // transcript events (messages, tool states) per agent
	MaxEvents     int
	CompactedFrac float64 // share of agents whose history holds compactions
	Memories      int
	Channels      int
	MaxChannelMsg int
	Boards        int
	BoardElements int // per board, at most
	Secrets       int
	GrantsPerKey  int
	Skills        int
	Nodes         int
	Seed          int64
}

// Default is a workspace like the live one.
func Default() Scale {
	return Scale{Agents: 220, Terminated: 140, MinEvents: 60, MaxEvents: 1800, CompactedFrac: 0.35,
		Memories: 130, Channels: 50, MaxChannelMsg: 600, Boards: 6, BoardElements: 3000,
		Secrets: 80, GrantsPerKey: 14, Skills: 30, Nodes: 14, Seed: 1}
}

// Small is for quick tests.
func Small() Scale {
	s := Default()
	s.Agents, s.Terminated, s.MinEvents, s.MaxEvents = 24, 14, 30, 200
	s.Memories, s.Channels, s.MaxChannelMsg, s.Boards, s.BoardElements = 20, 8, 60, 2, 200
	s.Secrets, s.GrantsPerKey, s.Skills, s.Nodes = 10, 5, 6, 3
	return s
}

var words = strings.Fields(`the a of to and in is that for it as with was on be by this are from or an at not but have you which one all we can her has there been if more when will would who so no what up out about into than them only other new some could time these two may then do first any like my now over such our even most me made after also did many before must through back years where much your way well down should because each just those people how too little state good very make world still own see men work long get here between both life being under never day same another know while last might us great old year off come since against go came right used take three`)

type gen struct{ r *rand.Rand }

func (g gen) text(n int) string {
	var b strings.Builder
	for b.Len() < n {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(words[g.r.Intn(len(words))])
	}
	return b.String()
}

// between returns a number in [lo, hi], leaning low (long tails are rare).
func (g gen) between(lo, hi int) int {
	f := g.r.Float64()
	return lo + int(f*f*float64(hi-lo))
}

// Seed fills the workspace ws (it must exist, with every table migrated).
// It returns what it made, for the report.
func Seed(db *sql.DB, ws string, sc Scale) (string, error) {
	g := gen{rand.New(rand.NewSource(sc.Seed))}
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	stamp := func(back time.Duration) string { return sqlitedb.Stamp(now.Add(-back)) }
	tx, err := db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	ex := func(q string, args ...any) error {
		_, err := tx.Exec(q, args...)
		if err != nil {
			return fmt.Errorf("%s: %w", strings.Fields(q)[2], err)
		}
		return nil
	}

	// Projects and providers.
	var projects []int64
	for i := 1; i <= 5; i++ {
		res, err := tx.Exec(`INSERT INTO projects (workspace_id, name, path, created_at) VALUES (?, ?, ?, ?)`, ws, fmt.Sprintf("project-%d", i), fmt.Sprintf("/srv/seed/project-%d", i), stamp(900*time.Hour))
		if err != nil {
			return "", err
		}
		id, _ := res.LastInsertId()
		projects = append(projects, id)
	}
	models := map[string][]string{"anthropic": {"claude-opus-4", "claude-sonnet-4", "claude-haiku-4"}, "openai": {"gpt-5", "gpt-5-mini"}, "cli": {"sonnet", "opus"}}
	kinds := map[string]string{"anthropic": "anthropic", "openai": "openai", "cli": "claude-cli"}
	for id, ms := range models {
		raw, _ := json.Marshal(ms)
		if err := ex(`INSERT INTO providers (workspace_id, id, kind, name, base_url, models, key_sealed, key_hint, updated_at, context_tokens) VALUES (?, ?, ?, ?, '', ?, '', '', ?, 0)`, ws, id, kinds[id], strings.ToUpper(id[:1])+id[1:], string(raw), stamp(time.Hour)); err != nil {
			return "", err
		}
	}

	// Agents.
	statuses := make([]string, 0, sc.Agents)
	for i := 0; i < sc.Terminated; i++ {
		statuses = append(statuses, agent.StatusTerminated)
	}
	live := []string{agent.StatusComplete, agent.StatusIdle, agent.StatusIdle, agent.StatusComplete, agent.StatusAttention, agent.StatusPaused}
	for i := 0; len(statuses) < sc.Agents; i++ {
		statuses = append(statuses, live[i%len(live)])
	}
	g.r.Shuffle(len(statuses), func(i, j int) { statuses[i], statuses[j] = statuses[j], statuses[i] })
	var ids []int64
	var liveIDs []int64
	events, msgBytes := 0, int64(0)
	var seq int64
	appendEv := func(agentID int64, kind string, data any, at time.Time) error {
		ev, err := eventlog.Append(tx, ws, agentID, kind, data, at)
		seq = ev.Seq
		events++
		return err
	}
	for n := 0; n < sc.Agents; n++ {
		at := now.Add(-time.Duration(sc.Agents-n) * 3 * time.Hour)
		var parent any
		if n > 5 && g.r.Intn(10) == 0 {
			parent = ids[g.r.Intn(len(ids))]
		}
		res, err := tx.Exec(`INSERT INTO agents (workspace_id, parent_id, title, role, status, provider, model, access, review, commit_policy, created_at, project_id, title_auto)
			VALUES (?, ?, ?, '', ?, 'anthropic', 'claude-sonnet-4', 'rw', 'manual', 'review', ?, ?, 0)`,
			ws, parent, fmt.Sprintf("Task %d: %s", n+1, g.text(40)), statuses[n], sqlitedb.Stamp(at), projects[n%len(projects)])
		if err != nil {
			return "", err
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
		if statuses[n] != agent.StatusTerminated {
			liveIDs = append(liveIDs, id)
		}
		if err := appendEv(id, agent.EventCreated, map[string]any{"id": id, "title": "created"}, at); err != nil {
			return "", err
		}
		count := g.between(sc.MinEvents, sc.MaxEvents)
		compacted := g.r.Float64() < sc.CompactedFrac
		convo := 0
		pendingCall := ""
		for i := 0; i < count; i++ {
			at = at.Add(20 * time.Second)
			switch {
			case i == 0:
				err = appendEv(id, agent.EventMessage, agent.MessageData{From: agent.FromOwner, Body: g.text(200 + g.r.Intn(1200))}, at)
				convo++
			case compacted && i%350 == 349:
				err = appendEv(id, agent.EventMessage, agent.MessageData{From: agent.FromCompaction, Body: g.text(2500 + g.r.Intn(2500)), Covers: convo - 2, Seen: convo}, at)
			case i%9 == 0 && g.r.Intn(3) == 0:
				err = appendEv(id, agent.EventMessage, agent.MessageData{From: agent.FromOwner, Body: g.text(40 + g.r.Intn(400))}, at)
				convo++
			default:
				// An agent reply, its tool calls, their states and results.
				body := g.text(150 + g.between(0, 3000))
				callID := fmt.Sprintf("call_%d_%d", id, i)
				calls := []llm.ToolCall{{ID: callID, Name: "bash", Input: json.RawMessage(fmt.Sprintf(`{"command":%q}`, g.text(80)))}}
				raw, _ := json.Marshal(map[string]any{"role": "assistant", "content": []any{
					map[string]any{"type": "thinking", "thinking": g.text(1500 + g.r.Intn(2500)), "signature": g.text(400)},
					map[string]any{"type": "text", "text": body},
					map[string]any{"type": "tool_use", "id": callID, "name": "bash", "input": map[string]string{"command": g.text(80)}}}})
				if err = appendEv(id, agent.EventMessage, agent.MessageData{From: agent.FromAgent, Body: body, Provider: "anthropic", Raw: raw, Seen: convo, Calls: calls, Stop: "tool_use", Prefix: "p1", InputTokens: int64(20000 + g.r.Intn(80000))}, at); err != nil {
					return "", err
				}
				convo++
				td := agent.ToolData{CallID: callID, Name: "bash", Effect: "exec", Summary: g.text(60), Preview: g.text(g.r.Intn(300)), State: agent.ToolPending}
				if err = appendEv(id, agent.EventTool, td, at); err != nil {
					return "", err
				}
				td.State, td.By = agent.ToolAllowed, "policy"
				if err = appendEv(id, agent.EventTool, td, at); err != nil {
					return "", err
				}
				out := g.text(100 + g.between(0, 14000))
				td.State, td.Output = agent.ToolDone, out
				if err = appendEv(id, agent.EventTool, td, at); err != nil {
					return "", err
				}
				err = appendEv(id, agent.EventMessage, agent.MessageData{From: agent.FromTool, Results: []llm.ToolResult{{CallID: callID, Content: out}}}, at)
				i += 3
				msgBytes += int64(len(out))
			}
			if err != nil {
				return "", err
			}
		}
		// A waiting agent has a call to answer.
		if statuses[n] == agent.StatusAttention || statuses[n] == agent.StatusPaused {
			pendingCall = fmt.Sprintf("wait_%d", id)
			if err := appendEv(id, agent.EventTool, agent.ToolData{CallID: pendingCall, Name: "bash", Effect: "exec", Summary: "run a command", State: agent.ToolPending}, at); err != nil {
				return "", err
			}
		} else if statuses[n] != agent.StatusTerminated {
			if err := appendEv(id, agent.EventMessage, agent.MessageData{From: agent.FromAgent, Body: g.text(400)}, at); err != nil {
				return "", err
			}
		}
		if err := appendEv(id, agent.EventStatus, agent.StatusData{Status: statuses[n]}, at); err != nil {
			return "", err
		}
	}

	// Memories.
	for i := 0; i < sc.Memories; i++ {
		src := "user"
		if i%3 == 0 {
			src = fmt.Sprintf("agent %d", ids[g.r.Intn(len(ids))])
		}
		if err := ex(`INSERT INTO memories (workspace_id, content, source, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, ws, g.text(120+g.between(0, 4000)), src, stamp(time.Duration(i)*7*time.Hour), stamp(time.Duration(i)*7*time.Hour)); err != nil {
			return "", err
		}
	}

	// Channels.
	chanMsgs := 0
	for i := 0; i < sc.Channels; i++ {
		creator := liveIDs[g.r.Intn(len(liveIDs))]
		res, err := tx.Exec(`INSERT INTO channels (workspace_id, subject, creator_id, created_at) VALUES (?, ?, ?, ?)`, ws, "Channel "+g.text(30), creator, stamp(time.Duration(i+1)*20*time.Hour))
		if err != nil {
			return "", err
		}
		cid, _ := res.LastInsertId()
		members := []int64{creator}
		for m := 0; m < 1+g.r.Intn(5); m++ {
			members = append(members, ids[g.r.Intn(len(ids))])
		}
		for _, m := range members {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO channel_members (channel_id, agent_id) VALUES (?, ?)`, cid, m); err != nil {
				return "", err
			}
		}
		for m, total := 0, 20+g.r.Intn(sc.MaxChannelMsg); m < total; m++ {
			sender := members[g.r.Intn(len(members))]
			if err := ex(`INSERT INTO channel_messages (channel_id, sender_id, sender_name, body, created_at) VALUES (?, ?, '', ?, ?)`, cid, sender, g.text(80+g.between(0, 1500)), stamp(time.Duration(i)*time.Hour+time.Duration(total-m)*time.Minute)); err != nil {
				return "", err
			}
			chanMsgs++
		}
	}

	// Boards.
	boardEls := 0
	for i := 0; i < sc.Boards; i++ {
		res, err := tx.Exec(`INSERT INTO boards (workspace_id, name, app_state, created_at, updated_at) VALUES (?, ?, '{}', ?, ?)`, ws, fmt.Sprintf("Board %d", i+1), stamp(time.Duration(i+1)*50*time.Hour), stamp(time.Duration(i)*time.Hour))
		if err != nil {
			return "", err
		}
		bid, _ := res.LastInsertId()
		for e := 0; e < sc.BoardElements/2+g.r.Intn(sc.BoardElements/2+1); e++ {
			el, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("el%d", e), "type": "rectangle", "x": g.r.Intn(8000), "y": g.r.Intn(8000), "width": 120, "height": 60, "angle": 0,
				"strokeColor": "#1e1e1e", "backgroundColor": "transparent", "fillStyle": "solid", "strokeWidth": 2, "roughness": 1, "opacity": 100, "groupIds": []string{}, "seed": g.r.Intn(1 << 30),
				"version": 3, "versionNonce": g.r.Intn(1 << 30), "isDeleted": false, "boundElements": nil, "updated": 1, "link": nil, "locked": false, "text": g.text(30)})
			if err := ex(`INSERT INTO board_elements (board_id, element_id, version, version_nonce, data) VALUES (?, ?, 3, 1, ?)`, bid, fmt.Sprintf("el%d", e), string(el)); err != nil {
				return "", err
			}
			boardEls++
		}
	}

	// Secrets, with grants.
	for i := 0; i < sc.Secrets; i++ {
		name := fmt.Sprintf("SEED_SECRET_%03d", i)
		if err := ex(`INSERT INTO secrets (workspace_id, name, description, value, hosts, created_at, updated_at) VALUES (?, ?, ?, ?, '["example.com"]', ?, ?)`, ws, name, g.text(80), g.text(200), stamp(time.Hour), stamp(time.Hour)); err != nil {
			return "", err
		}
		for k := 0; k < sc.GrantsPerKey; k++ {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO secret_grants (workspace_id, name, agent_id, mode) VALUES (?, ?, ?, 'ask')`, ws, name, ids[g.r.Intn(len(ids))]); err != nil {
				return "", err
			}
		}
	}

	// Skills.
	for i := 0; i < sc.Skills; i++ {
		if err := ex(`INSERT INTO skills (workspace_id, name, description, enabled, prefix, size, files, sha, updated_at) VALUES (?, ?, ?, 1, '', 20000, 5, 'abc', ?)`, ws, fmt.Sprintf("skill-%02d", i), g.text(200), stamp(time.Hour)); err != nil {
			return "", err
		}
	}

	// Nodes with grants.
	for i := 0; i < sc.Nodes; i++ {
		res, err := tx.Exec(`INSERT INTO nodes (workspace_id, name, labels, public_key, facts, created_at, joined_at, last_seen) VALUES (?, ?, '["pi","arm"]', ?, ?, ?, ?, ?)`,
			ws, fmt.Sprintf("node-%02d", i), []byte("0123456789abcdef0123456789abcdef"), `{"os":"linux","arch":"arm64","cpus":4,"memory":8000000000}`, stamp(100*time.Hour), stamp(99*time.Hour), stamp(time.Minute))
		if err != nil {
			return "", err
		}
		nid, _ := res.LastInsertId()
		for k := 0; k < 12; k++ {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO node_grants (node_id, agent_id) VALUES (?, ?)`, nid, ids[g.r.Intn(len(ids))]); err != nil {
				return "", err
			}
		}
	}

	// Usage: one row per agent, model and purpose.
	usage := 0
	for _, id := range ids {
		for _, m := range []string{"claude-sonnet-4", "claude-haiku-4"} {
			for _, purpose := range []string{"turn", "compaction", "title"} {
				if err := ex(`INSERT INTO usage (workspace_id, agent_id, provider, kind, model, purpose, calls, input, cache_read, cache_write, output, updated_at) VALUES (?, ?, 'anthropic', 'anthropic', ?, ?, ?, ?, ?, ?, ?, ?)`,
					ws, id, m, purpose, 20+g.r.Intn(400), g.r.Intn(9e6), g.r.Intn(9e6), g.r.Intn(1e6), g.r.Intn(1e6), stamp(time.Hour)); err != nil {
					return "", err
				}
				usage++
			}
		}
	}
	// Workspace-level events (channel posts, memory and board changes), so
	// the event log holds more than transcripts.
	for i := 0; i < 2000; i++ {
		if err := appendEv(0, "channel.message", map[string]any{"channelId": 1 + i%sc.Channels, "body": g.text(200)}, now); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d agents (%d live), %d events (last seq %d), %d memories, %d channels (%d messages), %d boards (%d elements), %d secrets, %d skills, %d nodes, %d usage rows",
		len(ids), len(liveIDs), events, seq, sc.Memories, sc.Channels, chanMsgs, sc.Boards, boardEls, sc.Secrets, sc.Skills, sc.Nodes, usage), nil
}
