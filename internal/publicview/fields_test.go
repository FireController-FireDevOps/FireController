package publicview

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestEveryFieldHasARule fails when the service starts to send a new field in
// an answer visitors get. Decide in fields.go whether a stranger may read it.
func TestEveryFieldHasARule(t *testing.T) {
	source, err := os.ReadFile("../../webapp/src/generated/api-types.ts")
	if err != nil {
		t.Fatal(err)
	}
	_, shapes, found := strings.Cut(string(source), "export const apiShapes = {")
	if !found {
		t.Fatal("the generated answer shapes moved")
	}
	line := regexp.MustCompile(`(?m)^  (\w+): \{(.*)\},?$`)
	field := regexp.MustCompile(`(\w+): '([^']*)'`)
	answers := map[string]map[string]string{}
	for _, match := range line.FindAllStringSubmatch(shapes, -1) {
		answers[match[1]] = map[string]string{}
		for _, one := range field.FindAllStringSubmatch(match[2], -1) {
			answers[match[1]][one[1]] = one[2]
		}
	}
	used := map[string]bool{}
	var visit func(string)
	visit = func(shape string) {
		if used[shape] {
			return
		}
		used[shape] = true
		sent := answers[shape]
		if sent == nil {
			t.Fatalf("%s isn't an answer the service sends", shape)
		}
		for name, code := range sent {
			rule, ok := fields[shape][name]
			if !ok {
				t.Errorf("%s.%s has no rule: may a signed-out visitor read it?", shape, name)
				continue
			}
			_, nested, isObject := strings.Cut(code, "@")
			inner, points := shapeName(rule)
			switch {
			case points && (!isObject || inner != nested):
				t.Errorf("%s.%s is %q, not a %s", shape, name, code, inner)
			case points:
				visit(inner)
			case isObject && rule != omit && rule != blank, strings.Contains(code, "{}") && rule != omit:
				t.Errorf("%s.%s holds more fields, so %q isn't enough", shape, name, rule)
			case rule == omit && !strings.HasPrefix(code, "?"):
				t.Errorf("%s.%s is always sent, so the page needs it blank", shape, name)
			}
		}
		for name := range fields[shape] {
			if _, ok := sent[name]; !ok {
				t.Errorf("%s.%s has a rule but is never sent", shape, name)
			}
		}
	}
	for _, allowed := range reads {
		if (allowed.shape == "") == (allowed.item == "") {
			t.Fatalf("%s needs one shape", allowed.path)
		}
		visit(allowed.shape + allowed.item)
	}
	for shape := range fields {
		if !used[shape] {
			t.Errorf("%s has rules but no page uses it", shape)
		}
	}
}

func TestFilterSendsNothingWithoutARule(t *testing.T) {
	out, err := (filter{slug: "public"}).object(object{"id": "", "project_id": "project_private", "name": "Dot", "host": "PRIVATE"}, "Worker")
	if err != nil || len(out) != 3 || out["project_id"] != "public" {
		t.Fatalf("%v %v", out, err)
	}
	if _, err := (filter{}).object(object{"name": object{"host": "PRIVATE"}}, "Worker"); err == nil {
		t.Fatal("a whole object got through a plain field")
	}
}

func TestWorkerManagementStaysPrivate(t *testing.T) {
	in := object{
		"id": "", "project_id": "project_private", "name": "Helper",
		"management":  object{"last_contact": "private", "note_ids": []string{"private"}},
		"worker_type": "temporary",
	}
	got, err := (filter{slug: "public"}).object(in, "Worker")
	if err != nil || got["name"] != "Helper" {
		t.Fatalf("public name missing: %v %v", got, err)
	}
	if _, present := got["management"]; present {
		t.Fatal("visitor received private worker management details")
	}
	if _, present := got["worker_type"]; present {
		t.Fatal("visitor received private worker type")
	}
}
