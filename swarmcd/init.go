package swarmcd

import (
	"fmt"
	"log/slog"
	"os"
	"path"
	"strings"

	"github.com/docker/cli/cli/command"
	"github.com/docker/cli/cli/flags"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/m-adawi/swarm-cd/util"
)

type StackStatus struct {
	Error    string
	Revision string
	RepoURL  string
}

var config *util.Config = &util.Configs

var logger *slog.Logger = util.Logger

var repos map[string]*stackRepo = map[string]*stackRepo{}

var dockerCli *command.DockerCli

var deployedStacks *deployState

func Init() (err error) {
	err = initDeployState()
	if err != nil {
		return err
	}
	err = initRepos()
	if err != nil {
		return err
	}
	err = initStacks()
	if err != nil {
		return err
	}
	err = initDockerCli()
	if err != nil {
		return err
	}
	return
}

func initDeployState() error {
	state, err := loadDeployState(config.StateFile)
	if err != nil {
		// not fatal: every stack is deployed once, then the file is rewritten
		logger.Warn(err.Error())
	}
	deployedStacks = state
	return nil
}

func initRepos() error {
	for repoName, repoConfig := range config.RepoConfigs {
		repoPath := path.Join(config.ReposPath, repoName)
		auth, err := createHTTPBasicAuth(repoName)
		if err != nil {
			return err
		}
		repos[repoName], err = newStackRepo(repoName, repoPath, repoConfig.Url, auth)
		if err != nil {
			return err
		}
	}
	return nil
}

func createHTTPBasicAuth(repoName string) (*http.BasicAuth, error) {
	repoConfig := config.RepoConfigs[repoName]
	// assume repo is public and no auth is required
	if repoConfig.Username == "" && repoConfig.Password == "" && repoConfig.PasswordFile == "" {
		return nil, nil
	}

	if repoConfig.Username == "" {
		return nil, fmt.Errorf("you must set username for the repo %s", repoName)
	}

	if repoConfig.Password == "" && repoConfig.PasswordFile == "" {
		return nil, fmt.Errorf("you must set one of password or password_file properties for the repo %s", repoName)
	}

	var password string
	if repoConfig.Password != "" {
		password = repoConfig.Password
	} else {
		passwordBytes, err := os.ReadFile(repoConfig.PasswordFile)
		if err != nil {
			return nil, fmt.Errorf("could not read password file %s for repo %s", repoConfig.PasswordFile, repoName)
		}
		// trim newline and whitespaces
		password = strings.TrimSpace(string(passwordBytes))
	}

	return &http.BasicAuth{
		Username: repoConfig.Username,
		Password: password,
	}, nil
}

func initStacks() error {
	for stack, stackConfig := range config.StackConfigs {
		stackRepo, ok := repos[stackConfig.Repo]
		if !ok {
			return fmt.Errorf("error initializing %s stack, no such repo: %s", stack, stackConfig.Repo)
		}
		swarmStack := newSwarmStackFromConfig(stack, stackRepo, stackConfig, config.SopsSecretsDiscovery)
		if err := configureRefAndValues(swarmStack, stackConfig); err != nil {
			return fmt.Errorf("error initializing %s stack: %w", stack, err)
		}
		stacks = append(stacks, swarmStack)
		stackStatus[stack] = &StackStatus{}
		stackStatus[stack].RepoURL = stackRepo.url
		metrics.initStack(stack, deployedStacks.deployed(stack))
	}
	return nil
}

func initDockerCli() (err error) {
	// suppress command outputs (errors are returned as objects)
	nullFile, _ := os.Open("/dev/null")
	defer nullFile.Close()
	dockerCli, err = command.NewDockerCli(command.WithOutputStream(nullFile), command.WithErrorStream(nullFile))
	if err != nil {
		return fmt.Errorf("could not create a docker cli object: %w", err)
	}
	err = dockerCli.Initialize(flags.NewClientOptions())

	if err != nil {
		return fmt.Errorf("could not initialize docker cli object: %w", err)
	}
	return nil
}

// configureRefAndValues checks branch/tag and attaches the values repo
func configureRefAndValues(swarmStack *swarmStack, stackConfig *util.StackConfig) error {
	if stackConfig.Tag != "" && stackConfig.Branch != "" {
		return fmt.Errorf("set either branch or tag, not both")
	}
	if stackConfig.Tag == "" && stackConfig.Branch == "" {
		return fmt.Errorf("set branch or tag")
	}
	if stackConfig.ValuesRepo == "" {
		if stackConfig.ValuesBranch != "" {
			return fmt.Errorf("values_branch needs values_repo")
		}
		return nil
	}
	valuesRepo, ok := repos[stackConfig.ValuesRepo]
	if !ok {
		return fmt.Errorf("no such values repo: %s", stackConfig.ValuesRepo)
	}
	if stackConfig.ValuesFile == "" {
		return fmt.Errorf("values_repo needs values_file")
	}
	swarmStack.valuesRepo = valuesRepo
	swarmStack.valuesBranch = stackConfig.ValuesBranch
	if swarmStack.valuesBranch == "" {
		swarmStack.valuesBranch = "main"
	}
	return nil
}
