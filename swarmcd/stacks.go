package swarmcd

import (
	"fmt"
	"reflect"
	"sort"
	"sync"

	"github.com/m-adawi/swarm-cd/util"
)

// The managed stacks. They change only between rounds, in the goroutine of
// Run (with stacks_from) or in Init; the workers and the web server read
// the status concurrently, hence the lock around stackStatus.
var stacks []*swarmStack

// stackConfigs holds the entry each managed stack was built from, to tell
// a changed entry from an unchanged one
var stackConfigs = map[string]*util.StackConfig{}

var statusLock sync.RWMutex
var stackStatus = map[string]*StackStatus{}

// newStack builds a stack from its entry in stacks.yaml
func newStack(name string, stackConfig *util.StackConfig) (*swarmStack, error) {
	stackRepo, ok := repos[stackConfig.Repo]
	if !ok {
		return nil, fmt.Errorf("no such repo: %s", stackConfig.Repo)
	}
	swarmStack := newSwarmStackFromConfig(name, stackRepo, stackConfig, config.SopsSecretsDiscovery)
	if err := configureRefAndValues(swarmStack, stackConfig); err != nil {
		return nil, err
	}
	return swarmStack, nil
}

// manageStack puts a new or changed stack under management. The status
// and the metrics of a changed stack carry on.
func manageStack(swarmStack *swarmStack, stackConfig *util.StackConfig) {
	_, known := stackConfigs[swarmStack.name]
	stackConfigs[swarmStack.name] = stackConfig
	statusLock.Lock()
	status, ok := stackStatus[swarmStack.name]
	if !ok {
		status = &StackStatus{}
		stackStatus[swarmStack.name] = status
	}
	status.RepoURL = swarmStack.repo.url
	statusLock.Unlock()
	if !known {
		metrics.initStack(swarmStack.name, deployedStacks.deployed(swarmStack.name))
	}
}

// unmanageStack drops a stack: it keeps running in the swarm, but SwarmCD
// no longer checks it, shows it or serves its metrics
func unmanageStack(name string) {
	delete(stackConfigs, name)
	statusLock.Lock()
	delete(stackStatus, name)
	statusLock.Unlock()
	metrics.removeStack(name)
}

// applyStackConfigs brings the managed stacks in line with a stacks file:
// new entries are added, changed ones replaced, missing ones dropped. An
// invalid entry does not touch the others; the stack it names keeps its
// last valid entry, if it had one. Returns the errors of invalid entries.
func applyStackConfigs(newConfigs map[string]*util.StackConfig, entryErrs map[string]error) []error {
	current := map[string]*swarmStack{}
	for _, swarmStack := range stacks {
		current[swarmStack.name] = swarmStack
	}
	var errs []error
	var next []*swarmStack
	keep := func(name string) {
		if swarmStack, ok := current[name]; ok {
			next = append(next, swarmStack)
			logger.Warn(fmt.Sprintf("%s stack keeps its last valid entry", name))
		}
	}

	for _, name := range sortedKeys(entryErrs) {
		errs = append(errs, fmt.Errorf("invalid entry for %s stack: %w", name, entryErrs[name]))
		keep(name)
	}
	for _, name := range sortedKeys(newConfigs) {
		stackConfig := newConfigs[name]
		if old, ok := current[name]; ok && reflect.DeepEqual(stackConfigs[name], stackConfig) {
			next = append(next, old)
			continue
		}
		swarmStack, err := newStack(name, stackConfig)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid entry for %s stack: %w", name, err))
			keep(name)
			continue
		}
		if _, ok := current[name]; ok {
			logger.Info(fmt.Sprintf("%s stack changed in the stacks file, the new entry applies from this round", name))
		} else {
			logger.Info(fmt.Sprintf("%s stack added from the stacks file", name))
		}
		manageStack(swarmStack, stackConfig)
		next = append(next, swarmStack)
	}

	for _, name := range sortedKeys(current) {
		_, listed := newConfigs[name]
		_, invalid := entryErrs[name]
		if !listed && !invalid {
			logger.Warn(fmt.Sprintf("%s stack removed from the stacks file: no longer managed, it keeps running in the swarm", name))
			unmanageStack(name)
		}
	}

	sort.Slice(next, func(i, j int) bool { return next[i].name < next[j].name })
	stacks = next
	return errs
}

// refreshStacks reads the stacks file named by stacks_from and applies it.
// When the file cannot be read or parsed, the last valid set stays. Returns
// the repo if it was fetched, so the round does not fetch it again for
// values.
func refreshStacks() (fetched *stackRepo) {
	from := config.StacksFrom
	repo := repos[from.Repo]
	data, revision, fetchedOK, err := readStacksFile(repo, from.Branch, from.File)
	if fetchedOK {
		fetched = repo
	}
	if err != nil {
		stacksFile.failed(revision)
		logger.Error(fmt.Sprintf("could not read stacks file, keeping the last valid set of %d stacks: %s", len(stacks), err))
		return
	}
	newConfigs, entryErrs, err := util.ParseStackConfigs(data)
	if err != nil {
		stacksFile.failed(revision)
		logger.Error(fmt.Sprintf("could not parse stacks file %s at %s, keeping the last valid set of %d stacks: %s", from.File, revision, len(stacks), err))
		return
	}
	errs := applyStackConfigs(newConfigs, entryErrs)
	for _, err := range errs {
		logger.Error(fmt.Sprintf("stacks file %s at %s: %s", from.File, revision, err))
	}
	if len(errs) > 0 {
		stacksFile.failed(revision)
		return
	}
	stacksFile.succeeded(revision)
	return
}

// readStacksFile fetches the repo and reads the file from the tree of the
// branch head, without touching the checkout (the repo may be a stack repo
// checked out at a tag)
func readStacksFile(repo *stackRepo, branch string, name string) (data []byte, revision string, fetched bool, err error) {
	repo.lock.Lock()
	defer repo.lock.Unlock()

	logger.Debug("fetching stacks file...", "repo", repo.name, "branch", branch)
	if err = repo.fetch(); err != nil {
		return nil, "", false, err
	}
	commit, err := repo.resolve(gitRef{branch: branch})
	if err != nil {
		return nil, "", true, err
	}
	revision = commit.Hash.String()[:8]
	file, err := commit.File(treePath(name))
	if err != nil {
		return nil, revision, true, fmt.Errorf("could not find stacks file %s in %s repo at %s: %w", name, repo.name, revision, err)
	}
	contents, err := file.Contents()
	if err != nil {
		return nil, revision, true, fmt.Errorf("could not read stacks file %s in %s repo at %s: %w", name, repo.name, revision, err)
	}
	logger.Debug("stacks file read", "repo", repo.name, "revision", revision)
	return []byte(contents), revision, true, nil
}

func setStackStatus(name string, revision string, err error) {
	statusLock.Lock()
	defer statusLock.Unlock()
	status, ok := stackStatus[name]
	if !ok {
		return
	}
	if err != nil {
		status.Error = err.Error()
		return
	}
	status.Error = ""
	status.Revision = revision
}

// GetStackStatus returns a copy of the status of every managed stack
func GetStackStatus() map[string]*StackStatus {
	statusLock.RLock()
	defer statusLock.RUnlock()
	result := make(map[string]*StackStatus, len(stackStatus))
	for name, status := range stackStatus {
		copied := *status
		result[name] = &copied
	}
	return result
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
