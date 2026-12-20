package channel

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/sqlitedb"
)

// A channel's message count and latest message must read by channel, not scan
// every message of every channel (the owner's list asks for both per channel).
func TestMessagesAreIndexedByChannel(t *testing.T) {
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM channel_messages WHERE channel_id = 3`,
		`SELECT id FROM channel_messages WHERE channel_id = 3 AND id > 0 ORDER BY id DESC LIMIT 1`,
	} {
		rows, err := db.Query(`EXPLAIN QUERY PLAN ` + q)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		if all := strings.Join(plan, "; "); !strings.Contains(all, "channel_messages_by_channel") {
			t.Errorf("%s: plan %q does not read by channel", q, all)
		}
	}
}
