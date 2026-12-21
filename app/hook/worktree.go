package hook

import (
	"os"
	"path/filepath"
	"strings"
)

// WorktreesAdded returns the folders a bash command asks `git worktree add`
// to create, as absolute paths, resolved against root (where the command
// starts) and any `cd` or `git -C` before it. It is a best guess from the
// text: a path built from a variable, a substitution or a glob is left out,
// and so is anything that is not a folder inside root. The caller must still
// check the result on disk (IsLinkedWorktree): only a folder that exists and
// is a linked worktree is ever remembered.
func WorktreesAdded(root, command string) []string {
	if !strings.Contains(command, "worktree") {
		return nil
	}
	var out []string
	cwd := root
	for _, stmt := range statements(command) {
		words := stmt
		// Leading VAR=value assignments.
		for len(words) > 0 && isAssign(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd", "pushd":
			if len(words) == 2 {
				cwd = join(cwd, words[1])
			} else {
				cwd = ""
			}
			continue
		case "git":
		default:
			continue
		}
		dir := cwd
		i := 1
		// git's global options, up to the subcommand.
	options:
		for ; i < len(words); i++ {
			w := words[i]
			switch {
			case w == "-C":
				i++
				if i < len(words) {
					dir = join(dir, words[i])
				} else {
					dir = ""
				}
			case w == "-c" || w == "--git-dir" || w == "--work-tree" || w == "--namespace" || w == "--exec-path":
				i++
			case strings.HasPrefix(w, "-"):
			default:
				break options
			}
		}
		if i+1 >= len(words) || words[i] != "worktree" || words[i+1] != "add" {
			continue
		}
		for j := i + 2; j < len(words); j++ {
			w := words[j]
			if w == "-b" || w == "-B" || w == "--reason" {
				j++
				continue
			}
			if strings.HasPrefix(w, "-") {
				continue
			}
			if p := join(dir, w); p != "" && within(root, p) {
				out = append(out, p)
			}
			break // the first plain word is the path; the next is the commit-ish
		}
	}
	return out
}

// join resolves p against dir; "" when either is unknown (a variable, a
// substitution, a tilde, or "cd -").
func join(dir, p string) string {
	if dir == "" || p == "" || p == "-" || strings.ContainsAny(p, "$`*?[{~") {
		return ""
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p)
}

func isAssign(w string) bool {
	k, _, ok := strings.Cut(w, "=")
	if !ok || k == "" {
		return false
	}
	for _, r := range k {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// within reports whether p is a folder strictly inside dir (by name).
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// statements splits a shell command into simple commands (at ; & | newlines
// and parentheses), each as its words with quotes removed. A word that holds
// a substitution keeps its $ or backtick, so join leaves it out.
func statements(command string) [][]string {
	var out [][]string
	var words []string
	var cur strings.Builder
	has := false
	flushWord := func() {
		if has {
			words = append(words, cur.String())
		}
		cur.Reset()
		has = false
	}
	flushStmt := func() {
		flushWord()
		if len(words) > 0 {
			out = append(out, words)
		}
		words = nil
	}
	rs := []rune(command)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\\' && i+1 < len(rs):
			i++
			if rs[i] != '\n' {
				cur.WriteRune(rs[i])
				has = true
			}
		case r == '\'':
			has = true
			for i++; i < len(rs) && rs[i] != '\''; i++ {
				cur.WriteRune(rs[i])
			}
		case r == '"':
			has = true
			for i++; i < len(rs) && rs[i] != '"'; i++ {
				if rs[i] == '\\' && i+1 < len(rs) && strings.ContainsRune("\"\\$`", rs[i+1]) {
					i++
				}
				cur.WriteRune(rs[i])
			}
		case r == ' ' || r == '\t':
			flushWord()
		case r == ';' || r == '&' || r == '|' || r == '\n' || r == '(' || r == ')' || r == '{' || r == '}':
			flushStmt()
		case r == '#' && !has:
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			flushStmt()
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	flushStmt()
	return out
}

// IsLinkedWorktree reports whether dir is a linked git worktree (made by
// `git worktree add`): its .git is a file naming a folder under some
// repository's .git/worktrees. The main checkout of a repository has a .git
// folder and is not one.
func IsLinkedWorktree(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		return false
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return false
	}
	gitdir = filepath.ToSlash(filepath.Clean(strings.TrimSpace(gitdir)))
	return strings.Contains(gitdir, "/worktrees/")
}
