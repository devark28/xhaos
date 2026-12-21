package cmdenv

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/workspace"
)

func TestExpandKnownNamesOnly(t *testing.T) {
	vars := map[string]string{"XHAOS_PROJECT": "7", "XHAOS_PROJECT_CACHE": "/c/p", "XHAOS_AGENT": "3", "XHAOS_PROJECT_ROOT": "/r"}
	for in, want := range map[string]string{
		"$XHAOS_PROJECT_CACHE/x":       "/c/p/x", // the longest name, not $XHAOS_PROJECT + "_CACHE"
		"${XHAOS_PROJECT}_CACHE":       "7_CACHE",
		"a${XHAOS_AGENT}b$XHAOS_AGENT": "a3b3",
		"$XHAOS_AGENTS":                "$XHAOS_AGENTS", // another name: left as typed
		"$HOME ${HOME} $(id) `id`":     "$HOME ${HOME} $(id) `id`",
		"$$XHAOS_AGENT":                "$3",
		"cost $":                       "cost $",
		"${XHAOS_AGENT":                "${XHAOS_AGENT",
		"${XHAOS_AGENT }":              "${XHAOS_AGENT }",
		"plain":                        "plain",
	} {
		if got, ok := expand(in, vars); !ok || got != want {
			t.Errorf("expand(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	// A name the agent has no value for (no project folder) skips the pair.
	if _, ok := expand("$XHAOS_PROJECT_CACHE/x", map[string]string{"XHAOS_AGENT": "3"}); ok {
		t.Error("a value without a project was expanded")
	}
}

func TestParse(t *testing.T) {
	got, err := Parse("# the build cache\n  A = 1 \n\nB=x=y\nC=\n  # B=old\n")
	want := []EnvVar{{"A", "1"}, {"B", "x=y"}, {"C", ""}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := Parse(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: %+v %v", got, err)
	}
	for name, text := range map[string]string{
		"PATH": "PATH=/x", "path lowercase": "path=/x", "HOME": "HOME=/x", "TMPDIR": "TMPDIR=/x",
		"LD_PRELOAD": "LD_PRELOAD=/x", "DYLD": "DYLD_INSERT_LIBRARIES=/x", "XHAOS_": "XHAOS_SANDBOX=0",
		"XHAOS_PROXY": "XHAOS_PROXY=x", "https proxy": "HTTPS_PROXY=x", "lowercase proxy": "no_proxy=",
		"GIT_": "GIT_CONFIG_GLOBAL=/x", "SSH_": "SSH_AUTH_SOCK=/x", "BASH_ENV": "BASH_ENV=/x", "XDG": "XDG_CACHE_HOME=/x",
		"skill folder": "SKILL_X=/x", "bad name": "A-B=x", "empty name": "=x", "no equals": "just words",
		"twice": "A=1\nA=2", "nul": "A=x\x00", "too long": "A=" + strings.Repeat("x", maxValue+1),
	} {
		if _, err := Parse(text); !errors.Is(err, apperr.Invalid) {
			t.Errorf("%s was accepted (%v)", name, err)
		}
	}
	// A refused name is named in the error, so the page can say which.
	if _, err := Parse("OK=1\nPATH=/x"); err == nil || !strings.Contains(err.Error(), "PATH") {
		t.Errorf("error = %v", err)
	}
	// A commented-out line is not checked: it is not set.
	if _, err := Parse("# PATH=/x"); err != nil {
		t.Errorf("a comment was refused: %v", err)
	}
}

func setup(t *testing.T) (*Service, int64, int64, string) {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, fn := range []func() error{func() error { return workspace.Migrate(db) }, func() error { return project.Migrate(db) }, func() error { return Migrate(db) }} {
		if err := fn(); err != nil {
			t.Fatal(err)
		}
	}
	ps := project.NewService(db)
	var ids []int64
	var roots []string
	for _, n := range []string{"one", "two"} {
		root, _ := filepath.EvalSymlinks(t.TempDir())
		p, err := ps.Add(project.AddRequest{WorkspaceID: workspace.DefaultID, Path: root, Name: n})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ID)
		roots = append(roots, root)
	}
	s := NewService(db)
	cache := t.TempDir()
	s.ProjectCache = func(root string) string { return filepath.Join(cache, filepath.Base(root)) }
	return s, ids[0], ids[1], roots[0]
}

func TestSavedListsReachCommandsFreshEachTime(t *testing.T) {
	s, one, two, root := setup(t)
	const ws = workspace.DefaultID
	if got := s.For(ws, 5, one, root); got != nil {
		t.Fatalf("nothing saved, got %v", got)
	}
	o, err := s.SetCommandEnvironment(SetRequest{WorkspaceID: ws, Lines: "# for all\nCACHE=$XHAOS_PROJECT_CACHE/mine\nWHO=a${XHAOS_AGENT}-p$XHAOS_PROJECT-$HOME\nSAME=every"})
	if err != nil || !strings.HasPrefix(o.Every, "# for all\nCACHE=") || len(o.Projects) != 0 {
		t.Fatalf("%+v %v", o, err)
	}
	cache := s.ProjectCache(root)
	got := s.For(ws, 5, one, root)
	want := []string{"CACHE=" + cache + "/mine", "SAME=every", "WHO=a5-p" + itoa(one) + "-$HOME"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if st, err := os.Stat(cache); err != nil || !st.IsDir() {
		t.Error("the project cache folder was not made")
	}

	// A project's own list replaces the every-project one for the same name, and adds its own.
	if _, err := s.SetCommandEnvironment(SetRequest{WorkspaceID: ws, ProjectID: one, Lines: "SAME=one\nONLY=1"}); err != nil {
		t.Fatal(err)
	}
	if got, want := s.For(ws, 5, one, root), []string{"CACHE=" + cache + "/mine", "ONLY=1", "SAME=one", "WHO=a5-p" + itoa(one) + "-$HOME"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("project one: %q", got)
	}
	// Another project, and an agent with no project, see only the every-project list.
	other := s.For(ws, 5, two, "/elsewhere")
	if !contains(other, "SAME=every") || contains(other, "ONLY=1") {
		t.Fatalf("project two: %q", other)
	}
	noProject := s.For(ws, 5, 0, "")
	if !reflect.DeepEqual(noProject, []string{"SAME=every", "WHO=a5-p0-$HOME"}) { // CACHE needs a project folder
		t.Fatalf("no project: %q", noProject)
	}

	// Edits and removals apply to the next command; an empty list removes it.
	if _, err := s.SetCommandEnvironment(SetRequest{WorkspaceID: ws, ProjectID: one}); err != nil {
		t.Fatal(err)
	}
	if got := s.For(ws, 5, one, root); contains(got, "ONLY=1") || !contains(got, "SAME=every") {
		t.Fatalf("after removing the project list: %q", got)
	}
	o, err = s.SetCommandEnvironment(SetRequest{WorkspaceID: ws, Lines: "# nothing on\n# A=1"})
	if err != nil || len(s.For(ws, 5, one, root)) != 0 || o.Every != "# nothing on\n# A=1" {
		t.Fatalf("commented out: %q %v", s.For(ws, 5, one, root), err)
	}
}

func TestSaveRefusesBadListsAndKeepsTheOldOne(t *testing.T) {
	s, one, _, root := setup(t)
	const ws = workspace.DefaultID
	if _, err := s.SetCommandEnvironment(SetRequest{WorkspaceID: ws, Lines: "KEEP=1"}); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"PATH=/x", "KEEP=1\nLD_PRELOAD=/x", "oops"} {
		if _, err := s.SetCommandEnvironment(SetRequest{WorkspaceID: ws, Lines: text}); !errors.Is(err, apperr.Invalid) {
			t.Errorf("%q: %v", text, err)
		}
	}
	if got := s.For(ws, 1, one, root); !reflect.DeepEqual(got, []string{"KEEP=1"}) {
		t.Fatalf("the saved list changed: %q", got)
	}
	if _, err := s.SetCommandEnvironment(SetRequest{WorkspaceID: ws, ProjectID: 9999, Lines: "A=1"}); err == nil {
		t.Error("a list for a project that does not exist was accepted")
	}
	if _, err := s.SetCommandEnvironment(SetRequest{WorkspaceID: "nope", Lines: "A=1"}); err == nil {
		t.Error("a list for a workspace that does not exist was accepted")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
