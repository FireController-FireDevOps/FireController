package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"
)

// These are ordinary compiled Go types, independent of generator output.
type WireLeft struct {
	Clash   string
	Tagged  string
	Shallow string
}
type WireRight struct {
	Clash     int
	Preferred bool `json:"Tagged"`
}
type WireDeep struct{ WireRight }
type WirePtr struct {
	Required string `json:"promoted"`
}
type WireFixture struct {
	WireLeft
	WireRight
	*WirePtr
	Shallow  int
	Nullable *int                   `json:"nullable"`
	Omit     *int                   `json:"omit,omitempty"`
	Zero     int                    `json:"zero,omitempty"`
	Object   struct{ Value string } `json:"object,omitempty"`
	Skip     string                 `json:"-"`
}
type WireDepthFixture struct {
	WireLeft
	WireDeep
}

func serializerFields(t *testing.T, name string) map[string]field {
	t.Helper()
	// Parse the actual compiled fixture declaration, not an independently
	// maintained AST or hard-coded expected field list.
	file, err := parser.ParseFile(token.NewFileSet(), "serialization_test.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	specs := map[string]typeSpec{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, raw := range gen.Specs {
			spec := raw.(*ast.TypeSpec)
			specs[spec.Name.Name] = typeSpec{spec: spec, pkg: "fixture"}
		}
	}
	g := &generator{packages: map[string]map[string]typeSpec{"fixture": specs}}
	fields, err := g.structFields(specs[name].spec.Type.(*ast.StructType), scope{pkg: "fixture"}, name)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]field{}
	for _, f := range fields {
		out[f.name] = f
	}
	return out
}

func TestJSONSerializerEmbeddedFieldsAndPresence(t *testing.T) {
	fields := serializerFields(t, "WireFixture")
	n := 3
	fixtures := []WireFixture{
		{},
		{WireLeft: WireLeft{Clash: "left", Tagged: "shadowed", Shallow: "shadowed"}, WireRight: WireRight{Clash: 12, Preferred: true}, WirePtr: &WirePtr{Required: "present"}, Shallow: 7, Nullable: &n, Omit: &n, Zero: 8},
	}
	seen := map[string]bool{}
	for _, fixture := range fixtures {
		b, err := json.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
		var values map[string]any
		if err = json.Unmarshal(b, &values); err != nil {
			t.Fatal(err)
		}
		for name, value := range values {
			f, ok := fields[name]
			if !ok {
				t.Fatalf("encoded field %q missing from generation", name)
			}
			seen[name] = true
			if value == nil {
				if !f.nullable {
					t.Errorf("serializer emitted null for non-nullable %q", name)
				}
				continue
			}
			kind := reflect.TypeOf(value).Kind()
			switch shapeCode(f.t) {
			case "s":
				if kind != reflect.String {
					t.Errorf("%q expected string; encoded %v", name, kind)
				}
			case "i":
				if kind != reflect.Float64 {
					t.Errorf("%q expected number; encoded %v", name, kind)
				}
			case "b":
				if kind != reflect.Bool {
					t.Errorf("%q expected bool; encoded %v", name, kind)
				}
			case "u":
				if kind != reflect.Map {
					t.Errorf("%q expected inline object; encoded %v", name, kind)
				}
			}
		}
		for name, field := range fields {
			if _, ok := values[name]; !ok && !field.optional {
				t.Errorf("serializer omitted required field %q", name)
			}
		}
	}
	for name := range fields {
		if !seen[name] {
			t.Errorf("generated field %q never encoded", name)
		}
	}
	if !fields["promoted"].optional || !fields["nullable"].nullable || fields["nullable"].optional || !fields["omit"].optional || fields["omit"].nullable || fields["object"].optional {
		t.Fatal("pointer presence or omitempty semantics do not match wire fixtures")
	}

	// A later tagged candidate cannot take a shallower untagged field's name.
	depth := serializerFields(t, "WireDepthFixture")
	b, err := json.Marshal(WireDepthFixture{WireLeft: WireLeft{Tagged: "shallower", Clash: "left"}})
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err = json.Unmarshal(b, &value); err != nil {
		t.Fatal(err)
	}
	if value["Tagged"] != "shallower" || value["Clash"] != "left" || shapeCode(depth["Tagged"].t) != "s" || shapeCode(depth["Clash"].t) != "s" {
		t.Fatal("shallower wire field was not selected")
	}
}
