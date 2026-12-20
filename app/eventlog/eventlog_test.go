package eventlog_test

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/workspace"
)

func openDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(dir, "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := eventlog.Migrate(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { eventlog.Close(db); db.Close() })
	return db
}

func appendOne(t *testing.T, db *sql.DB, agentID int64, kind string, data any, commit bool) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eventlog.Append(tx, workspace.DefaultID, agentID, kind, data, time.Now()); err != nil {
		t.Fatal(err)
	}
	if commit {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	} else {
		tx.Rollback()
	}
}

// Agent events go to the agent's JSON Lines file, one self-describing line
// each; SQLite keeps the index. Workspace events stay inline.
func TestAgentEventsLiveInJSONLFiles(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	appendOne(t, db, 7, "agent.message", map[string]string{"body": "hello"}, true)
	appendOne(t, db, 7, "agent.message", map[string]string{"body": "rolled back"}, false)
	appendOne(t, db, 7, "agent.tool", map[string]string{"output": strings.Repeat("x", 50_000)}, true)
	appendOne(t, db, 0, "memory.saved", map[string]string{"content": "inline"}, true)

	var stored string
	db.QueryRow(`SELECT data FROM events WHERE seq = 1`).Scan(&stored)
	if stored != "" {
		t.Fatalf("agent event body in SQLite: %q", stored)
	}
	db.QueryRow(`SELECT data FROM events WHERE kind = 'memory.saved'`).Scan(&stored)
	if !strings.Contains(stored, "inline") {
		t.Fatalf("workspace event not inline: %q", stored)
	}

	// The file reads on its own: seq, kind, agent and data on every line.
	f, err := os.Open(filepath.Join(dir, "transcripts", workspace.DefaultID, "7.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l map[string]any
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("not JSON Lines: %v", err)
		}
		lines = append(lines, l)
	}
	if len(lines) != 3 || lines[0]["kind"] != "agent.message" || lines[0]["seq"].(float64) != 1 {
		t.Fatalf("lines = %v", len(lines))
	}

	// The index decides: the rolled-back line is in the file, not in the log.
	events, err := eventlog.List(db, workspace.DefaultID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || !strings.Contains(string(events[0].Data), "hello") || len(events[1].Data) < 50_000 || events[1].Seq != 2 {
		t.Fatalf("events = %d", len(events))
	}
	for _, e := range events {
		if strings.Contains(string(e.Data), "rolled back") {
			t.Fatal("a rolled-back event was listed")
		}
	}
	if got, _ := eventlog.ListAgent(db, workspace.DefaultID, 7, "agent.tool"); len(got) != 1 {
		t.Fatalf("ListAgent = %d", len(got))
	}
}

// Rows written before transcript files keep reading; a missing file shows
// as a lost body instead of hiding the whole log.
func TestOlderRowsAndMissingFiles(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	db.Exec(`INSERT INTO events (workspace_id, seq, at, agent_id, kind, data) VALUES (?, 1, ?, 3, 'agent.message', '{"body":"old"}')`, workspace.DefaultID, sqlitedb.Stamp(time.Now()))
	appendOne(t, db, 4, "agent.message", map[string]string{"body": "new"}, true)
	eventlog.Close(db)
	if err := os.Remove(filepath.Join(dir, "transcripts", workspace.DefaultID, "4.jsonl")); err != nil {
		t.Fatal(err)
	}
	events, err := eventlog.List(db, workspace.DefaultID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || !strings.Contains(string(events[0].Data), "old") || string(events[1].Data) != `{"lost":true}` {
		t.Fatalf("events = %s / %s", events[0].Data, events[1].Data)
	}
	if _, err := os.Stat(filepath.Join(dir, "transcripts", workspace.DefaultID, "4.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reading recreated the file (%v)", err)
	}
}

// A line's data is cut out of the line as it is: whatever it holds (text that
// looks like the line's own keys, escapes, non-ASCII, markup) comes back
// exactly as Append returned it.
func TestFileReadsReturnTheDataAsWritten(t *testing.T) {
	db := openDB(t, t.TempDir())
	bodies := []any{
		map[string]string{"output": `a,"data":{"x":1}}` + "\n}\n"},
		map[string]string{"output": "tab\t quote\" back\\ é 日本 <b>&amp;</b>  "},
		[]int{1, 2, 3},
		"plain string",
		map[string]any{"nested": map[string]any{"data": map[string]string{"data": "}"}}},
	}
	var want []string
	for _, b := range bodies {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		e, err := eventlog.Append(tx, workspace.DefaultID, 3, "agent.tool", b, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		want = append(want, string(e.Data))
	}
	got, err := eventlog.ListAgent(db, workspace.DefaultID, 3, "agent.tool")
	if err != nil || len(got) != len(bodies) {
		t.Fatalf("%d events, %v", len(got), err)
	}
	for i, e := range got {
		if string(e.Data) != want[i] {
			t.Errorf("event %d: got %s, want %s", i, e.Data, want[i])
		}
	}
}

// Latest reads each agent's last events of the kinds asked, one more than the
// limit when there are older ones, all in seq order.
func TestLatestPerAgent(t *testing.T) {
	db := openDB(t, t.TempDir())
	for i := range 10 {
		for _, agent := range []int64{1, 2} {
			kind := "agent.message"
			if i%4 == 3 {
				kind = "agent.status"
			}
			appendOne(t, db, agent, kind, map[string]int{"i": i}, true)
		}
	}
	got, err := eventlog.Latest(db, workspace.DefaultID, []int64{1, 2}, []string{"agent.message"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 { // 4 per agent: the last 3 and the one marking older ones
		t.Fatalf("%d events", len(got))
	}
	for i, e := range got {
		if e.Kind != "agent.message" || (i > 0 && e.Seq <= got[i-1].Seq) {
			t.Fatalf("event %d: %+v", i, e)
		}
	}
	if none, _ := eventlog.Latest(db, workspace.DefaultID, nil, []string{"agent.message"}, 3); len(none) != 0 || none == nil {
		t.Errorf("no agents: %v", none)
	}
}
