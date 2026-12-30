package util

import (
	"os"
	"strings"
	"testing"
)

func TestGetConfigsPath(t *testing.T) {
	tests := []struct {
		name     string
		envValue string
		envSet   bool
		want     string
	}{
		{
			name:     "env var set with path",
			envValue: "/custom/config/path",
			envSet:   true,
			want:     "/custom/config/path",
		},
		{
			name:     "env var not set",
			envValue: "",
			envSet:   false,
			want:     ".",
		},
		{
			name:     "env var set to empty string",
			envValue: "",
			envSet:   true,
			want:     ".",
		},
	}
	const envVar = "CONFIGS_PATH"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.envSet {
				t.Setenv(envVar, tt.envValue)
			} else {
				t.Setenv(envVar, "")
				os.Unsetenv(envVar)
			}

			if got := getConfigsPath(); got != tt.want {
				t.Errorf("getConfigsPath() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseStackConfigs(t *testing.T) {
	configs, entryErrs, err := ParseStackConfigs([]byte(`
app:
  repo: produkt
  tag: v1
  compose_file: st/app.yml
  values_repo: instanz
  values_file: cluster/values.yaml
kaputt: nur-ein-text
falsch:
  repo: produkt
  prune: vielleicht
`))
	if err != nil {
		t.Fatal(err)
	}
	app := configs["app"]
	if app == nil || app.Repo != "produkt" || app.Tag != "v1" || app.ComposeFile != "st/app.yml" || app.ValuesRepo != "instanz" {
		t.Errorf("app = %+v", app)
	}
	if len(configs) != 1 {
		t.Errorf("configs = %v, want only app", configs)
	}
	if entryErrs["kaputt"] == nil || entryErrs["falsch"] == nil || len(entryErrs) != 2 {
		t.Errorf("entry errors = %v, want kaputt and falsch", entryErrs)
	}

	if _, _, err = ParseStackConfigs([]byte("app: [\n")); err == nil {
		t.Error("broken YAML: want an error for the whole file")
	}
	if _, _, err = ParseStackConfigs([]byte("- app\n")); err == nil {
		t.Error("a list instead of a map: want an error for the whole file")
	}
}

func TestCheckStacksFrom(t *testing.T) {
	original := Configs
	t.Cleanup(func() { Configs = original })
	write := func(dir, name, content string) {
		if err := os.WriteFile(dir+"/"+name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name   string
		files  map[string]string
		errSub string
	}{
		{"stacks_from alone", map[string]string{
			"config.yaml": "stacks_from:\n  repo: instanz\n  file: cluster/stacks.yaml\n",
			"repos.yaml":  "instanz:\n  url: http://git/instanz.git\n",
		}, ""},
		{"with stacks file", map[string]string{
			"config.yaml": "stacks_from:\n  repo: instanz\n  file: cluster/stacks.yaml\n",
			"repos.yaml":  "instanz:\n  url: http://git/instanz.git\n",
			"stacks.yaml": "app:\n  repo: instanz\n",
		}, "exclude each other"},
		{"with stacks in config.yaml", map[string]string{
			"config.yaml": "stacks_from:\n  repo: instanz\n  file: cluster/stacks.yaml\nstacks:\n  app:\n    repo: instanz\n",
			"repos.yaml":  "instanz:\n  url: http://git/instanz.git\n",
		}, "exclude each other"},
		{"without file", map[string]string{
			"config.yaml": "stacks_from:\n  repo: instanz\n",
			"repos.yaml":  "instanz:\n  url: http://git/instanz.git\n",
		}, "needs repo and file"},
		{"without stacks_from and without stacks file", map[string]string{
			"config.yaml": "update_interval: 10\n",
			"repos.yaml":  "instanz:\n  url: http://git/instanz.git\n",
		}, "could not load stacks file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			Configs = Config{}
			dir := t.TempDir()
			for name, content := range tt.files {
				write(dir, name, content)
			}
			t.Setenv("CONFIGS_PATH", dir)
			err := LoadConfigs()
			if tt.errSub == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if Configs.StacksFrom.Branch != "main" {
					t.Errorf("branch = %q, want default main", Configs.StacksFrom.Branch)
				}
				if Configs.StackConfigs != nil {
					t.Errorf("stacks = %v, want none at start", Configs.StackConfigs)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.errSub) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.errSub)
			}
		})
	}
}
