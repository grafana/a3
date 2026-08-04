package a3

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// TaskFileDefaults are fallback values applied when a task file omits optional
// fields. Explicit task-file values always win over defaults.
type TaskFileDefaults struct {
	// OutputLogDir is used when output_log_dir is absent from the task file.
	OutputLogDir string
}

type taskFile struct {
	Provider     string            `yaml:"provider"`
	Model        string            `yaml:"model"`
	Sandbox      string            `yaml:"sandbox"`
	Prompt       string            `yaml:"prompt"`
	PromptFile   string            `yaml:"prompt_file"`
	Workdir      string            `yaml:"workdir"`
	Conversation string            `yaml:"conversation"`
	OutputLogDir string            `yaml:"output_log_dir"`
	Args         []string          `yaml:"args"`
	Env          map[string]string `yaml:"env"`
	O11y         bool              `yaml:"o11y"`
	O11yBackend  string            `yaml:"o11y_backend"`
	O11yTags     []string          `yaml:"o11y_tags"`
}

// LoadTaskFile reads a YAML task file and converts it to an A3 request.
func LoadTaskFile(path string) (Request, error) {
	return LoadTaskFileWithDefaults(path, TaskFileDefaults{})
}

// LoadTaskFileWithDefaults reads a YAML task file and applies fallback values.
func LoadTaskFileWithDefaults(path string, defaults TaskFileDefaults) (Request, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Request{}, fmt.Errorf("read task file %s: %w", path, err)
	}

	var file taskFile
	if err := yaml.Unmarshal(data, &file); err != nil {
		return Request{}, fmt.Errorf("parse task file %s: %w", path, err)
	}

	if strings.TrimSpace(file.Provider) == "" {
		return Request{}, fmt.Errorf("task file %s: provider is required", path)
	}

	prompt, err := taskPrompt(path, file)
	if err != nil {
		return Request{}, err
	}

	outputLogDir := file.OutputLogDir
	if outputLogDir == "" {
		outputLogDir = defaults.OutputLogDir
	}

	return Request{
		Provider:       Provider(strings.TrimSpace(file.Provider)),
		Model:          strings.TrimSpace(file.Model),
		Sandbox:        Sandbox(strings.TrimSpace(file.Sandbox)),
		Prompt:         prompt,
		Workdir:        file.Workdir,
		ConversationID: ConversationID(file.Conversation),
		ExtraArgs:      append([]string(nil), file.Args...),
		Env:            taskEnv(file.Env),
		OutputLogDir:   outputLogDir,
		O11y: O11y{
			Enabled: file.O11y,
			Backend: O11yBackend(strings.TrimSpace(file.O11yBackend)),
			Tags:    append([]string(nil), file.O11yTags...),
		},
	}, nil
}

func taskPrompt(taskPath string, file taskFile) (string, error) {
	hasPrompt := strings.TrimSpace(file.Prompt) != ""
	promptFile := strings.TrimSpace(file.PromptFile)
	hasPromptFile := promptFile != ""

	if hasPrompt && hasPromptFile {
		return "", fmt.Errorf("task file %s: prompt and prompt_file are mutually exclusive", taskPath)
	}
	if !hasPrompt && !hasPromptFile {
		return "", fmt.Errorf("task file %s: prompt or prompt_file is required", taskPath)
	}
	if hasPrompt {
		return file.Prompt, nil
	}
	if promptFile == "-" {
		return "", fmt.Errorf("task file %s: prompt_file - is not supported in task files", taskPath)
	}

	path := promptFile
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(taskPath), path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read prompt_file %s for task file %s: %w", path, taskPath, err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("task file %s: prompt_file %s is empty", taskPath, path)
	}
	return string(data), nil
}

func taskEnv(values map[string]string) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+values[key])
	}
	return env
}
