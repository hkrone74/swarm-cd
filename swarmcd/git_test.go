package swarmcd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
)

// go-git's file transport runs git-upload-pack; the CI image has no git.
// The in-process server serves local repos without it.
func init() {
	client.InstallProtocol("file", server.DefaultServer)
}

var signature = &object.Signature{Name: "test", Email: "test@example.invalid", When: time.Unix(0, 0)}

// remote is a local repo standing in for the git server
type remote struct {
	t    *testing.T
	dir  string
	repo *git.Repository
}

func newRemote(t *testing.T) *remote {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName("main")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &remote{t: t, dir: dir, repo: repo}
}

// url points the in-process server at the .git directory (it expects a bare layout)
func (r *remote) url() string { return "file://" + filepath.Join(r.dir, ".git") }

// commit writes files and commits them, returning the short hash
func (r *remote) commit(files map[string]string) string {
	r.t.Helper()
	worktree, err := r.repo.Worktree()
	if err != nil {
		r.t.Fatal(err)
	}
	for name, content := range files {
		p := filepath.Join(r.dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			r.t.Fatal(err)
		}
		if _, err := worktree.Add(name); err != nil {
			r.t.Fatal(err)
		}
	}
	hash, err := worktree.Commit("commit", &git.CommitOptions{Author: signature})
	if err != nil {
		r.t.Fatal(err)
	}
	return hash.String()[:8]
}

// tag sets a tag on HEAD, replacing an existing one (a moved tag)
func (r *remote) tag(name string, annotated bool) {
	r.t.Helper()
	_ = r.repo.DeleteTag(name)
	head, err := r.repo.Head()
	if err != nil {
		r.t.Fatal(err)
	}
	var opts *git.CreateTagOptions
	if annotated {
		opts = &git.CreateTagOptions{Tagger: signature, Message: name}
	}
	if _, err := r.repo.CreateTag(name, head.Hash(), opts); err != nil {
		r.t.Fatal(err)
	}
}

func cloneRemote(t *testing.T, name string, r *remote) *stackRepo {
	t.Helper()
	repo, err := newStackRepo(name, filepath.Join(t.TempDir(), name), r.url(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func readCheckout(t *testing.T, repo *stackRepo, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repo.path, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Lightweight, annotated and moved tags and branches resolve to their
// commit; local changes in the checkout are thrown away
func TestPullChangesTagsAndBranch(t *testing.T) {
	r := newRemote(t)
	a := r.commit(map[string]string{"stand": "a"})
	r.tag("v1", false)
	b := r.commit(map[string]string{"stand": "b"})
	r.tag("v2", true)
	c := r.commit(map[string]string{"stand": "c"})
	repo := cloneRemote(t, "produkt", r)

	for _, tc := range []struct {
		ref  gitRef
		want string
		file string
	}{
		{gitRef{tag: "v1"}, a, "a"},
		{gitRef{tag: "v2"}, b, "b"},
		{gitRef{branch: "main"}, c, "c"},
	} {
		got, err := repo.pullChanges(tc.ref)
		if err != nil {
			t.Fatalf("%s: %s", tc.ref, err)
		}
		if got != tc.want || readCheckout(t, repo, "stand") != tc.file {
			t.Errorf("%s: revision %s, file %q; want %s, %q", tc.ref, got, readCheckout(t, repo, "stand"), tc.want, tc.file)
		}
	}

	// a commit on main does not move a tag
	d := r.commit(map[string]string{"stand": "d"})
	if got, _ := repo.pullChanges(gitRef{tag: "v2"}); got != b {
		t.Errorf("v2 after a commit on main: %s, want %s", got, b)
	}

	// a moved tag is followed, local changes are discarded
	r.tag("v2", true)
	if err := os.WriteFile(filepath.Join(repo.path, "stand"), []byte("lokal"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := repo.pullChanges(gitRef{tag: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	if got != d || readCheckout(t, repo, "stand") != "d" {
		t.Errorf("moved v2: revision %s, file %q; want %s, \"d\"", got, readCheckout(t, repo, "stand"), d)
	}

	if _, err := repo.pullChanges(gitRef{tag: "v9"}); err == nil {
		t.Errorf("unknown tag: no error")
	}
}

// Values come from the branch head, even when the same repo is checked out
// at a tag for a stack, and the checkout is left alone
func TestFetchValuesFromBranchNotWorktree(t *testing.T) {
	r := newRemote(t)
	r.commit(map[string]string{"values.yaml": "gruss: alt\n", "app.yml": "services: {}\n"})
	r.tag("v1", false)
	neu := r.commit(map[string]string{"values.yaml": "gruss: neu\n"})
	repo := cloneRemote(t, "instanz", r)
	if _, err := repo.pullChanges(gitRef{tag: "v1"}); err != nil {
		t.Fatal(err)
	}

	stack := &swarmStack{name: "app", repo: repo, valuesRepo: repo, valuesBranch: "main", valuesFile: "/values.yaml"}
	other := &swarmStack{name: "fehlt", repo: repo, valuesRepo: repo, valuesBranch: "main", valuesFile: "gibtsnicht.yaml"}
	snapshots := fetchValues([]*swarmStack{stack, other}, nil)
	if len(snapshots) != 1 {
		t.Fatalf("one source expected, got %d", len(snapshots))
	}
	snapshot := snapshots[valuesSource{repo: repo, branch: "main"}]
	if snapshot.revision != neu {
		t.Errorf("values revision %s, want %s", snapshot.revision, neu)
	}
	values, err := stack.readValues(snapshot)
	if err != nil || values["gruss"] != "neu" {
		t.Errorf("values %v, err %v; want gruss: neu", values, err)
	}
	if readCheckout(t, repo, "values.yaml") != "gruss: alt\n" {
		t.Errorf("checkout at v1 was changed")
	}
	if _, err := other.readValues(snapshot); err == nil {
		t.Errorf("missing values file: no error")
	}
}

// A stack waits only for its own repo: with the values repo locked (as by
// a long fetch), the stack still runs to its end
func TestUpdateStackDoesNotLockValuesRepo(t *testing.T) {
	produkt := newRemote(t)
	produkt.commit(map[string]string{"app.yml": "services:\n  app:\n    image: busybox\n    environment:\n      X: \"{{ .Values.fehlt }}\"\n"})
	instanz := newRemote(t)
	instanz.commit(map[string]string{"values.yaml": "da: 1\n"})
	stackRepo := cloneRemote(t, "produkt", produkt)
	valuesRepo := cloneRemote(t, "instanz", instanz)

	stack := newSwarmStack("app", stackRepo, "main", "app.yml", nil, "values.yaml", false, nil)
	stack.valuesRepo, stack.valuesBranch = valuesRepo, "main"
	stackStatus["app"] = &StackStatus{}
	t.Cleanup(func() { delete(stackStatus, "app") })
	snapshot := fetchValues([]*swarmStack{stack}, nil)[valuesSource{repo: valuesRepo, branch: "main"}]

	valuesRepo.lock.Lock()
	defer valuesRepo.lock.Unlock()
	done := make(chan struct{})
	go func() {
		updateStackThread(stack, snapshot)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("stack waited for the locked values repo")
	}
	// it ends with the render error of the missing key, before any deploy
	if stackStatus["app"].Error == "" {
		t.Errorf("expected the missing key to fail the stack")
	}
}

// A failed values fetch fails every stack using it, with the cause
func TestUpdateStackWithFailedValues(t *testing.T) {
	produkt := newRemote(t)
	produkt.commit(map[string]string{"app.yml": "services: {}\n"})
	stack := newSwarmStack("app", cloneRemote(t, "produkt", produkt), "main", "app.yml", nil, "values.yaml", false, nil)
	stack.valuesRepo, stack.valuesBranch = &stackRepo{name: "instanz"}, "main"
	_, _, err := stack.updateStack(&valuesSnapshot{err: os.ErrNotExist})
	if err == nil {
		t.Fatal("expected an error")
	}
}
