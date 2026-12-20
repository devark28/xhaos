package run_test

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/sim"
	"github.com/devark28/xhaos/app/provider"
)

// An agent searches its own history through the runner, with the server's
// recall wiring (an embedding server, the background indexer): the search
// finds an earlier turn and history_read shows the turns around it, with no
// approval asked. The indexer embeds the history in the background.
func TestHistoryToolsThroughTheRunner(t *testing.T) {
	embedder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&req)
		var data []map[string]any
		for i, in := range req.Input {
			v := make([]float32, 32)
			for _, word := range strings.Fields(strings.ToLower(in)) {
				h := fnv.New32a()
				h.Write([]byte(word))
				v[h.Sum32()%32]++
			}
			data = append(data, map[string]any{"embedding": v, "index": i})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer embedder.Close()
	h := setupIn(t, t.TempDir(), func(turn llm.Turn) (llm.Result, error) {
		turn.Model = "scripted-fast"
		return sim.Adapter{}.Stream(context.Background(), llm.Credentials{}, turn, func(string) {})
	}, func(o *backend.Options) {
		o.Recall = backend.RecallConfig{URL: embedder.URL, Model: "test-model"}
	})
	h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}})
	a, err := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "The staging database lives on the quokka host.", Provider: "f", Model: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if _, err := h.s.Agents.Message(agent.MessageRequest{IdempotencyKey: "m", WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: "search history for quokka"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	var search, read agent.ToolData
	for time.Now().Before(deadline) && read.State == "" {
		for _, d := range h.tools(t, a.ID) {
			switch d.Name {
			case "history_search":
				search = d
			case "history_read":
				read = d
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.waitStatus(t, a.ID, agent.StatusComplete)
	for _, d := range h.tools(t, a.ID) {
		if d.Name == "history_read" {
			read = d
		}
	}
	if search.State != agent.ToolDone || !strings.Contains(search.Output, fmt.Sprintf("#%d seq", a.ID)) || !strings.Contains(search.Output, "quokka host") {
		t.Fatalf("history_search: %+v", search)
	}
	// Around the first hit: the first prompt or the search request, both
	// say it (which ranks first is a tie the test does not settle).
	if read.State != agent.ToolDone || !strings.Contains(read.Output, "quokka") || !strings.Contains(read.Output, "◀") {
		t.Fatalf("history_read: %+v", read)
	}
	// The background indexer embeds what was said (it polls every few seconds).
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && h.s.Recall.Status(ws).Embedded == 0 {
		time.Sleep(100 * time.Millisecond)
	}
	if st := h.s.Recall.Status(ws); st.Embedded == 0 || st.Down != nil {
		t.Fatalf("recall status %+v after the indexer ran", st)
	}
}
