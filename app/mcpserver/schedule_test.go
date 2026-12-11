package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/auth"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/idempotency"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/schedule"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/workspace"
)

func TestScheduleTools(t *testing.T) {
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "tools.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, fn := range []func() error{func() error { return workspace.Migrate(db) }, func() error { return project.Migrate(db) }, func() error { return eventlog.Migrate(db) }, func() error { return idempotency.Migrate(db) }} {
		if err := fn(); err != nil {
			t.Fatal(err)
		}
	}
	agents, err := agent.NewService(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := agents.Create(agent.CreateRequest{WorkspaceID: "default", Role: agent.RoleSupervisor, Title: "chat", IdempotencyKey: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := schedule.Migrate(db); err != nil {
		t.Fatal(err)
	}
	locked := false
	s := NewServer(nil, Deps{Schedules: schedule.NewService(db, nil), State: func(string) string {
		if locked {
			return auth.StateLocked
		}
		return auth.StateUnlocked
	}})
	local := s.Local()
	ctx := context.Background()
	call := func(id int64, name, input string) (string, error) {
		return local.CallFor(ctx, "default", id, name, json.RawMessage(input))
	}
	raw, err := call(a.ID, "schedule_create", `{"cron":"*/8 * * * *","prompt":"check #160","recurring":true}`)
	if err != nil {
		t.Fatal(err)
	}
	var job schedule.Schedule
	if err := json.Unmarshal([]byte(raw), &job); err != nil || job.ID == 0 || job.NextFire.IsZero() {
		t.Fatalf("create: %s %v", raw, err)
	}
	raw, err = call(a.ID, "schedule_list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Schedules []schedule.Schedule `json:"schedules"`
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list.Schedules) != 1 {
		t.Fatalf("list %s %v", raw, err)
	}
	input, _ := json.Marshal(map[string]int64{"id": job.ID})
	if _, err := call(a.ID+1, "schedule_delete", string(input)); err == nil {
		t.Fatal("cross chat delete")
	}
	if _, err := call(a.ID, "schedule_create", `{"cron":"* * * * * *","prompt":"too fast","recurring":true}`); err == nil {
		t.Fatal("seconds accepted")
	}
	if _, err := call(0, "schedule_list", `{}`); err == nil {
		t.Fatal("missing supervisor accepted")
	}
	if _, err := s.scheduleList(ctx, identity{TokenID: 1, SupervisorID: a.ID, Workspace: "default"}, struct{}{}); err == nil {
		t.Fatal("external token accepted")
	}
	locked = true
	if _, err := call(a.ID, "schedule_list", `{}`); err != ErrLocked {
		t.Fatalf("locked: %v", err)
	}
	locked = false
	if _, err := call(a.ID, "schedule_delete", string(input)); err != nil {
		t.Fatal(err)
	}
	raw, err = call(a.ID, "schedule_list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list.Schedules) != 0 {
		t.Fatalf("delete: %s %v", raw, err)
	}
}
