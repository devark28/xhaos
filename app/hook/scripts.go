package hook

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Approving a command hook approves what it runs, not only its text. "bash
// scripts/clean.sh" is the same text after somebody edits clean.sh, so the
// approval also holds a fingerprint of every file the command names as a
// script and inside the project: the file run as a program (./x.sh, tools/x),
// the file an interpreter is given (bash x.sh, python3 x.py, node x.js), and
// the file a shell sources (. x.sh). Before each run the files are hashed
// again. If any differs, the hook does not run and is switched off until the
// owner approves it again.
//
// This is a reading of the command text, not a parse of the shell: words
// that need the shell to know their value ($VAR, $(...), globs) are not
// followed, and what a script itself runs (another script, a Makefile, a
// package.json script) is not fingerprinted. The sandbox stays the boundary.

// scriptHashCap bounds how much of one file is hashed (its size is hashed too).
const scriptHashCap = 64 << 20

// Fingerprints are the files a command names, per project folder: folder →
// file (relative to the folder) → SHA-256.
type Fingerprints map[string]map[string]string

// interpreters read the program from a file they are given.
func interpreter(base string) bool {
	switch base {
	case "sh", "bash", "dash", "zsh", "ksh", "fish", "csh", "tcsh", "ash",
		"node", "nodejs", "deno", "bun", "tsx", "ts-node", "ruby", "perl", "php", "lua", "luajit", "Rscript", "julia", "tclsh":
		return true
	}
	return strings.HasPrefix(base, "python")
}

// wrappers run the command that follows them.
var wrappers = map[string]bool{"env": true, "exec": true, "command": true, "builtin": true, "time": true, "nohup": true,
	"nice": true, "ionice": true, "timeout": true, "stdbuf": true, "setsid": true}

// keywords start a command without being one.
var keywords = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "while": true, "until": true,
	"do": true, "{": true, "}": true, "!": true}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
var waitArg = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[smhd]?$`)

// word is one shell word with its quotes removed. literal is false when the
// shell would work out its value ($VAR, `...`, a glob), so we cannot.
type word struct {
	text    string
	literal bool
}

// splitCommand cuts a command line into commands (split at ; & | ( ) and
// newlines) of words. Redirections and their targets are dropped, as are
// comments.
func splitCommand(src string) [][]word {
	var out [][]word
	var seg []word
	var cur strings.Builder
	has, literal, skip := false, true, false
	flush := func() {
		if has {
			if skip {
				skip = false
			} else {
				seg = append(seg, word{cur.String(), literal})
			}
		}
		cur.Reset()
		has, literal = false, true
	}
	end := func() {
		flush()
		skip = false
		if len(seg) > 0 {
			out = append(out, seg)
		}
		seg = nil
	}
	rs := []rune(src)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\'':
			has = true
			for i++; i < len(rs) && rs[i] != '\''; i++ {
				cur.WriteRune(rs[i])
			}
		case r == '"':
			has = true
			for i++; i < len(rs) && rs[i] != '"'; i++ {
				switch {
				case rs[i] == '\\' && i+1 < len(rs) && strings.ContainsRune("\"\\$`\n", rs[i+1]):
					i++
				case rs[i] == '$' || rs[i] == '`':
					literal = false
				}
				cur.WriteRune(rs[i])
			}
		case r == '\\' && i+1 < len(rs):
			i++
			has = true
			if rs[i] != '\n' {
				cur.WriteRune(rs[i])
			}
		case r == '$' || r == '`' || r == '*' || r == '?' || r == '[':
			has, literal = true, false
			cur.WriteRune(r)
		case r == '#' && !has:
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			i--
		case r == ' ' || r == '\t':
			flush()
		case r == '>' || r == '<':
			// A redirection: the digits before it are a descriptor, and the
			// word after it is a file or a delimiter, not a command's word.
			if has && strings.Trim(cur.String(), "0123456789") == "" {
				cur.Reset()
				has = false
			}
			flush()
			for i+1 < len(rs) && (rs[i+1] == r || rs[i+1] == '&' || rs[i+1] == '|') {
				i++
			}
			skip = true
		case r == ';' || r == '&' || r == '|' || r == '(' || r == ')' || r == '\n':
			if r == '&' && i > 0 && (rs[i-1] == '>' || rs[i-1] == '<') {
				continue
			}
			end()
		default:
			has = true
			cur.WriteRune(r)
		}
	}
	end()
	return out
}

// scriptRef is a file name a command uses as a script, and the folder the
// shell was in (after a literal "cd") when it ran that command. The names of
// one group are the arguments of one interpreter: only the first of them that
// is a file counts (the script, not the data it reads).
type scriptRef struct {
	name, dir string
	group     int
}

func isShell(base string) bool {
	switch base {
	case "sh", "bash", "dash", "zsh", "ksh", "fish", "csh", "tcsh", "ash":
		return true
	}
	return false
}

// inlineFlag says whether an interpreter's flag means the program follows
// on the command line, so there is no script file.
func inlineFlag(base, flag string) bool {
	if isShell(base) {
		return strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") && strings.Contains(flag, "c")
	}
	switch flag {
	case "-c", "-e", "-E", "-p", "-m", "-pe", "-ne", "--eval", "--print":
		return true
	}
	return false
}

func scriptNames(command string) []scriptRef {
	var refs []scriptRef
	dir, group := "", 0
	for _, seg := range splitCommand(command) {
		i := 0
	skipping:
		for i < len(seg) {
			t := seg[i].text
			switch {
			case keywords[t] || assignment.MatchString(t):
				i++
			case wrappers[path.Base(t)] && seg[i].literal:
				i++
				for i < len(seg) && (strings.HasPrefix(seg[i].text, "-") || waitArg.MatchString(seg[i].text) || assignment.MatchString(seg[i].text)) {
					i++
				}
			default:
				break skipping
			}
		}
		if i >= len(seg) {
			continue
		}
		cmd, args := seg[i], seg[i+1:]
		base := path.Base(cmd.text)
		group++
		add := func(w word) {
			if w.literal && w.text != "" {
				refs = append(refs, scriptRef{w.text, dir, group})
			}
		}
		switch {
		case cmd.text == "cd" && len(args) > 0 && args[0].literal:
			switch {
			case args[0].text == "-" || strings.HasPrefix(args[0].text, "~"):
				dir = unknownDir
			case path.IsAbs(args[0].text):
				dir = args[0].text
			case dir != unknownDir:
				dir = path.Join(dir, args[0].text)
			}
		case base == "source" || cmd.text == ".":
			if len(args) > 0 {
				add(args[0])
			}
		case interpreter(base):
		args:
			for _, a := range args {
				switch {
				case !a.literal || a.text == "--":
				case strings.HasPrefix(a.text, "-"):
					if inlineFlag(base, a.text) {
						break args
					}
				default:
					add(a)
				}
			}
		case cmd.literal && strings.Contains(cmd.text, "/"):
			add(cmd) // ./x.sh, tools/x: run as a program
		}
	}
	return refs
}

// unknownDir marks a folder after a "cd" we cannot follow.
const unknownDir = "\x00"

// scriptSet fingerprints the files command names as scripts under root: those
// that exist, are regular files and lie inside root.
func scriptSet(root, command string) map[string]string {
	out := map[string]string{}
	if root == "" {
		return out
	}
	root = filepath.Clean(root)
	done := map[int]bool{}
	for _, ref := range scriptNames(command) {
		if ref.dir == unknownDir || done[ref.group] {
			continue
		}
		p := ref.name
		if !filepath.IsAbs(p) {
			d := ref.dir
			if !filepath.IsAbs(d) {
				d = filepath.Join(root, d)
			}
			p = filepath.Join(d, p)
		}
		p = filepath.Clean(p)
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		sum, err := hashFile(p, fi.Size())
		if err != nil {
			continue
		}
		done[ref.group] = true
		out[filepath.ToSlash(rel)] = sum
	}
	return out
}

func hashFile(p string, size int64) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	fmt.Fprintf(h, "%d\n", size)
	if _, err := io.Copy(h, io.LimitReader(f, scriptHashCap)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// scriptNamesIn lists the files of a set, sorted.
func scriptNamesIn(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// scriptDiff says how the files of now differ from those approved: edited,
// new (not part of the approval) or removed. Empty: nothing differs.
func scriptDiff(approved, now map[string]string) []string {
	var out []string
	for _, f := range scriptNamesIn(now) {
		switch old, ok := approved[f]; {
		case !ok:
			out = append(out, f+" (new)")
		case old != now[f]:
			out = append(out, f+" (edited)")
		}
	}
	for _, f := range scriptNamesIn(approved) {
		if _, ok := now[f]; !ok {
			out = append(out, f+" (removed)")
		}
	}
	return out
}
