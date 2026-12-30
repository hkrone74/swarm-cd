package swarmcd

import (
	"fmt"
	"log/slog"
	"path"
	"strings"
)

// valuesSource is a repo and branch that values files are read from
type valuesSource struct {
	repo   *stackRepo
	branch string
}

// valuesSnapshot holds the values files of one source at one commit. It is
// taken once per round before the workers start, so stacks sharing a values
// repo neither lock it nor fetch it again.
type valuesSnapshot struct {
	revision string
	files    map[string][]byte
	fileErrs map[string]error
	err      error
}

func (snapshot *valuesSnapshot) file(name string) ([]byte, error) {
	if snapshot == nil {
		return nil, fmt.Errorf("values were not fetched")
	}
	if snapshot.err != nil {
		return nil, snapshot.err
	}
	if err, ok := snapshot.fileErrs[treePath(name)]; ok {
		return nil, err
	}
	return snapshot.files[treePath(name)], nil
}

// treePath turns a configured path (possibly starting with /) into a path
// inside the git tree
func treePath(name string) string {
	return strings.TrimPrefix(path.Clean("/"+name), "/")
}

func (stack *swarmStack) valuesSource() (valuesSource, bool) {
	if stack.valuesRepo == nil {
		return valuesSource{}, false
	}
	return valuesSource{repo: stack.valuesRepo, branch: stack.valuesBranch}, true
}

// fetchValues fetches every values repo used by the stacks once and reads
// their values files from the tree of the branch head, without touching
// the worktree (the same repo may be a stack repo checked out at a tag).
// A repo already fetched in this round (the one with the stacks file) is
// not fetched again.
func fetchValues(stacks []*swarmStack, fetched *stackRepo) map[valuesSource]*valuesSnapshot {
	wanted := map[valuesSource][]string{}
	for _, stack := range stacks {
		if source, ok := stack.valuesSource(); ok {
			wanted[source] = append(wanted[source], stack.valuesFile)
		}
	}
	snapshots := map[valuesSource]*valuesSnapshot{}
	for source, files := range wanted {
		snapshots[source] = readValuesSource(source, files, source.repo == fetched)
	}
	return snapshots
}

func readValuesSource(source valuesSource, files []string, fetched bool) *valuesSnapshot {
	log := logger.With(slog.String("values_repo", source.repo.name), slog.String("branch", source.branch))
	snapshot := &valuesSnapshot{files: map[string][]byte{}, fileErrs: map[string]error{}}

	source.repo.lock.Lock()
	defer source.repo.lock.Unlock()

	if fetched {
		log.Debug("values repo already fetched in this round")
	} else {
		log.Debug("fetching values...")
		if err := source.repo.fetch(); err != nil {
			snapshot.err = err
			return snapshot
		}
	}
	commit, err := source.repo.resolve(gitRef{branch: source.branch})
	if err != nil {
		snapshot.err = err
		return snapshot
	}
	snapshot.revision = commit.Hash.String()[:8]
	for _, name := range files {
		name = treePath(name)
		if _, done := snapshot.files[name]; done {
			continue
		}
		file, err := commit.File(name)
		if err != nil {
			snapshot.fileErrs[name] = fmt.Errorf("could not find values file %s in %s repo at %s: %w", name, source.repo.name, snapshot.revision, err)
			continue
		}
		contents, err := file.Contents()
		if err != nil {
			snapshot.fileErrs[name] = fmt.Errorf("could not read values file %s in %s repo: %w", name, source.repo.name, err)
			continue
		}
		snapshot.files[name] = []byte(contents)
	}
	log.Debug("values fetched", "revision", snapshot.revision)
	return snapshot
}
