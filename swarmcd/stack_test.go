package swarmcd

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/m-adawi/swarm-cd/util"
)

func boolPtr(v bool) *bool { return &v }

// test all the possible combinations of config and stack AlwaysPullContainers settings.
func TestResolveImageMode(t *testing.T) {
	tests := []struct {
		name           string
		configPull     bool
		stackPull      *bool
		expectedResult string
	}{
		// Stack setting is unset: falls back to global config
		{"config=false stack=unset", false, nil, "changed"},
		{"config=true  stack=unset", true, nil, "always"},
		// Stack setting is explicit: overrides global config
		{"config=false stack=false", false, boolPtr(false), "changed"},
		{"config=false stack=true", false, boolPtr(true), "always"},
		{"config=true  stack=false", true, boolPtr(false), "changed"},
		{"config=true  stack=true", true, boolPtr(true), "always"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Point the package-level config at a fresh Config value so
			// parallel / sequential runs don't interfere with each other.
			originalConfig := config
			config = &util.Config{AlwaysPullContainers: tt.configPull}
			t.Cleanup(func() { config = originalConfig })

			repo := &stackRepo{name: "test", path: "test", url: "", auth: nil, lock: &sync.Mutex{}, gitRepoObject: nil}
			s := newSwarmStack("test", repo, "main", "docker-compose.yaml", nil, "", false, tt.stackPull)

			got := s.resolveImageMode()
			if got != tt.expectedResult {
				t.Errorf("resolveImageMode() = %q, want %q", got, tt.expectedResult)
			}
		})
	}
}

// Non-file objects are ignored by the rotation
func TestRotateObjectsWithoutFile(t *testing.T) {
	repo := &stackRepo{name: "test", path: "test", url: "", auth: nil, lock: &sync.Mutex{}, gitRepoObject: nil}
	stack := newSwarmStack("test", repo, "main", "docker-compose.yaml", nil, "", false, nil)
	objects := map[string]any{
		"my-secret": map[string]any{"external": true},
		"my-plugin-external-secret": map[string]any{
			"driver": "my-driver", "labels": map[string]string{"my_option": "value"},
		},
	}
	err := stack.rotateObjects(objects, "secrets")
	if err != nil {
		t.Errorf("unexpected error: %s", err)
	}
}

// Secrets are discovered, external secrets are ignored
func TestSecretDiscovery(t *testing.T) {
	repo := &stackRepo{name: "test", path: "test", url: "", auth: nil, lock: &sync.Mutex{}, gitRepoObject: nil}
	stack := newSwarmStack("test", repo, "main", "stacks/docker-compose.yaml", nil, "", false, nil)
	stackString := []byte(`services:
  my-service:
    image: my-image
    secrets:
      - my-secret
      - my-external-secret
secrets:
  my-secret:
    file: secrets/secret.yaml
  my-external-secret:
    external: true
  my-plugin-external-secret:
    driver: my-driver
    labels:
      my_option: value
`)
	composeMap, err := stack.parseStackString(stackString)
	if err != nil {
		t.Errorf("unexpected error: %s", err)
		return
	}
	sopsFiles, err := discoverSecrets(composeMap, stack.composePath)
	if err != nil {
		t.Errorf("unexpected error: %s", err)
		return
	}
	if len(sopsFiles) != 1 {
		t.Errorf("unexpected number of sops files: %d", len(sopsFiles))
		return
	}
	if sopsFiles[0] != "stacks/secrets/secret.yaml" {
		t.Errorf("unexpected sops file: %s", sopsFiles[0])
	}
}

// --prune is only passed for stacks that ask for it
func TestDeployArgsPrune(t *testing.T) {
	originalConfig := config
	config = &util.Config{AlwaysPullContainers: false}
	t.Cleanup(func() { config = originalConfig })

	repo := &stackRepo{name: "test", path: "/repos/test", lock: &sync.Mutex{}}
	stack := newSwarmStack("app", repo, "main", "st/app.yml", nil, "", false, nil)

	want := "deploy --detach --with-registry-auth --resolve-image changed -c /repos/test/st/app.yml app"
	if got := strings.Join(stack.deployArgs(), " "); got != want {
		t.Errorf("deployArgs() = %q, want %q", got, want)
	}
	stack.prune = true
	want = "deploy --detach --with-registry-auth --resolve-image changed --prune -c /repos/test/st/app.yml app"
	if got := strings.Join(stack.deployArgs(), " "); got != want {
		t.Errorf("deployArgs() with prune = %q, want %q", got, want)
	}
}

func TestPruneFromConfig(t *testing.T) {
	repo := &stackRepo{name: "test", path: "test", lock: &sync.Mutex{}}
	stack := newSwarmStackFromConfig("app", repo, &util.StackConfig{Branch: "main", ComposeFile: "a.yml", Prune: true}, false)
	if !stack.prune {
		t.Errorf("prune from stack config not applied")
	}
}

// stackWithFiles creates files below a temp dir and returns a stack whose repo is that dir
func stackWithFiles(t *testing.T, files map[string]string) *swarmStack {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repo := &stackRepo{name: "test", path: dir, lock: &sync.Mutex{}}
	return newSwarmStack("app", repo, "main", "st/app.yml", nil, "", false, nil)
}

// Only configs marked x-values are rendered; the mark is removed; rotation
// hashes the rendered content, so another value gives another name
func TestRenderConfigTemplatesBeforeRotation(t *testing.T) {
	originalConfig := config
	config = &util.Config{AutoRotate: true}
	t.Cleanup(func() { config = originalConfig })

	names := map[string]string{}
	for _, gruss := range []string{"hallo", "servus"} {
		stack := stackWithFiles(t, map[string]string{
			"st/gruss.txt":  "{{ .Values.gruss }} von {{ .Values.site }}\n",
			"st/regeln.yml": "summary: '{{ $labels.instance }}'\n",
		})
		composeMap, err := stack.parseStackString([]byte(`
configs:
  gruss:
    file: ./gruss.txt
    x-values: true
  regeln:
    file: ./regeln.yml
`))
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]any{"gruss": gruss, "site": "ssk"}
		if err := stack.renderConfigTemplates(composeMap, values); err != nil {
			t.Fatalf("render: %s", err)
		}
		got, _ := os.ReadFile(filepath.Join(stack.repo.path, "st/gruss.txt"))
		if string(got) != gruss+" von ssk\n" {
			t.Errorf("rendered gruss.txt = %q", got)
		}
		regeln, _ := os.ReadFile(filepath.Join(stack.repo.path, "st/regeln.yml"))
		if string(regeln) != "summary: '{{ $labels.instance }}'\n" {
			t.Errorf("unmarked config was touched: %q", regeln)
		}
		cfg := composeMap["configs"].(map[string]any)["gruss"].(map[string]any)
		if _, ok := cfg["x-values"]; ok {
			t.Errorf("x-values not removed before deploy")
		}
		if err := stack.rotateConfigsAndSecrets(composeMap); err != nil {
			t.Fatal(err)
		}
		names[cfg["name"].(string)] = ""
	}
	if len(names) != 2 {
		t.Errorf("different values gave the same config name: %v", names)
	}
}

// A key missing in values fails instead of rendering "<no value>"
func TestRenderTemplateMissingKey(t *testing.T) {
	_, err := renderTemplate("x", []byte("name: {{ .Values.fehlt }}"), map[string]any{"da": 1}, defaultDelims)
	if err == nil {
		t.Fatal("expected an error for a missing key")
	}
}

// An external secret takes its name from values
func TestExternalSecretNameFromValues(t *testing.T) {
	out, err := renderTemplate("app", []byte("secrets:\n  token:\n    external: true\n    name: {{ .Values.secrets.token }}\n"),
		map[string]any{"secrets": map[string]any{"token": "app_token_20261228"}}, defaultDelims)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "name: app_token_20261228") {
		t.Errorf("rendered: %s", out)
	}
}

// Marked config without values_file is an error, not a silent skip
func TestRenderConfigTemplatesWithoutValues(t *testing.T) {
	stack := stackWithFiles(t, map[string]string{"st/gruss.txt": "{{ .Values.gruss }}"})
	composeMap := map[string]any{"configs": map[string]any{
		"gruss": map[string]any{"file": "./gruss.txt", "x-values": true},
	}}
	if err := stack.renderConfigTemplates(composeMap, nil); err == nil {
		t.Fatal("expected an error")
	}
}

// Other delimiters leave the file's own {{ }} alone (alertmanager.yml)
func TestRenderConfigTemplatesWithDelims(t *testing.T) {
	stack := stackWithFiles(t, map[string]string{
		"st/alertmanager.yml": "to: '[[ .Values.mail ]]'\ntext: '{{ .CommonLabels.alertname }}'\n",
	})
	composeMap, err := stack.parseStackString([]byte(`
configs:
  alertmanager:
    file: ./alertmanager.yml
    x-values:
      delims: ["[[", "]]"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := stack.renderConfigTemplates(composeMap, map[string]any{"mail": "betrieb@example.invalid"}); err != nil {
		t.Fatalf("render: %s", err)
	}
	got, _ := os.ReadFile(filepath.Join(stack.repo.path, "st/alertmanager.yml"))
	want := "to: 'betrieb@example.invalid'\ntext: '{{ .CommonLabels.alertname }}'\n"
	if string(got) != want {
		t.Errorf("rendered = %q, want %q", got, want)
	}
	if _, ok := composeMap["configs"].(map[string]any)["alertmanager"].(map[string]any)["x-values"]; ok {
		t.Errorf("x-values not removed")
	}
}

func TestParseValuesMark(t *testing.T) {
	tests := []struct {
		name   string
		mark   any
		render bool
		delims [2]string
		err    bool
	}{
		{"true", true, true, defaultDelims, false},
		{"false", false, false, defaultDelims, false},
		{"delims", map[string]any{"delims": []any{"[[", "]]"}}, true, [2]string{"[[", "]]"}, false},
		{"one delim", map[string]any{"delims": []any{"[["}}, false, [2]string{}, true},
		{"empty delim", map[string]any{"delims": []any{"", "]]"}}, false, [2]string{}, true},
		{"unknown key", map[string]any{"delims": []any{"[[", "]]"}, "x": 1}, false, [2]string{}, true},
		{"string", "yes", false, [2]string{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			render, delims, err := parseValuesMark(tt.mark)
			if (err != nil) != tt.err {
				t.Fatalf("err = %v, want error %v", err, tt.err)
			}
			if !tt.err && (render != tt.render || delims != tt.delims) {
				t.Errorf("got %v %v, want %v %v", render, delims, tt.render, tt.delims)
			}
		})
	}
}

// A marked config with x-values: false is left alone, the key is removed
func TestRenderConfigTemplatesFalse(t *testing.T) {
	stack := stackWithFiles(t, map[string]string{"st/a.txt": "{{ .x }}"})
	composeMap := map[string]any{"configs": map[string]any{
		"a": map[string]any{"file": "./a.txt", "x-values": false},
	}}
	if err := stack.renderConfigTemplates(composeMap, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(stack.repo.path, "st/a.txt"))
	if string(got) != "{{ .x }}" {
		t.Errorf("file changed: %q", got)
	}
	if _, ok := composeMap["configs"].(map[string]any)["a"].(map[string]any)["x-values"]; ok {
		t.Errorf("x-values not removed")
	}
}

// Branch or tag, values_repo needs values_file, values_branch needs values_repo
func TestConfigureRefAndValues(t *testing.T) {
	originalRepos := repos
	repos = map[string]*stackRepo{"instanz": {name: "instanz"}}
	t.Cleanup(func() { repos = originalRepos })
	tests := []struct {
		name string
		cfg  util.StackConfig
		err  bool
	}{
		{"branch", util.StackConfig{Branch: "main"}, false},
		{"tag", util.StackConfig{Tag: "v1"}, false},
		{"both", util.StackConfig{Branch: "main", Tag: "v1"}, true},
		{"none", util.StackConfig{}, true},
		{"values repo", util.StackConfig{Tag: "v1", ValuesRepo: "instanz", ValuesFile: "v.yaml"}, false},
		{"unknown values repo", util.StackConfig{Tag: "v1", ValuesRepo: "x", ValuesFile: "v.yaml"}, true},
		{"values repo without file", util.StackConfig{Tag: "v1", ValuesRepo: "instanz"}, true},
		{"values branch without repo", util.StackConfig{Tag: "v1", ValuesBranch: "main"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &swarmStack{name: "app"}
			err := configureRefAndValues(s, &tt.cfg)
			if (err != nil) != tt.err {
				t.Fatalf("err = %v, want error %v", err, tt.err)
			}
			if tt.name == "values repo" && (s.valuesRepo == nil || s.valuesBranch != "main") {
				t.Errorf("values repo not attached with branch main: %+v", s)
			}
		})
	}
}
