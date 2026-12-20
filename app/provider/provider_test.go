package provider_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/provider"
)

type stub struct{}

const ws = "default"

func (stub) Kind() string { return "stub" }
func (stub) Stream(context.Context, llm.Credentials, llm.Turn, func(string)) (llm.Result, error) {
	return llm.Result{}, nil
}
func (stub) Models(_ context.Context, c llm.Credentials) ([]string, error) {
	if c.APIKey != "sk-right-1234" {
		return nil, context.DeadlineExceeded
	}
	return []string{"a", "b"}, nil
}

func TestKeysAreHiddenKeptAndTestable(t *testing.T) {
	dir := t.TempDir()
	s, err := backend.Open(filepath.Join(dir, "x.db"), backend.Options{Adapters: []llm.Adapter{stub{}}, DisableRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "main", Kind: "stub", APIKey: "sk-right-1234", Models: []string{"a", " a ", "b"}})
	if err != nil || !p.HasKey || p.KeyHint != "…1234" || strings.Join(p.Models, ",") != "a,b" {
		t.Fatalf("saved = %+v, %v", p, err)
	}
	// Re-saving without a key keeps the stored one.
	if p, err = s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "main", Kind: "stub", Name: "Renamed"}); err != nil || !p.HasKey || p.Name != "Renamed" {
		t.Fatalf("resave = %+v, %v", p, err)
	}
	if res, _ := s.Providers.Test(ws, "main"); !res.OK || len(res.Models) != 2 {
		t.Fatalf("test = %+v", res)
	}
	list, _ := s.Providers.Providers(ws)
	for _, field := range []string{"sk-right"} {
		for _, p := range list {
			if strings.Contains(p.KeyHint+p.Name+p.BaseURL, field) {
				t.Fatalf("key leaked in %+v", p)
			}
		}
	}
	if _, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "Bad ID", Kind: "stub"}); err == nil {
		t.Fatal("invalid id accepted")
	}
	if _, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "x", Kind: "nope"}); err == nil {
		t.Fatal("unknown kind accepted")
	}
	s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "main", Kind: "stub", APIKey: "sk-wrong"})
	if res, _ := s.Providers.Test(ws, "main"); res.OK {
		t.Fatal("wrong key reported OK")
	}
}

func TestOpenAICompatibleProvidersMayBeKeyless(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"qwen3:8b"},{"id":"llama3.3"}]}`)
	}))
	defer srv.Close()
	s, err := backend.Open(filepath.Join(t.TempDir(), "x.db"), backend.Options{DisableRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// No key and no model list: the models come from the endpoint.
	p, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "local", Kind: "openai", Name: "Local", BaseURL: srv.URL + "/v1"})
	if err != nil || p.HasKey || strings.Join(p.Models, ",") != "llama3.3,qwen3:8b" {
		t.Fatalf("saved = %+v, %v", p, err)
	}
	res, err := s.Providers.Test(ws, "local")
	if err != nil || !res.OK || !strings.HasPrefix(res.Message, "Endpoint works") {
		t.Fatalf("test = %+v, %v", res, err)
	}
	// A wrong endpoint with no models listed is refused, not saved empty.
	if _, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "broken", Kind: "openai", BaseURL: srv.URL + "/nope"}); err == nil {
		t.Fatal("saved a provider with no models")
	}
	// Anthropic still needs a key.
	if _, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "a", Kind: "anthropic"}); err != nil {
		t.Fatal(err)
	}
	if res, _ := s.Providers.Test(ws, "a"); res.OK {
		t.Fatal("an Anthropic provider without a key passed the test")
	}
}

// keyed is a kind like Claude Code's: a key is optional, and Test says which
// login it checked. It remembers the credentials it was given.
type keyed struct{ seen *[]llm.Credentials }

func (keyed) Kind() string      { return "keyed" }
func (keyed) KeyOptional() bool { return true }
func (k keyed) Stream(context.Context, llm.Credentials, llm.Turn, func(string)) (llm.Result, error) {
	return llm.Result{}, nil
}
func (k keyed) Models(_ context.Context, c llm.Credentials) ([]string, error) {
	*k.seen = append(*k.seen, c)
	return []string{"m"}, nil
}
func (keyed) Verified(c llm.Credentials) string {
	if c.APIKey != "" {
		return "own token"
	}
	return "server login"
}

func TestCredentialsNameTheirProvider(t *testing.T) {
	var seen []llm.Credentials
	s, err := backend.Open(filepath.Join(t.TempDir(), "x.db"), backend.Options{Adapters: []llm.Adapter{keyed{&seen}}, DisableRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, req := range []provider.SaveRequest{
		{WorkspaceID: ws, ID: "one", Kind: "keyed", Models: []string{"m"}, APIKey: "sk-ant-oat01-one"},
		{WorkspaceID: ws, ID: "two", Kind: "keyed", Models: []string{"m"}},
	} {
		if _, err := s.Providers.Save(req); err != nil {
			t.Fatal(err)
		}
	}
	one, _ := s.Providers.Test(ws, "one")
	two, _ := s.Providers.Test(ws, "two")
	if !strings.HasPrefix(one.Message, "own token") || !strings.HasPrefix(two.Message, "server login") {
		t.Fatalf("messages %q, %q", one.Message, two.Message)
	}
	if strings.Contains(one.Message, "oat01-one") {
		t.Fatal("the key is in the Test message")
	}
	if len(seen) != 2 || seen[0].Account != ws+"/one" || seen[0].APIKey != "sk-ant-oat01-one" || seen[1].Account != ws+"/two" || seen[1].APIKey != "" {
		t.Fatalf("credentials %+v", seen)
	}
}
