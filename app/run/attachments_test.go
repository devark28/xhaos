package run

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/attachment"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/idempotency"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/workspace"
)

func attachmentTestRunner(t *testing.T) (*Runner, *agent.Service, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlitedb.Open(filepath.Join(dir, "files.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, migrate := range []func(*sql.DB) error{workspace.Migrate, eventlog.Migrate, idempotency.Migrate, project.Migrate, attachment.Migrate} {
		if err := migrate(db); err != nil {
			t.Fatal(err)
		}
	}
	if err := project.Ensure(db, workspace.DefaultID, dir); err != nil {
		t.Fatal(err)
	}
	store, err := attachment.NewStore(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	agents, err := agent.NewService(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	agents.Files = store
	return &Runner{Files: store, agents: agent.NewStore(db, nil)}, agents, dir
}

func TestCompactedAttachmentListBoundsAndAvailability(t *testing.T) {
	r, _, dir := attachmentTestRunner(t)
	save := func(name, typ string, data []byte) attachment.Ref {
		t.Helper()
		ref, err := r.Files.Save(workspace.DefaultID, name, typ, data)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	var refs []attachment.Ref
	for i := 0; i < 55; i++ {
		// Classification follows the bytes, not just the MIME type.
		refs = append(refs, save(fmt.Sprintf("file-%02d", i), "application/octet-stream", []byte("readable")))
	}
	missing := save("missing", "text/plain", []byte("gone"))
	if err := os.Remove(filepath.Join(dir, missing.ID)); err != nil {
		t.Fatal(err)
	}
	binary := save("binary", "application/octet-stream", []byte{0, 1, 2})
	msgs := []agent.MessageData{
		{From: agent.FromOwner, Attachments: refs},
		{From: agent.FromOwner, Attachments: []attachment.Ref{refs[0], missing, binary}},
	}
	got := r.compactedAttachments(workspace.DefaultID, msgs)
	readable, unavailable, ok := strings.Cut(got, "\n\nAttachments no longer visible")
	if !ok || strings.Count(readable, ", id ") != 50 || !strings.Contains(readable, "5 more older attachments omitted") {
		t.Fatalf("list was not bounded: %s", got)
	}
	for i, ref := range refs {
		want := i == 0 || i >= 6 // a repeated attachment counts at its latest occurrence
		if strings.Contains(readable, ref.ID) != want {
			t.Errorf("attachment %d: present = %t, want %t", i, !want, want)
		}
	}
	for _, ref := range []attachment.Ref{missing, binary} {
		if strings.Contains(readable, ref.ID) || !strings.Contains(unavailable, ref.ID) {
			t.Errorf("unreadable attachment listed incorrectly: %s", got)
		}
	}
	if strings.Count(got, refs[0].ID) != 1 {
		t.Fatal("repeated attachment was listed twice")
	}
	r.Files = nil
	if got := r.compactedAttachments(workspace.DefaultID, msgs); strings.Contains(got, "Attachments you can still read") {
		t.Fatalf("advertised reads without a store: %s", got)
	}
}
