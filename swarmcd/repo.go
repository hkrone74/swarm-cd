package swarmcd

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
)

type stackRepo struct {
	name          string
	lock          *sync.Mutex
	url           string
	gitRepoObject *git.Repository
	auth          *http.BasicAuth
	path          string
}

func newStackRepo(name string, path string, url string, auth *http.BasicAuth) (*stackRepo, error) {
	var repo *git.Repository
	cloneOptions := &git.CloneOptions{
		URL:  url,
		Auth: auth,
	}
	repo, err := git.PlainClone(path, false, cloneOptions)

	if err != nil {
		if errors.Is(err, git.ErrRepositoryAlreadyExists) {
			repo, err = git.PlainOpen(path)
			if err != nil {
				return nil, fmt.Errorf("could not open existing repo %s: %w", name, err)
			}
		} else {
			// we get this error when provided creds are invalid
			// which can mislead users into thinking they
			// haven't provided creds correctly
			if err.Error() == "authentication required" {
				err = fmt.Errorf("authentication failed")
			}
			return nil, fmt.Errorf("could not clone repo %s: %w", name, err)
		}
	}
	return &stackRepo{
		name:          name,
		path:          path,
		url:           url,
		auth:          auth,
		lock:          &sync.Mutex{},
		gitRepoObject: repo,
	}, nil
}

// gitRef names what a stack follows: a branch or a tag (exactly one of both)
type gitRef struct {
	branch string
	tag    string
}

func (ref gitRef) String() string {
	if ref.tag != "" {
		return "tag " + ref.tag
	}
	return "branch " + ref.branch
}

func (ref gitRef) referenceName() plumbing.ReferenceName {
	if ref.tag != "" {
		return plumbing.NewTagReferenceName(ref.tag)
	}
	return plumbing.NewRemoteReferenceName("origin", ref.branch)
}

// fetch gets all branches and tags from origin. Tags are fetched with
// force, so a moved tag is followed too.
func (repo *stackRepo) fetch() error {
	err := repo.gitRepoObject.Fetch(&git.FetchOptions{
		RemoteName: "origin",
		Auth:       repo.auth,
		RefSpecs: []gitconfig.RefSpec{
			"+refs/heads/*:refs/remotes/origin/*",
			"+refs/tags/*:refs/tags/*",
		},
		Force: true,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		// we get this error when provided creds are invalid
		// which can mislead users into thinking they
		// haven't provided creds correctly
		if err.Error() == "authentication required" {
			err = fmt.Errorf("authentication failed")
		}
		return fmt.Errorf("could not fetch %s repo: %w", repo.name, err)
	}
	return nil
}

// resolve returns the commit a ref points to. Annotated tags are peeled.
func (repo *stackRepo) resolve(ref gitRef) (*object.Commit, error) {
	hash, err := repo.gitRepoObject.ResolveRevision(plumbing.Revision(ref.referenceName()))
	if err != nil {
		return nil, fmt.Errorf("could not resolve %s in %s repo: %w", ref, repo.name, err)
	}
	commit, err := repo.gitRepoObject.CommitObject(*hash)
	if err != nil {
		return nil, fmt.Errorf("could not read commit of %s in %s repo: %w", ref, repo.name, err)
	}
	return commit, nil
}

// pullChanges fetches and checks out the commit the ref points to
// (detached). Local changes in the checkout (rendered compose and config
// files) are thrown away.
func (repo *stackRepo) pullChanges(ref gitRef) (revision string, err error) {
	log := logger.With(slog.String("repo", repo.name), slog.String("ref", ref.String()))

	log.Debug("fetching changes...")
	if err = repo.fetch(); err != nil {
		return "", err
	}
	commit, err := repo.resolve(ref)
	if err != nil {
		return "", err
	}
	log.Debug("checking out...", "commit", commit.Hash.String()[:8])
	workTree, err := repo.gitRepoObject.Worktree()
	if err != nil {
		return "", fmt.Errorf("could not get %s repo worktree: %w", repo.name, err)
	}
	err = workTree.Checkout(&git.CheckoutOptions{Hash: commit.Hash, Force: true})
	if err != nil {
		return "", fmt.Errorf("could not checkout %s in %s: %w", ref, repo.name, err)
	}
	return commit.Hash.String()[:8], nil
}
