package a3

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// TaskFileDefaults are fallback values applied when a task file omits them.
type TaskFileDefaults struct {
	OutputLogDir string
}

type taskFile struct {
	Provider     string            `yaml:"provider"`
	Prompt       string            `yaml:"prompt"`
	Workdir      string            `yaml:"workdir"`
	Conversation string            `yaml:"conversation"`
	OutputLogDir string            `yaml:"output_log_dir"`
	Args         []string          `yaml:"args"`
	Env          map[string]string `yaml:"env"`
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
	if strings.TrimSpace(file.Prompt) == "" {
		return Request{}, fmt.Errorf("task file %s: prompt is required", path)
	}

	outputLogDir := file.OutputLogDir
	if outputLogDir == "" {
		outputLogDir = defaults.OutputLogDir
	}

	return Request{
		Provider:     Provider(strings.TrimSpace(file.Provider)),
		Prompt:       file.Prompt,
		Workdir:      file.Workdir,
		Conversation: ConversationID(file.Conversation),
		ExtraArgs:    append([]string(nil), file.Args...),
		Env:          taskEnv(file.Env),
		OutputLogDir: outputLogDir,
	}, nil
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
