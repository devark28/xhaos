package run

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/devark28/xhaos/app/agent"
)

// ForkPrompt tells a fork what it is (package agent, fork.go): whose history
// it starts with, that what was in flight is not its own, where to find how
// to make its own worktree, and what it did not inherit. worktree is
// worktreeGuide's sentence; theirs are the worktrees its sources created,
// which it must leave alone.
//
// How to make a worktree is not left to the inherited history: the brief
// that said so may have been compacted away. It points to a durable source
// instead.
func ForkPrompt(a agent.Agent, worktree string, theirs []string) string {
	if len(theirs) > 0 {
		worktree += fmt.Sprintf(" These worktrees belong to the agents you were forked from; do not write in them: %s.", strings.Join(theirs, ", "))
	}
	return fmt.Sprintf("You are a fork of agent #%[1]d: your conversation up to event %[2]d is #%[1]d's, and #%[1]d keeps running on its own. "+
		"Anything #%[1]d had in flight belongs to #%[1]d: such calls show as not run here; do not repeat them, and do not answer #%[1]d's channels or questions for it. "+
		"Before you change any file, make your own branch and git worktree, and never write in #%[1]d's worktree or branch. %[3]s "+
		"Grants were not inherited (secrets, nodes, dangerously allow): ask the user for any you need. "+
		"Older turns, including any lost to compaction, can be found with history_search and read with history_read.",
		a.ForkOf, a.ForkSeq, worktree)
}

// sourceWorktrees lists the worktrees every agent a's history comes from
// created (its source, the source's source...), each once, oldest agent last.
func (r *Runner) sourceWorktrees(ws string, a agent.Agent) []string {
	if r.Worktrees == nil {
		return nil
	}
	segs, err := r.agents.Lineage(ws, a.ID)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range segs {
		if s[0] == a.ID {
			continue
		}
		for _, w := range r.Worktrees(ws, s[0]) {
			if !seen[w] {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	return out
}

// conventionFiles are where a project documents how its agents work.
var conventionFiles = []string{"AGENTS.md", "CLAUDE.md", "CONTRIBUTING.md", ".github/CONTRIBUTING.md"}

// worktreeGuide names where a fork learns how to make its worktree: the
// skills that cover worktrees, else the project's own files that mention
// them, else the plain rule.
func (r *Runner) worktreeGuide(ws string, a agent.Agent, root string) string {
	if r.Skills != nil {
		if names := r.Skills.Mentioning(ws, a.ProjectID, "worktree"); len(names) > 0 {
			return fmt.Sprintf("How: load the skill %s with skill_read and follow it.", strings.Join(quoted(names), " or "))
		}
	}
	var docs []string
	for _, f := range conventionFiles {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err == nil && strings.Contains(strings.ToLower(string(data)), "worktree") {
			docs = append(docs, f)
		}
	}
	if len(docs) > 0 {
		return fmt.Sprintf("How: follow the project's convention in %s.", strings.Join(docs, " and "))
	}
	return "The project documents no convention for it: ask the user where worktrees go if it is not clear."
}

func quoted(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = fmt.Sprintf("%q", n)
	}
	return out
}

// briefKeep is how many conversation messages a brief fork keeps in full.
const briefKeep = 8

// BriefFork makes the compaction record a brief fork starts from (agent.Service.Brief):
// it covers all but about the last briefKeep messages of history, at a point
// where nothing is split. Its text is the source's latest summary, if any,
// and a pointer to history_search for the rest; no model is called. ok is
// false when there is too little to leave out.
func BriefFork(source agent.Agent, at int64, history []agent.MessageData) (agent.MessageData, bool) {
	conv := Conversation(history)
	last := latestCompaction(history)
	from := 0
	if last != nil {
		from = last.Covers
	}
	cut := cutPoint(conv, from)
	for cut > from && len(conv)-cut < briefKeep {
		next := cutPoint(conv[:cut], from)
		if next <= from {
			break
		}
		cut = next
	}
	if cut <= from || cut < 0 {
		return agent.MessageData{}, false
	}
	body := fmt.Sprintf("This agent was forked from #%d at event %d and started brief: the last %d messages are shown in full; %d messages before them are left out (anything older is in the summary above, if there is one). Use history_search to find them (scope self reaches #%d's history up to the fork point) and history_read to read around a hit.",
		source.ID, at, len(conv)-cut, cut-from, source.ID)
	if last != nil {
		body = stripAttachmentLine(last.Body) + "\n\n" + body
	}
	// The files line goes last, written from the log like compact's, so the
	// next compaction can strip it without taking this note with it.
	body += attachmentLine(conv[:cut])
	return agent.MessageData{From: agent.FromCompaction, Body: body, Covers: cut, Seen: len(conv)}, true
}
