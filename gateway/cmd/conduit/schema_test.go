package main

// schemas/conduit.schema.json is what editors check conduit.yaml with. These
// tests keep it honest: every example in examples/ passes both the schema and
// the CLI, typos fail the schema, every field has help text, and the schema
// knows exactly the fields the CLI reads (CI runs them in the gateway job).

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// repoRoot is the repository, from gateway/cmd/conduit.
const repoRoot = "../../.."

func loadSchema(t *testing.T) (*jsonschema.Schema, map[string]any) {
	t.Helper()
	path := filepath.Join(repoRoot, "schemas", "conduit.schema.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource(schemaURL, doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile(schemaURL)
	if err != nil {
		t.Fatalf("compile %s: %v", path, err)
	}
	var plain map[string]any
	_ = json.Unmarshal(raw, &plain)
	return sch, plain
}

// yamlInstance reads YAML the way the schema sees it: as JSON values.
func yamlInstance(t *testing.T, body []byte) any {
	t.Helper()
	var v any
	if err := yaml.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

func TestSchemaIDIsWhatExportWrites(t *testing.T) {
	_, plain := loadSchema(t)
	if plain["$id"] != schemaURL {
		t.Fatalf("$id %v, export writes %s", plain["$id"], schemaURL)
	}
}

func TestExamplesPassTheSchemaAndTheCLI(t *testing.T) {
	sch, _ := loadSchema(t)
	var found []string
	err := filepath.WalkDir(filepath.Join(repoRoot, "examples"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := filepath.Ext(path)
		if ext != ".yaml" && ext != ".yml" && ext != ".json" {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// A conduit file says which schema it follows on its first line.
		if !bytes.Contains(body, []byte("schemas/conduit.schema.json")) {
			return nil
		}
		found = append(found, path)
		if err := sch.Validate(yamlInstance(t, body)); err != nil {
			t.Errorf("%s does not match the schema: %v", path, err)
		}
		l, err := loadFile(path)
		if err != nil {
			t.Errorf("conduit validate %s: %v", path, err)
			return nil
		}
		if len(l.warnings) > 0 {
			t.Errorf("%s has warnings: %+v", path, l.warnings)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("no conduit files under examples/")
	}
}

func TestSchemaRefusesWhatTheCLIRefuses(t *testing.T) {
	sch, _ := loadSchema(t)
	for name, body := range map[string]string{
		"typo":                 "version: 1\nagents:\n  a: {grnats: []}\n",
		"no grants or preset":  "version: 1\nagents:\n  a: {name: A}\n",
		"bad key":              "version: 1\nagents:\n  Bad_Key: {grants: []}\n",
		"two descriptions":     "version: 1\nagents:\n  a: {grants: [], description: x, description_file: ./x.md}\n",
		"absolute ref":         "version: 1\nagents:\n  a: {grants: [], description_file: /etc/passwd}\n",
		"long name":            "version: 1\nagents:\n  a: {grants: [], name: " + strings.Repeat("x", 81) + "}\n",
		"blank name":           "version: 1\nagents:\n  a: {grants: [], name: \" \"}\n",
		"bad tool":             "version: 1\nagents:\n  a: {grants: [Search]}\n",
		"mcp days":             "version: 1\nagents:\n  a: {grants: [], mcp_key: {days: 0}}\n",
		"adopt not an id":      "version: 1\nagents:\n  a: {grants: [], adopt: Triage bot}\n",
		"version 2":            "version: 2\n",
		"no version":           "agents: {}\n",
		"source in file":       "version: 1\nsource: {repo: x}\n",
		"policy without mode":  "version: 1\npolicies: [{tool: reset_password}]\n",
		"bad mode":             "version: 1\npolicies: [{tool: reset_password, mode: block}]\n",
		"ttl on allow":         "version: 1\npolicies: [{tool: lookup_user, mode: allow, ttl_seconds: 900}]\n",
		"distinct on deny":     "version: 1\npolicies: [{tool: lookup_user, mode: deny, require_distinct_from_creator: true}]\n",
		"short ttl":            "version: 1\npolicies: [{tool: reset_password, mode: hold, ttl_seconds: 30}]\n",
		"policy unknown field": "version: 1\npolicies: [{tool: reset_password, mode: hold, tll_seconds: 900}]\n",
	} {
		if err := sch.Validate(yamlInstance(t, []byte(body))); err == nil {
			t.Errorf("%s: the schema accepts %q", name, body)
		}
		dir := writeFiles(t, map[string]string{"c.yaml": body})
		if _, err := loadFile(filepath.Join(dir, "c.yaml")); err == nil {
			t.Errorf("%s: the CLI accepts %q", name, body)
		}
	}
}

func TestSchemaMatchesTheCLIFields(t *testing.T) {
	_, plain := loadSchema(t)
	defs := plain["$defs"].(map[string]any)
	agent := defs["agent"].(map[string]any)
	mcpKey := agent["properties"].(map[string]any)["mcp_key"].(map[string]any)
	for typ, node := range map[string]map[string]any{
		"main.fileDoc":    plain,
		"main.fileAgent":  agent,
		"main.fileMCPKey": mcpKey,
		"main.filePolicy": defs["policy"].(map[string]any),
	} {
		props := node["properties"].(map[string]any)
		var names []string
		for name, p := range props {
			names = append(names, name)
			if desc, _ := p.(map[string]any)["description"].(string); len(desc) < 10 {
				t.Errorf("%s.%s has no description, so editors show no help", typ, name)
			}
		}
		sort.Strings(names)
		want := slices.Clone(fieldsOf[typ])
		sort.Strings(want)
		if !slices.Equal(names, want) {
			t.Errorf("%s: schema has %v, the CLI reads %v", typ, names, want)
		}
		if node["additionalProperties"] != false {
			t.Errorf("%s: the schema must refuse unknown fields, like the CLI", typ)
		}
	}
}

func TestExportedFilesPassTheSchema(t *testing.T) {
	sch, _ := loadSchema(t)
	doc := &exportDoc{Version: 1, Agents: map[string]*fileAgent{
		"triage-bot": {Name: ptrTo("Triage bot"), Description: ptrTo("Routes tickets.\nNever resets."), Grants: &[]string{"search_documents"}, Groups: []string{"it"}},
		"triage-2":   {Adopt: ptrTo("0b5f2c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f"), Name: ptrTo("Triage bot"), Grants: &[]string{}},
		"reader":     {Grants: &[]string{}},
	}, Policies: []*filePolicy{
		{Tool: "reset_password", Mode: "hold", TTLSeconds: ptrTo(900), RequireDistinct: ptrTo(true)},
		{Tool: "lookup_user", Agent: ptrTo("triage-bot"), Mode: "allow"},
	}}
	b, err := exportYAML(doc, []string{schemaComment})
	if err != nil {
		t.Fatal(err)
	}
	if err := sch.Validate(yamlInstance(t, b)); err != nil {
		t.Fatalf("export output fails the schema: %v\n%s", err, b)
	}
}
