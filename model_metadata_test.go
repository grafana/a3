// Test overview:
//
// System under test: explicit model-name extraction for process metadata.
// These tests exercise safe --model parsing without treating prompt or resume values as model names.
// The suite protects process lifecycle metadata from leaking full provider arguments.

package a3

import "testing"

func TestExplicitModelNameFromArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "space separated",
			args: []string{"--model", "gpt-5.5"},
			want: "gpt-5.5",
		},
		{
			name: "equals separated",
			args: []string{"--model=claude-sonnet"},
			want: "claude-sonnet",
		},
		{
			name: "missing value",
			args: []string{"--model"},
			want: "",
		},
		{
			name: "empty equals value",
			args: []string{"--model="},
			want: "",
		},
		{
			name: "flag value is not a model value",
			args: []string{"--model", "--resume", "conversation-id"},
			want: "",
		},
		{
			name: "prompt flag value is ignored",
			args: []string{"--prompt", "--model=prompt-secret"},
			want: "",
		},
		{
			name: "resume flag value is ignored",
			args: []string{"--resume", "--model=resume-secret"},
			want: "",
		},
		{
			name: "later explicit model",
			args: []string{"--flag", "value", "--model", "qwen3-coder-plus"},
			want: "qwen3-coder-plus",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := explicitModelNameFromArgs(tt.args); got != tt.want {
				t.Fatalf("explicitModelNameFromArgs(%#v) = %q, want %q", tt.args, got, tt.want)
			}
		})
	}
}
