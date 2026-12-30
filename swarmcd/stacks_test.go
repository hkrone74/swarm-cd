package swarmcd

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/m-adawi/swarm-cd/util"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

var testTime = time.Unix(1000, 0)
var errTest = errors.New("test")

// isolate gives a test its own set of stacks, repos, config, state and metrics
func isolate(t *testing.T, testRepos map[string]*stackRepo) {
	t.Helper()
	origStacks, origConfigs, origStatus := stacks, stackConfigs, stackStatus
	origRepos, origConfig, origState := repos, config, deployedStacks
	origMetrics, origStacksFile := metrics, stacksFile
	t.Cleanup(func() {
		stacks, stackConfigs, stackStatus = origStacks, origConfigs, origStatus
		repos, config, deployedStacks = origRepos, origConfig, origState
		metrics, stacksFile = origMetrics, origStacksFile
	})
	stacks, stackConfigs, stackStatus = nil, map[string]*util.StackConfig{}, map[string]*StackStatus{}
	repos = testRepos
	config = &util.Config{}
	deployedStacks, _ = loadDeployState("")
	metrics = newStackMetrics()
	stacksFile = newStacksFileMetrics()
	stacksFile.register(metrics.registry)
}

func stackNames() string {
	var names []string
	for _, s := range stacks {
		names = append(names, s.name+"@"+s.ref().String())
	}
	return strings.Join(names, ",")
}

func findStack(name string) *swarmStack {
	for _, s := range stacks {
		if s.name == name {
			return s
		}
	}
	return nil
}

func TestApplyStackConfigs(t *testing.T) {
	isolate(t, map[string]*stackRepo{"produkt": {name: "produkt", url: "http://produkt"}, "instanz": {name: "instanz", url: "http://instanz"}})
	cfg := func(tag string) *util.StackConfig {
		return &util.StackConfig{Repo: "produkt", Tag: tag, ComposeFile: "st/app.yml"}
	}

	// start: two stacks are added
	if errs := applyStackConfigs(map[string]*util.StackConfig{"app": cfg("v1"), "neben": cfg("v1")}, nil); len(errs) != 0 {
		t.Fatal(errs)
	}
	if got := stackNames(); got != "app@tag v1,neben@tag v1" {
		t.Fatalf("stacks = %s", got)
	}
	appBefore, nebenBefore := findStack("app"), findStack("neben")
	metrics.recordCheck("neben", true, "aaaa1111", nil, testTime)

	// a changed tag replaces app, neben stays the same object
	if errs := applyStackConfigs(map[string]*util.StackConfig{"app": cfg("v2"), "neben": cfg("v1")}, nil); len(errs) != 0 {
		t.Fatal(errs)
	}
	if got := stackNames(); got != "app@tag v2,neben@tag v1" {
		t.Errorf("stacks = %s", got)
	}
	if findStack("app") == appBefore || findStack("neben") != nebenBefore {
		t.Error("want app rebuilt and neben untouched")
	}

	// an invalid entry for app keeps its last valid one; a new invalid
	// entry is not added; neben is untouched
	errs := applyStackConfigs(map[string]*util.StackConfig{
		"app":   {Repo: "produkt", Tag: "v3", Branch: "main"},
		"neben": cfg("v1"),
		"neu":   {Repo: "gibtsnicht", Branch: "main"},
	}, nil)
	if len(errs) != 2 {
		t.Errorf("errors = %v, want two", errs)
	}
	if got := stackNames(); got != "app@tag v2,neben@tag v1" {
		t.Errorf("stacks = %s, want app kept on v2 and neu left out", got)
	}

	// an entry that did not decode keeps its stack too
	errs = applyStackConfigs(map[string]*util.StackConfig{"neben": cfg("v1")}, map[string]error{"app": errTest})
	if len(errs) != 1 || stackNames() != "app@tag v2,neben@tag v1" {
		t.Errorf("errors = %v, stacks = %s", errs, stackNames())
	}

	// neben removed: no longer managed, no status, no metrics
	if errs := applyStackConfigs(map[string]*util.StackConfig{"app": cfg("v2")}, nil); len(errs) != 0 {
		t.Fatal(errs)
	}
	if got := stackNames(); got != "app@tag v2" {
		t.Errorf("stacks = %s", got)
	}
	if _, ok := GetStackStatus()["neben"]; ok {
		t.Error("neben still has a status")
	}
	if n := testutil.CollectAndCount(metrics.deployedInfo); n != 0 {
		t.Errorf("deployed_info series = %d, want 0 after removing neben", n)
	}
	if n := testutil.CollectAndCount(metrics.failing); n != 1 {
		t.Errorf("failing series = %d, want only app", n)
	}

	// added again, it starts from the persisted state
	if errs := applyStackConfigs(map[string]*util.StackConfig{"app": cfg("v2"), "neben": cfg("v1")}, nil); len(errs) != 0 {
		t.Fatal(errs)
	}
	if status := GetStackStatus()["neben"]; status == nil || status.RepoURL != "http://produkt" {
		t.Errorf("neben status = %+v", status)
	}
}

// The stacks file is read from the branch head every round; a broken file
// keeps the last valid set and shows in the metrics until it is fixed
func TestRefreshStacks(t *testing.T) {
	instanz := newRemote(t)
	instanz.commit(map[string]string{"cluster/stacks.yaml": "app:\n  repo: instanz\n  tag: v1\n  compose_file: app.yml\n"})
	instanzRepo := cloneRemote(t, "instanz", instanz)
	isolate(t, map[string]*stackRepo{"instanz": instanzRepo})
	config.StacksFrom = &util.StacksFromConfig{Repo: "instanz", Branch: "main", File: "/cluster/stacks.yaml"}

	if fetched := refreshStacks(); fetched != instanzRepo {
		t.Errorf("fetched = %v, want the instanz repo", fetched)
	}
	if got := stackNames(); got != "app@tag v1" {
		t.Fatalf("stacks = %s", got)
	}
	if got := testutil.ToFloat64(stacksFile.failing); got != 0 {
		t.Errorf("failing = %v, want 0", got)
	}

	rev := instanz.commit(map[string]string{"cluster/stacks.yaml": "app: [\n"})
	refreshStacks()
	if got := stackNames(); got != "app@tag v1" {
		t.Errorf("stacks = %s, want the last valid set", got)
	}
	if got := testutil.ToFloat64(stacksFile.failing); got != 1 {
		t.Errorf("failing = %v, want 1", got)
	}
	if got := testutil.ToFloat64(stacksFile.info.WithLabelValues(rev)); got != 1 {
		t.Errorf("info{revision=%s} = %v, want 1", rev, got)
	}

	instanz.commit(map[string]string{"cluster/stacks.yaml": "app:\n  repo: instanz\n  tag: v2\n  compose_file: app.yml\nneben:\n  repo: instanz\n  branch: main\n  compose_file: neben.yml\n"})
	refreshStacks()
	if got := stackNames(); got != "app@tag v2,neben@branch main" {
		t.Errorf("stacks = %s", got)
	}
	if got := testutil.ToFloat64(stacksFile.failing); got != 0 {
		t.Errorf("failing after the fix = %v, want 0", got)
	}

	// a missing file is a failure as well, and changes nothing
	instanz.commit(map[string]string{"cluster/anders.yaml": "x: 1\n"})
	config.StacksFrom.File = "cluster/weg.yaml"
	refreshStacks()
	if got := testutil.ToFloat64(stacksFile.failing); got != 1 || stackNames() != "app@tag v2,neben@branch main" {
		t.Errorf("failing = %v, stacks = %s", got, stackNames())
	}
}

// The repo with the stacks file is fetched once per round, also when it is
// the values repo
func TestFetchValuesSkipsFetchedRepo(t *testing.T) {
	instanz := newRemote(t)
	instanz.commit(map[string]string{"values.yaml": "a: 1\n"})
	valuesRepo := cloneRemote(t, "instanz", instanz)
	stack := &swarmStack{name: "app", valuesRepo: valuesRepo, valuesBranch: "main", valuesFile: "values.yaml"}

	rev := instanz.commit(map[string]string{"values.yaml": "a: 2\n"})
	// not fetched again: the snapshot still shows the clone's state
	snapshot := fetchValues([]*swarmStack{stack}, valuesRepo)[valuesSource{repo: valuesRepo, branch: "main"}]
	if snapshot.revision == rev {
		t.Errorf("values repo was fetched again")
	}
	snapshot = fetchValues([]*swarmStack{stack}, nil)[valuesSource{repo: valuesRepo, branch: "main"}]
	if snapshot.revision != rev {
		t.Errorf("revision = %s, want %s", snapshot.revision, rev)
	}
}
