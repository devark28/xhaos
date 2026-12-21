package hook

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWorktreesAdded(t *testing.T) {
	root := "/p"
	for _, tc := range []struct {
		name, cmd string
		want      []string
	}{
		{"plain", "git worktree add .worktrees/a", []string{"/p/.worktrees/a"}},
		{"branch and commit", "git worktree add -b feat/x .worktrees/x origin/main", []string{"/p/.worktrees/x"}},
		{"detach, absolute", "git worktree add --detach /p/.worktrees/d HEAD", []string{"/p/.worktrees/d"}},
		{"cd first", "cd repo && git worktree add .worktrees/b -b b", []string{"/p/repo/.worktrees/b"}},
		{"git -C", "git -C repo worktree add ../w", []string{"/p/w"}},
		{"git -c before", "git -c core.x=y -C repo worktree add .worktrees/q", []string{"/p/repo/.worktrees/q"}},
		{"two", "git worktree add a; git worktree add b", []string{"/p/a", "/p/b"}},
		{"quoted", `git worktree add ".worktrees/with space"`, []string{"/p/.worktrees/with space"}},
		{"env prefix", "GIT_X=1 git worktree add w", []string{"/p/w"}},
		{"variable", "git worktree add $DIR/w", nil},
		{"substitution", "git worktree add $(mktemp -d)", nil},
		{"after unknown cd", "cd $X && git worktree add w", nil},
		{"outside the project", "git worktree add ../../etc/w", nil},
		{"the project itself", "git worktree add .", nil},
		{"list is not add", "git worktree list", nil},
		{"remove is not add", "git worktree remove w", nil},
		{"echo", "echo git worktree add w", nil},
		{"comment", "# git worktree add w\nls", nil},
	} {
		if got := WorktreesAdded(root, tc.cmd); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %q = %v, want %v", tc.name, tc.cmd, got, tc.want)
		}
	}
}

func TestIsLinkedWorktree(t *testing.T) {
	dir := t.TempDir()
	if IsLinkedWorktree(dir) {
		t.Fatal("a folder with no .git is not a worktree")
	}
	os.Mkdir(filepath.Join(dir, ".git"), 0o755)
	if IsLinkedWorktree(dir) {
		t.Fatal("a main checkout (.git folder) is not a linked worktree")
	}
	os.Remove(filepath.Join(dir, ".git"))
	os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /repo/.git/worktrees/x\n"), 0o644)
	if !IsLinkedWorktree(dir) {
		t.Fatal("a .git file naming .git/worktrees/x is a linked worktree")
	}
	os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /repo/.git/modules/sub\n"), 0o644)
	if IsLinkedWorktree(dir) {
		t.Fatal("a submodule is not a linked worktree")
	}
}
