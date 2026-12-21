package hook

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func TestScriptSetNamesTheScriptsACommandRuns(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"x.sh", "tools/y.sh", "z.py", "data.csv", "lib/w.js", "sub/s.sh", "src.sh", "a b.sh"} {
		p := filepath.Join(root, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(f), 0o755)
	}
	os.Symlink(filepath.Join(root, "x.sh"), filepath.Join(root, "link.sh"))
	for _, c := range []struct {
		name, cmd string
		want      []string
	}{
		{"interpreter", "bash x.sh", []string{"x.sh"}},
		{"interpreter flags", "bash -eu -o pipefail x.sh", []string{"x.sh"}},
		{"as a program", "./tools/y.sh arg", []string{"tools/y.sh"}},
		{"python and its data", "python3 z.py data.csv", []string{"z.py"}},
		{"node", "node lib/w.js", []string{"lib/w.js"}},
		{"several commands", "bash x.sh && python3 z.py; ./tools/y.sh | cat", []string{"tools/y.sh", "x.sh", "z.py"}},
		{"source", "source src.sh && . x.sh", []string{"src.sh", "x.sh"}},
		{"after cd", "cd sub && bash s.sh", []string{"sub/s.sh"}},
		{"env and a wrapper", "FOO=1 env BAR=2 timeout 30 bash x.sh", []string{"x.sh"}},
		{"redirects are not scripts", "bash x.sh > z.py 2>&1", []string{"x.sh"}},
		{"quoted name", `bash "a b.sh"`, []string{"a b.sh"}},
		{"inline program has no file", "bash -c 'echo hi' x.sh", nil},
		{"python -c", "python3 -c 'print(1)' z.py", nil},
		{"data is not a script", "cat data.csv", nil},
		{"unresolved by the shell", `bash "$HOME/x.sh"; bash *.sh`, nil},
		{"a program outside the project", "/bin/bash /etc/hostname", nil},
		{"outside through ..", "bash ../x.sh", nil},
		{"missing file", "bash nothere.sh", nil},
		{"symlink", "bash link.sh", []string{"link.sh"}},
		{"in a comment", "echo hi # bash x.sh", nil},
		{"in an if", "if true; then bash x.sh; fi", []string{"x.sh"}},
	} {
		got := scriptNamesIn(scriptSet(root, c.cmd))
		if len(got) == 0 {
			got = nil
		}
		want := append([]string(nil), c.want...)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q → %v, want %v", c.name, c.cmd, got, want)
		}
	}
}

func TestScriptDiff(t *testing.T) {
	approved := map[string]string{"a": "1", "b": "2", "c": "3"}
	now := map[string]string{"a": "1", "b": "X", "d": "4"}
	got := scriptDiff(approved, now)
	want := []string{"b (edited)", "d (new)", "c (removed)"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diff = %v, want %v", got, want)
	}
	if d := scriptDiff(approved, approved); len(d) != 0 {
		t.Fatalf("same set differs: %v", d)
	}
}

func TestScriptFingerprintFollowsTheContent(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "x.sh")
	os.WriteFile(p, []byte("one"), 0o644)
	a := scriptSet(root, "bash x.sh")
	os.WriteFile(p, []byte("two"), 0o644)
	b := scriptSet(root, "bash x.sh")
	os.WriteFile(p, []byte("two"), 0o644)
	c := scriptSet(root, "bash x.sh")
	if a["x.sh"] == "" || a["x.sh"] == b["x.sh"] || b["x.sh"] != c["x.sh"] {
		t.Fatalf("fingerprints %v %v %v", a, b, c)
	}
}
