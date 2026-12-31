package swarmcd

import (
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/docker/cli/cli/compose/loader"
	composetypes "github.com/docker/cli/cli/compose/types"
	"github.com/goccy/go-yaml"
)

// Strings that goccy/go-yaml v1.12 writes so that Docker reads something
// else: another type, a nested list, a mapping key or a syntax error.
var ambiguousStrings = []string{
	"-", "- x", "?", "? a", "~", "null", "Null", "NULL", "1e3", ".inf", "-.inf", ".nan", ".NaN",
	"\t", "<<", "\x01", "\u2028",
	// only as keys: as values they are written as block scalars
	"a\nb", "a\n",
}

// Strings that are already written correctly; they stay as they are.
var plainStrings = []string{
	"-q", "--", "yes", "on", "off", "true", "0400", "08", "0x1F", "1_000", "a: b", "*a", "&a", "!a", "a #b", "#a",
	"[a]", "{a}", "a,b", "'", "\"", "", " a", "a ", "a\tb", "2024-01-01", "12:30", "${VAR}", "$$",
	"ä€", "a\"b", "a\\b", "http://127.0.0.1:3002/health", "Host(`github-gate.ssk.internal`)",
}

// A string stays the same string, as a value, as a list item and as a key,
// when the stack is written like a deploy does and read back with the
// parser of docker stack deploy
func TestMarshalStackKeepsStrings(t *testing.T) {
	for _, s := range append(append([]string{}, ambiguousStrings...), plainStrings...) {
		t.Run(strconv.Quote(s), func(t *testing.T) {
			composeMap := map[string]any{
				"x-value": s,
				"x-list":  []any{"CMD", s, "end"},
				"x-keys":  map[string]any{"a": map[string]any{s: s}},
			}
			written, err := marshalStack(composeMap)
			if err != nil {
				t.Fatalf("marshalStack: %s", err)
			}
			read, err := loader.ParseYAML(written)
			if err != nil {
				t.Fatalf("docker cannot parse the written stack: %s\n%s", err, written)
			}
			if !reflect.DeepEqual(read, composeMap) {
				t.Errorf("does not come back as written:\n%s", written)
			}
		})
	}
}

// The healthcheck that failed on hermes gets through parsing, writing and Docker's
// validation of the stack
func TestMarshalStackHealthcheck(t *testing.T) {
	repo := &stackRepo{name: "test", path: "test", lock: &sync.Mutex{}}
	stack := newSwarmStack("test", repo, "main", "stack.yml", nil, "", false, nil)
	composeMap, err := stack.parseStackString([]byte(`services:
  app:
    image: app
    healthcheck:
      test: ["CMD", "wget", "-q", "-O", "-", "http://127.0.0.1:3002/health"]
    environment:
      EMPTY: "~"
      NOTHING: "null"
`))
	if err != nil {
		t.Fatal(err)
	}
	written, err := marshalStack(composeMap)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := loader.ParseYAML(written)
	if err != nil {
		t.Fatalf("docker cannot parse the written stack: %s\n%s", err, written)
	}
	project, err := loader.Load(composetypes.ConfigDetails{
		WorkingDir:  ".",
		ConfigFiles: []composetypes.ConfigFile{{Filename: "stack.yml", Config: parsed}},
		Environment: map[string]string{},
	})
	if err != nil {
		t.Fatalf("docker rejects the written stack: %s\n%s", err, written)
	}
	service := project.Services[0]
	want := []string{"CMD", "wget", "-q", "-O", "-", "http://127.0.0.1:3002/health"}
	if !reflect.DeepEqual([]string(service.HealthCheck.Test), want) {
		t.Errorf("healthcheck test = %q, want %q", service.HealthCheck.Test, want)
	}
	if v := service.Environment["EMPTY"]; v == nil || *v != "~" {
		t.Errorf("EMPTY = %v, want \"~\"", v)
	}
	if v := service.Environment["NOTHING"]; v == nil || *v != "null" {
		t.Errorf("NOTHING = %v, want \"null\"", v)
	}
}

// A stack without ambiguous strings is written byte for byte as before, so
// its deploy hash does not change
func TestMarshalStackUnchangedWithoutAmbiguousStrings(t *testing.T) {
	repo := &stackRepo{name: "test", path: "test", lock: &sync.Mutex{}}
	stack := newSwarmStack("test", repo, "main", "stack.yml", nil, "", false, nil)
	composeMap, err := stack.parseStackString([]byte(`services:
  app:
    image: registry.example:5000/app:1.2@sha256:0123
    command: ["/app/start.sh", "--port", "8080"]
    environment:
      - MODE=production
      - EMPTY=
    secrets:
      - { source: app_token, target: token, uid: "10000", mode: 0400 }
    healthcheck:
      test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8080/health"]
      interval: 30s
    deploy:
      replicas: 2
      restart_policy: { condition: any, delay: 5s }
      labels:
        - traefik.http.routers.app.rule=Host(` + "`app.example`" + `)
        io.example.flag: "true"
    networks: [overlay]
secrets:
  app_token: { external: true }
networks:
  overlay:
    external: true
`))
	if err != nil {
		t.Fatal(err)
	}
	before, err := yaml.Marshal(composeMap)
	if err != nil {
		t.Fatal(err)
	}
	after, err := marshalStack(composeMap)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("written stack changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// Strings that are only ambiguous as keys stay as they are when they are
// values, and the plain strings stay as they are everywhere: their stacks
// keep their deploy hash
func TestMarshalStackQuotesOnlyWhereNeeded(t *testing.T) {
	multiLine := []string{"a\nb", "a\n", "line one\nline two\n"}
	for _, s := range append(multiLine, plainStrings...) {
		composeMap := map[string]any{"x-value": s, "x-list": []any{s}}
		if !strings.Contains(s, "\n") {
			composeMap["x-keys"] = map[string]any{s: "v"}
		}
		before, err := yaml.Marshal(composeMap)
		if err != nil {
			t.Fatal(err)
		}
		after, err := marshalStack(composeMap)
		if err != nil {
			t.Fatal(err)
		}
		if string(before) != string(after) {
			t.Errorf("%q is written differently:\nbefore:\n%s\nafter:\n%s", s, before, after)
		}
	}
}
