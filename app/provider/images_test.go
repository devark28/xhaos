package provider_test

import (
	"path/filepath"
	"testing"

	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/provider"
)

func imageProviders(t *testing.T) (*backend.Services, *provider.Store) {
	t.Helper()
	s, err := backend.Open(filepath.Join(t.TempDir(), "x.db"), backend.Options{Adapters: []llm.Adapter{stub{}}, DisableRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "main", Kind: "stub", APIKey: "sk-right-1234", BaseURL: "http://a", Models: []string{"a", "b"}}); err != nil {
		t.Fatal(err)
	}
	// The server's view of the same database, as the runner has it.
	st, err := provider.NewStore(s.DB(), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, st
}

func TestImageSettingDefaultsToAutoAndLearnsNothing(t *testing.T) {
	s, st := imageProviders(t)
	m, err := st.Images(ws, "main", "a")
	if err != nil || m.Setting != provider.ImagesAuto || m.Learned != "" || !m.Sends() || m.Why() != "" {
		t.Fatalf("default = %+v, %v", m, err)
	}
	list, _ := s.Providers.Providers(ws)
	if len(list[0].Images) != 0 {
		t.Fatalf("a fresh provider lists image state: %+v", list[0].Images)
	}
}

func TestLearnedNoIsKeptWithItsDateAndSendsNothing(t *testing.T) {
	s, st := imageProviders(t)
	if err := st.LearnNoImages(ws, "main", "a"); err != nil {
		t.Fatal(err)
	}
	m, _ := st.Images(ws, "main", "a")
	if m.Setting != provider.ImagesAuto || m.Learned != "no" || m.LearnedAt.IsZero() || m.Sends() || m.Why() == "" {
		t.Fatalf("learned = %+v", m)
	}
	// Learning again keeps the first date.
	st.LearnNoImages(ws, "main", "a")
	if again, _ := st.Images(ws, "main", "a"); !again.LearnedAt.Equal(m.LearnedAt) {
		t.Fatalf("the date moved: %v -> %v", m.LearnedAt, again.LearnedAt)
	}
	// Another model of the provider is untouched.
	if other, _ := st.Images(ws, "main", "b"); !other.Sends() || other.Learned != "" {
		t.Fatalf("b = %+v", other)
	}
	list, _ := s.Providers.Providers(ws)
	if list[0].Images["a"].Learned != "no" || len(list[0].Images) != 1 {
		t.Fatalf("clients see %+v", list[0].Images)
	}
}

// The owner's setting wins both ways, whatever was learned.
func TestOverrideWinsBothWays(t *testing.T) {
	s, st := imageProviders(t)
	st.LearnNoImages(ws, "main", "a")
	if _, err := s.Providers.SetImages(ws, "main", "a", provider.ImagesYes); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.Images(ws, "main", "a"); !m.Sends() || m.Why() != "" || m.Learned != "no" {
		t.Fatalf("yes over a learned no = %+v", m)
	}
	if _, err := s.Providers.SetImages(ws, "main", "b", provider.ImagesNo); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.Images(ws, "main", "b"); m.Sends() || m.Why() == "" {
		t.Fatalf("no on a fresh model = %+v", m)
	}
	// Back to auto: the lesson applies again; the other model is untouched.
	if _, err := s.Providers.SetImages(ws, "main", "a", provider.ImagesAuto); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.Images(ws, "main", "a"); m.Sends() {
		t.Fatalf("auto after yes forgot the lesson: %+v", m)
	}
	if m, _ := st.Images(ws, "main", "b"); m.Setting != provider.ImagesNo {
		t.Fatalf("b = %+v", m)
	}
}

func TestResetForgetsTheLessonAndKeepsTheSetting(t *testing.T) {
	s, st := imageProviders(t)
	st.LearnNoImages(ws, "main", "a")
	s.Providers.SetImages(ws, "main", "b", provider.ImagesNo)
	p, err := s.Providers.ResetImages(ws, "main", "a")
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := st.Images(ws, "main", "a"); !m.Sends() || m.Learned != "" || !m.LearnedAt.IsZero() {
		t.Fatalf("after reset = %+v", m)
	}
	if _, kept := p.Images["a"]; kept {
		t.Fatalf("an empty row is still listed: %+v", p.Images)
	}
	// A model set to "no" keeps its setting through a reset.
	st.LearnNoImages(ws, "main", "b")
	if _, err := s.Providers.ResetImages(ws, "main", "b"); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.Images(ws, "main", "b"); m.Setting != provider.ImagesNo || m.Learned != "" {
		t.Fatalf("b = %+v", m)
	}
}

func TestImageSettingIsValidated(t *testing.T) {
	s, _ := imageProviders(t)
	if _, err := s.Providers.SetImages(ws, "main", "a", "maybe"); err == nil {
		t.Error("an unknown setting was accepted")
	}
	if _, err := s.Providers.SetImages(ws, "main", " ", provider.ImagesNo); err == nil {
		t.Error("an empty model was accepted")
	}
	if _, err := s.Providers.SetImages(ws, "nope", "a", provider.ImagesNo); err == nil {
		t.Error("a missing provider was accepted")
	}
	if _, err := s.Providers.ResetImages(ws, "nope", "a"); err == nil {
		t.Error("reset on a missing provider was accepted")
	}
}

func TestMovingAProviderToAnotherEndpointForgetsTheLesson(t *testing.T) {
	s, st := imageProviders(t)
	st.LearnNoImages(ws, "main", "a")
	s.Providers.SetImages(ws, "main", "b", provider.ImagesNo)
	// Same endpoint: kept.
	s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "main", Kind: "stub", BaseURL: "http://a", Name: "Renamed"})
	if m, _ := st.Images(ws, "main", "a"); m.Learned != "no" {
		t.Fatalf("a rename forgot the lesson: %+v", m)
	}
	s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "main", Kind: "stub", BaseURL: "http://elsewhere"})
	if m, _ := st.Images(ws, "main", "a"); m.Learned != "" || !m.Sends() {
		t.Fatalf("a new endpoint kept the lesson: %+v", m)
	}
	if m, _ := st.Images(ws, "main", "b"); m.Setting != provider.ImagesNo {
		t.Fatalf("the owner's setting was lost: %+v", m)
	}
}

func TestDeletingAProviderDeletesWhatItLearned(t *testing.T) {
	s, st := imageProviders(t)
	st.LearnNoImages(ws, "main", "a")
	if err := s.Providers.Delete(ws, "main"); err != nil {
		t.Fatal(err)
	}
	s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "main", Kind: "stub", APIKey: "sk-right-1234", Models: []string{"a"}})
	if m, _ := st.Images(ws, "main", "a"); m.Learned != "" {
		t.Fatalf("a new provider with the old id inherited %+v", m)
	}
}
