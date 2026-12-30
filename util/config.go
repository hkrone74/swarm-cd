package util

import (
	"bytes"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/viper"
)

type StackConfig struct {
	Repo                 string
	Branch               string
	Tag                  string
	ValuesRepo           string   `mapstructure:"values_repo"`
	ValuesBranch         string   `mapstructure:"values_branch"`
	ComposeFile          string   `mapstructure:"compose_file"`
	ValuesFile           string   `mapstructure:"values_file"`
	SopsFiles            []string `mapstructure:"sops_files"`
	SopsSecretsDiscovery bool     `mapstructure:"sops_secrets_discovery"`
	AlwaysPullContainers *bool    `mapstructure:"always_pull_containers"`
	Prune                bool     `mapstructure:"prune"`
}

type RepoConfig struct {
	Url          string
	Username     string
	Password     string
	PasswordFile string `mapstructure:"password_file"`
}

// StacksFromConfig names a stacks file in one of the repos. SwarmCD reads
// it at the start of every round instead of a stacks.yaml at start.
type StacksFromConfig struct {
	Repo   string
	Branch string
	File   string
}

type Config struct {
	ReposPath            string                  `mapstructure:"repos_path"`
	UpdateInterval       int                     `mapstructure:"update_interval"`
	Concurrency          int                     `mapstructure:"concurrency"`
	AutoRotate           bool                    `mapstructure:"auto_rotate"`
	StackConfigs         map[string]*StackConfig `mapstructure:"stacks"`
	RepoConfigs          map[string]*RepoConfig  `mapstructure:"repos"`
	SopsSecretsDiscovery bool                    `mapstructure:"sops_secrets_discovery"`
	Address              string                  `mapstructure:"address"`
	AlwaysPullContainers bool                    `mapstructure:"always_pull_containers"`
	DeployOnlyOnChange   bool                    `mapstructure:"deploy_only_on_change"`
	StateFile            string                  `mapstructure:"state_file"`
	StacksFrom           *StacksFromConfig       `mapstructure:"stacks_from"`
}

var Configs Config

func LoadConfigs() (err error) {
	configsPath := getConfigsPath()
	Logger.Info(fmt.Sprintf("using configuration path: %s", configsPath))
	err = readConfig(configsPath)
	if err != nil {
		return fmt.Errorf("could not read configuration file: %w", err)
	}
	if Configs.RepoConfigs == nil {
		err = readRepoConfigs(configsPath)
		if err != nil {
			return fmt.Errorf("could not read repos file: %w", err)
		}
	}
	if Configs.StacksFrom != nil {
		err = checkStacksFrom(configsPath)
		if err != nil {
			return err
		}
	} else if Configs.StackConfigs == nil {
		err = readStackConfigs(configsPath)
		if err != nil {
			return fmt.Errorf("could not load stacks file: %w", err)
		}
	}
	validateConfig()
	return nil
}

// checkStacksFrom validates stacks_from and makes sure no stacks are
// configured beside it: neither stacks in config.yaml nor a stacks file
func checkStacksFrom(path string) error {
	from := Configs.StacksFrom
	if from.Repo == "" || from.File == "" {
		return fmt.Errorf("stacks_from needs repo and file")
	}
	if from.Branch == "" {
		from.Branch = "main"
	}
	if Configs.StackConfigs != nil {
		return fmt.Errorf("stacks_from and stacks in config.yaml exclude each other")
	}
	stacksViper := viper.New()
	stacksViper.SetConfigName("stacks")
	stacksViper.AddConfigPath(path)
	err := stacksViper.ReadInConfig()
	if err == nil {
		return fmt.Errorf("stacks_from and the stacks file %s exclude each other", stacksViper.ConfigFileUsed())
	}
	if !errors.As(err, &viper.ConfigFileNotFoundError{}) {
		return fmt.Errorf("stacks_from is set, and a stacks file is in the way: %w", err)
	}
	return nil
}

func getConfigsPath() string {
	if path := os.Getenv("CONFIGS_PATH"); path != "" {
		return path
	}
	return "."
}

const defaultWorkers = 3

func readConfig(path string) (err error) {
	configViper := viper.New()
	configViper.SetConfigName("config")
	configViper.AddConfigPath(path)
	configViper.SetDefault("update_interval", 120)
	configViper.SetDefault("concurrency", defaultWorkers)
	configViper.SetDefault("repos_path", "repos")
	configViper.SetDefault("auto_rotate", true)
	configViper.SetDefault("sops_secrets_discovery", false)
	configViper.SetDefault("always_pull_containers", true)
	configViper.SetDefault("address", "0.0.0.0:8080")
	configViper.SetDefault("deploy_only_on_change", false)
	configViper.SetDefault("state_file", "")
	err = configViper.ReadInConfig()
	if err != nil && !errors.As(err, &viper.ConfigFileNotFoundError{}) {
		return
	}
	return configViper.Unmarshal(&Configs)
}

func readRepoConfigs(path string) (err error) {
	reposViper := viper.New()
	reposViper.SetConfigName("repos")
	reposViper.AddConfigPath(path)
	err = reposViper.ReadInConfig()
	if err != nil {
		return
	}
	return reposViper.Unmarshal(&Configs.RepoConfigs)
}

func readStackConfigs(path string) (err error) {
	stacksViper := viper.New()
	stacksViper.SetConfigName("stacks")
	stacksViper.AddConfigPath(path)
	err = stacksViper.ReadInConfig()
	if err != nil {
		return
	}
	return stacksViper.Unmarshal(&Configs.StackConfigs)
}

func validateConfig() {
	if Configs.Concurrency <= 0 {
		Logger.Warn(fmt.Sprintf("Invalid `config.concurrency value`, using default: %v", defaultWorkers))
		Configs.Concurrency = defaultWorkers
	}
}

// ParseStackConfigs reads stack configs in the format of stacks.yaml, as
// readStackConfigs does (keys are case-insensitive, as with viper). An
// entry that does not decode is returned in entryErrs and does not stop
// the others; err is set only when the file as a whole is no YAML map.
func ParseStackConfigs(data []byte) (stackConfigs map[string]*StackConfig, entryErrs map[string]error, err error) {
	stacksViper := viper.New()
	stacksViper.SetConfigType("yaml")
	err = stacksViper.ReadConfig(bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}
	stackConfigs = map[string]*StackConfig{}
	entryErrs = map[string]error{}
	for name, entry := range stacksViper.AllSettings() {
		if _, ok := entry.(map[string]any); !ok {
			entryErrs[name] = fmt.Errorf("stack %s must be a map", name)
			continue
		}
		stackConfig := &StackConfig{}
		if err := stacksViper.UnmarshalKey(name, stackConfig); err != nil {
			entryErrs[name] = fmt.Errorf("stack %s: %w", name, err)
			continue
		}
		stackConfigs[name] = stackConfig
	}
	return stackConfigs, entryErrs, nil
}
