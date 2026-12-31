package swarmcd

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path"
	"text/template"

	"github.com/docker/cli/cli/command/stack"
	"github.com/goccy/go-yaml"
	"github.com/m-adawi/swarm-cd/util"
)

type swarmStack struct {
	name                 string
	repo                 *stackRepo
	branch               string
	composePath          string
	sopsFiles            []string
	valuesFile           string
	discoverSecrets      bool
	alwaysPullContainers *bool
	prune                bool
	tag                  string
	valuesRepo           *stackRepo
	valuesBranch         string
}

func newSwarmStack(name string, repo *stackRepo, branch string, composePath string, sopsFiles []string, valuesFile string, discoverSecrets bool, alwaysPullContainers *bool) *swarmStack {
	return &swarmStack{
		name:                 name,
		repo:                 repo,
		branch:               branch,
		composePath:          composePath,
		sopsFiles:            sopsFiles,
		valuesFile:           valuesFile,
		discoverSecrets:      discoverSecrets,
		alwaysPullContainers: alwaysPullContainers,
	}
}

func newSwarmStackFromConfig(name string, repo *stackRepo, stackConfig *util.StackConfig, globalSecretsDiscovery bool) *swarmStack {
	swarmStack := newSwarmStack(
		name,
		repo,
		stackConfig.Branch,
		stackConfig.ComposeFile,
		stackConfig.SopsFiles,
		stackConfig.ValuesFile,
		globalSecretsDiscovery || stackConfig.SopsSecretsDiscovery,
		stackConfig.AlwaysPullContainers,
	)
	swarmStack.prune = stackConfig.Prune
	swarmStack.tag = stackConfig.Tag
	return swarmStack
}

// updateStack checks out the stack, renders and deploys it if it changed.
// values is this round's snapshot of the stack's values repo, nil when the
// stack has none.
func (swarmStack *swarmStack) updateStack(values *valuesSnapshot) (revision string, deployed bool, err error) {
	log := logger.With(
		slog.String("stack", swarmStack.name),
		slog.String("ref", swarmStack.ref().String()),
	)

	log.Debug("pulling changes...")
	revision, err = swarmStack.repo.pullChanges(swarmStack.ref())
	if err != nil {
		return
	}
	if swarmStack.valuesRepo != nil {
		if values == nil || values.err != nil {
			_, err = values.file(swarmStack.valuesFile)
			return "", false, fmt.Errorf("could not get values of stack %s: %w", swarmStack.name, err)
		}
		// both commits identify what is deployed
		revision = revision + "+" + values.revision
	}
	log.Debug("changes pulled", "revision", revision)

	log.Debug("reading stack file...")
	stackBytes, err := swarmStack.readStack()
	if err != nil {
		return
	}

	var valuesMap map[string]any
	if swarmStack.valuesFile != "" {
		valuesMap, err = swarmStack.readValues(values)
		if err != nil {
			return
		}
		log.Debug("rendering template...")
		stackBytes, err = renderTemplate(swarmStack.name, stackBytes, valuesMap, defaultDelims)
		if err != nil {
			return "", false, fmt.Errorf("could not render %s stack compose file: %w", swarmStack.name, err)
		}
	}

	log.Debug("parsing stack content...")
	stackContents, err := swarmStack.parseStackString([]byte(stackBytes))
	if err != nil {
		return
	}

	// before rotation: the hash and thus the config name follow the rendered content
	log.Debug("rendering config templates...")
	err = swarmStack.renderConfigTemplates(stackContents, valuesMap)
	if err != nil {
		return
	}

	log.Debug("decrypting secrets...")
	err = swarmStack.decryptSopsFiles(stackContents)
	if err != nil {
		return "", false, fmt.Errorf("failed to decrypt one or more sops files for %s stack: %w", swarmStack.name, err)
	}

	if config.AutoRotate {
		log.Debug("rotating configs and secrets...")
		err = swarmStack.rotateConfigsAndSecrets(stackContents)
		if err != nil {
			return
		}
	}

	composeBytes, err := marshalStack(stackContents)
	if err != nil {
		return "", false, fmt.Errorf("could not store compose file as yaml after calculating hashes for stack %s: %w", swarmStack.name, err)
	}
	hash := swarmStack.deployHash(composeBytes)
	if config.DeployOnlyOnChange && deployedStacks.unchanged(swarmStack.name, hash) {
		log.Debug("stack unchanged since last deploy, skipping", "revision", revision, "hash", hash[:12])
		return
	}

	log.Debug("writing stack to file...")
	err = swarmStack.writeStack(composeBytes)
	if err != nil {
		return
	}

	log.Info("deploying stack...", "revision", revision, "hash", hash[:12])
	err = swarmStack.deployStack()
	if err != nil {
		return
	}
	deployed = true
	err = deployedStacks.record(swarmStack.name, hash, revision)
	if err != nil {
		// the stack is deployed; a lost record only means one more deploy
		log.Error("could not record deploy", "error", err)
		err = nil
	}
	return
}

// marshalStack renders the compose map as it will be deployed. Map keys are
// sorted, so the same content always gives the same bytes. Strings that
// would not be read back as strings are double-quoted.
func marshalStack(composeMap map[string]any) ([]byte, error) {
	return marshalYAMLForDocker(composeMap)
}

// deployHash identifies what a deploy would apply: the final compose file
// (with rotated config and secret names, so their content is included) and
// the options that change the deploy command.
func (swarmStack *swarmStack) deployHash(composeBytes []byte) string {
	hash := sha256.New()
	hash.Write(composeBytes)
	fmt.Fprintf(hash, "\x00resolve-image=%s\x00prune=%t", swarmStack.resolveImageMode(), swarmStack.prune)
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func (swarmStack *swarmStack) readStack() ([]byte, error) {
	composeFile := path.Join(swarmStack.repo.path, swarmStack.composePath)
	composeFileBytes, err := os.ReadFile(composeFile)
	if err != nil {
		return nil, fmt.Errorf("could not read compose file %s: %w", composeFile, err)
	}
	return composeFileBytes, nil
}

func (swarmStack *swarmStack) ref() gitRef {
	return gitRef{branch: swarmStack.branch, tag: swarmStack.tag}
}

// readValues reads the values file: from the snapshot of the values repo,
// or from the stack's own checkout when it has none
func (swarmStack *swarmStack) readValues(values *valuesSnapshot) (map[string]any, error) {
	var valuesBytes []byte
	var err error
	if swarmStack.valuesRepo != nil {
		valuesBytes, err = values.file(swarmStack.valuesFile)
	} else {
		valuesBytes, err = os.ReadFile(path.Join(swarmStack.repo.path, swarmStack.valuesFile))
	}
	if err != nil {
		return nil, fmt.Errorf("could not read %s stack values file: %w", swarmStack.name, err)
	}
	var valuesMap map[string]any
	if err = yaml.Unmarshal(valuesBytes, &valuesMap); err != nil {
		return nil, fmt.Errorf("could not parse %s stack values file %s: %w", swarmStack.name, swarmStack.valuesFile, err)
	}
	return valuesMap, nil
}

var defaultDelims = [2]string{"{{", "}}"}

// renderTemplate executes contents as a Go template with .Values. A missing
// key is an error instead of "<no value>".
func renderTemplate(name string, contents []byte, values map[string]any, delims [2]string) ([]byte, error) {
	templ, err := template.New(name).Delims(delims[0], delims[1]).Option("missingkey=error").Parse(string(contents))
	if err != nil {
		return nil, fmt.Errorf("could not parse %s as a Go template: %w", name, err)
	}
	var rendered bytes.Buffer
	err = templ.Execute(&rendered, map[string]map[string]any{"Values": values})
	if err != nil {
		return nil, fmt.Errorf("could not render %s: %w", name, err)
	}
	return rendered.Bytes(), nil
}

// configTemplateKey marks a file: config whose file is rendered with the
// values. Opt-in, because many config files (alert rules, Grafana, Alloy)
// contain {{ }} of their own. The key is removed before deploying.
const configTemplateKey = "x-values"

// parseValuesMark reads the x-values key of a config: true renders with
// {{ }}, {delims: [open, close]} with other delimiters, false not at all
func parseValuesMark(mark any) (render bool, delims [2]string, err error) {
	switch mark := mark.(type) {
	case bool:
		return mark, defaultDelims, nil
	case map[string]any:
		for key := range mark {
			if key != "delims" {
				return false, delims, fmt.Errorf("unknown key %q in %s", key, configTemplateKey)
			}
		}
		list, ok := mark["delims"].([]any)
		if !ok || len(list) != 2 {
			return false, delims, fmt.Errorf("%s.delims must be a list of two strings", configTemplateKey)
		}
		for i, item := range list {
			text, ok := item.(string)
			if !ok || text == "" {
				return false, delims, fmt.Errorf("%s.delims must be a list of two non-empty strings", configTemplateKey)
			}
			delims[i] = text
		}
		return true, delims, nil
	default:
		return false, delims, fmt.Errorf("%s must be true, false or {delims: [open, close]}", configTemplateKey)
	}
}

// renderConfigTemplates renders every file: config marked with x-values in
// place, so that rotation hashes the rendered content
func (swarmStack *swarmStack) renderConfigTemplates(composeMap map[string]any, values map[string]any) error {
	configs, ok := composeMap["configs"].(map[string]any)
	if !ok {
		return nil
	}
	fileObjects, err := getFileObjects(configs)
	if err != nil {
		return err
	}
	objectsDir := path.Dir(path.Join(swarmStack.repo.path, swarmStack.composePath))
	for configName, configMap := range fileObjects {
		mark, ok := configMap[configTemplateKey]
		if !ok {
			continue
		}
		delete(configMap, configTemplateKey)
		render, delims, err := parseValuesMark(mark)
		if err != nil {
			return fmt.Errorf("config %s of stack %s: %w", configName, swarmStack.name, err)
		}
		if !render {
			continue
		}
		if values == nil {
			return fmt.Errorf("config %s of stack %s is marked %s, but the stack has no values_file", configName, swarmStack.name, configTemplateKey)
		}
		configFilePath := path.Join(objectsDir, configMap["file"].(string))
		contents, err := os.ReadFile(configFilePath)
		if err != nil {
			return fmt.Errorf("could not read config file %s: %w", configFilePath, err)
		}
		rendered, err := renderTemplate(configName, contents, values, delims)
		if err != nil {
			return fmt.Errorf("could not render config %s of stack %s: %w", configName, swarmStack.name, err)
		}
		fileInfo, err := os.Stat(configFilePath)
		if err != nil {
			return fmt.Errorf("could not stat config file %s: %w", configFilePath, err)
		}
		if err = os.WriteFile(configFilePath, rendered, fileInfo.Mode()); err != nil {
			return fmt.Errorf("could not write rendered config file %s: %w", configFilePath, err)
		}
	}
	return nil
}

func (swarmStack *swarmStack) parseStackString(stackContent []byte) (map[string]any, error) {
	var composeMap map[string]any
	err := yaml.Unmarshal(stackContent, &composeMap)
	if err != nil {
		return nil, fmt.Errorf("could not parse stack yaml: %w", err)
	}
	return composeMap, nil
}

func (swarmStack *swarmStack) decryptSopsFiles(composeMap map[string]any) (err error) {
	var sopsFiles []string
	if !swarmStack.discoverSecrets {
		sopsFiles = swarmStack.sopsFiles
	} else {
		sopsFiles, err = discoverSecrets(composeMap, swarmStack.composePath)
		if err != nil {
			return
		}
	}
	log := logger.With(
		slog.String("stack", swarmStack.name),
		slog.String("ref", swarmStack.ref().String()),
	)
	for _, sopsFile := range sopsFiles {
		log.Debug("decrypting secret...", "secret", sopsFile)
		err = util.DecryptFile(path.Join(swarmStack.repo.path, sopsFile))
		if err != nil {
			return
		}
	}
	return
}

// filters objects to only those with a "file" key, validating
// types along the way. The returned maps are references to the originals, so
// callers may mutate them (e.g. to set a "name" field).
func getFileObjects(objects map[string]any) (map[string]map[string]any, error) {
	result := make(map[string]map[string]any)
	for objectName, object := range objects {
		objectMap, ok := object.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid compose file: %s object must be a map", objectName)
		}
		// only process objects with a file: key
		objectFileObj, ok := objectMap["file"]
		if !ok {
			continue
		}
		if _, ok = objectFileObj.(string); !ok {
			return nil, fmt.Errorf("invalid compose file: %s file field must be a string", objectName)
		}
		result[objectName] = objectMap
	}
	return result, nil
}

func discoverSecrets(composeMap map[string]any, composePath string) ([]string, error) {
	var sopsFiles []string
	if secrets, ok := composeMap["secrets"].(map[string]any); ok {
		fileObjects, err := getFileObjects(secrets)
		if err != nil {
			return nil, err
		}
		for _, secretMap := range fileObjects {
			secretFile := secretMap["file"].(string)
			secretPath := path.Join(path.Dir(composePath), secretFile)
			sopsFiles = append(sopsFiles, secretPath)
		}
	}
	return sopsFiles, nil
}

func (swarmStack *swarmStack) rotateConfigsAndSecrets(composeMap map[string]any) error {
	if configs, ok := composeMap["configs"].(map[string]any); ok {
		err := swarmStack.rotateObjects(configs, "configs")
		if err != nil {
			return fmt.Errorf("could not rotate one or more config files of stack %s: %w", swarmStack.name, err)
		}
	}
	if secrets, ok := composeMap["secrets"].(map[string]any); ok {
		err := swarmStack.rotateObjects(secrets, "secrets")
		if err != nil {
			return fmt.Errorf("could not rotate one or more secret files of stack %s: %w", swarmStack.name, err)
		}
	}
	return nil
}

func (swarmStack *swarmStack) rotateObjects(objects map[string]any, objectType string) error {
	objectsDir := path.Dir(path.Join(swarmStack.repo.path, swarmStack.composePath))
	fileObjects, err := getFileObjects(objects)
	if err != nil {
		return err
	}
	for objectName, objectMap := range fileObjects {
		log := logger.With(
			slog.String("stack", swarmStack.name),
			slog.String("ref", swarmStack.ref().String()),
			slog.String(objectType, objectName),
		)
		objectFile := objectMap["file"].(string)
		log.Debug("reading...", "file", objectFile)
		objectFilePath := path.Join(objectsDir, objectFile)
		configFileBytes, err := os.ReadFile(objectFilePath)
		if err != nil {
			return fmt.Errorf("could not read file %s for rotation: %w", objectFilePath, err)
		}
		log.Debug("computing hash...", "file", objectFile)
		hash := fmt.Sprintf("%x", md5.Sum(configFileBytes))[:8]
		newObjectName := swarmStack.name + "-" + objectName + "-" + hash
		log.Debug("renaming...", "new_name", newObjectName)
		objectMap["name"] = newObjectName
	}
	return nil
}

func (swarmStack *swarmStack) writeStack(composeFileBytes []byte) error {
	composeFile := path.Join(swarmStack.repo.path, swarmStack.composePath)
	fileInfo, err := os.Stat(composeFile)
	if err != nil {
		return fmt.Errorf("could not stat compose file %s: %w", composeFile, err)
	}
	if err = os.WriteFile(composeFile, composeFileBytes, fileInfo.Mode()); err != nil {
		return fmt.Errorf("could not write compose file %s: %w", composeFile, err)
	}
	return nil
}

func (swarmStack *swarmStack) deployStack() error {
	cmd := stack.NewStackCommand(dockerCli)
	cmd.SetArgs(swarmStack.deployArgs())
	// To stop printing errors and
	// usage message to stdout
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	if err != nil {
		return fmt.Errorf("could not deploy stack %s: %s", swarmStack.name, err)
	}
	return nil
}

func (swarmStack *swarmStack) deployArgs() []string {
	args := []string{
		"deploy", "--detach", "--with-registry-auth",
		"--resolve-image", swarmStack.resolveImageMode(),
	}
	if swarmStack.prune {
		args = append(args, "--prune")
	}
	return append(args,
		"-c", path.Join(swarmStack.repo.path, swarmStack.composePath),
		swarmStack.name,
	)
}

// Returns "always" when alwaysPullContainers is true, "changed" otherwise.
// The stack-level setting overrides the global config setting.
func (swarmStack *swarmStack) resolveImageMode() string {
	alwaysPull := config.AlwaysPullContainers
	if swarmStack.alwaysPullContainers != nil {
		alwaysPull = *swarmStack.alwaysPullContainers
	}
	if alwaysPull {
		return "always"
	}
	return "changed"
}
