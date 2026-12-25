package workflow

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// The Go catalog is a copy of frontend/src/workflows/catalog.ts. The committed
// docs/workflows.schema.json is generated from that file, so comparing the
// two catches a type, a parameter, a help text or a limit that changed on one side.
func TestCatalogMatchesTheSchema(t *testing.T) {
	raw, err := os.ReadFile("../../docs/workflows.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Events  struct{ AdditionalProperties struct{ AllOf []branch } } `json:"events"`
			Actions struct{ AdditionalProperties struct{ AllOf []branch } } `json:"actions"`
			Limits  struct {
				Properties map[string]struct {
					Description string `json:"description"`
				}
			} `json:"limits"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	// JSON field names of the anonymous structs above are matched by case-insensitive name.
	compare := func(kind string, types []Type, branches []branch, nested bool) {
		if len(branches) != len(types) {
			t.Fatalf("%s: schema has %d types, catalog %d", kind, len(branches), len(types))
		}
		for i, ty := range types {
			b := branches[i]
			if b.If.Properties.Type.Const != ty.Name && !(ty.Name == customName && b.If.Properties.Type.Pattern != "") {
				t.Errorf("%s %d: schema says %q, catalog %q (order matters)", kind, i, b.If.Properties.Type.Const, ty.Name)
				continue
			}
			props, required := b.Then.Properties.Props, b.Then.Required
			if nested {
				props, required = b.Then.Properties.With.Properties, b.Then.Properties.With.Required
			}
			var got []string
			for name := range props {
				if name != "type" {
					got = append(got, name)
				}
			}
			var want []string
			var wantReq []string
			if !nested { // where and concurrency are on every event entry, listed in each branch without a description
				for _, p := range EventCommon {
					want = append(want, p.Name)
				}
			}
			for _, p := range ty.Params {
				want = append(want, p.Name)
				if p.Required {
					wantReq = append(wantReq, p.Name)
				}
				if props[p.Name].Description != p.Help {
					t.Errorf("%s %s.%s: help differs\nschema:  %q\ncatalog: %q", kind, ty.Name, p.Name, props[p.Name].Description, p.Help)
				}
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s %s: parameters differ: schema %v, catalog %v", kind, ty.Name, got, want)
			}
			var gotReq []string
			for _, r := range required {
				if r != "type" && r != "with" {
					gotReq = append(gotReq, r)
				}
			}
			slices.Sort(gotReq)
			slices.Sort(wantReq)
			if !slices.Equal(gotReq, wantReq) {
				t.Errorf("%s %s: required differ: schema %v, catalog %v", kind, ty.Name, gotReq, wantReq)
			}
			for _, p := range ty.Params {
				if p.Type == "enum" && !slices.Equal(props[p.Name].Enum, p.Options) {
					t.Errorf("%s %s.%s: options differ: %v / %v", kind, ty.Name, p.Name, props[p.Name].Enum, p.Options)
				}
			}
		}
	}
	compare("event", EventTypes, schema.Properties.Events.AdditionalProperties.AllOf, false)
	compare("action", ActionTypes, schema.Properties.Actions.AdditionalProperties.AllOf, true)
	if len(schema.Properties.Limits.Properties) != len(Limits) {
		t.Errorf("limits: schema has %d, catalog %d", len(schema.Properties.Limits.Properties), len(Limits))
	}
	for _, l := range Limits {
		if d := schema.Properties.Limits.Properties[l.Name].Description; d == "" || d[:len(l.Help)] != l.Help {
			t.Errorf("limit %s: help differs: %q", l.Name, d)
		}
	}
}

type branch struct {
	If struct {
		Properties struct {
			Type struct {
				Const   string `json:"const"`
				Pattern string `json:"pattern"`
			} `json:"type"`
		} `json:"properties"`
	} `json:"if"`
	Then struct {
		Properties struct {
			Props map[string]prop `json:"-"`
			With  struct {
				Properties map[string]prop `json:"properties"`
				Required   []string        `json:"required"`
			} `json:"with"`
		}
		Required []string `json:"required"`
	} `json:"then"`
}

type prop struct {
	Description string   `json:"description"`
	Enum        []string `json:"enum"`
}

// A branch's then.properties is the event's own fields for an event (next to
// "type") and { with: … } for an action: decode it both ways.
func (b *branch) UnmarshalJSON(data []byte) error {
	type plain branch
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	var extra struct {
		Then struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"then"`
	}
	if err := json.Unmarshal(data, &extra); err != nil {
		return err
	}
	p.Then.Properties.Props = map[string]prop{}
	for name, rawProp := range extra.Then.Properties {
		if name == "with" {
			continue
		}
		var pr prop
		_ = json.Unmarshal(rawProp, &pr)
		p.Then.Properties.Props[name] = pr
	}
	*b = branch(p)
	return nil
}
