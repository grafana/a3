package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) > 2 && os.Args[1] == "--mode" && os.Args[2] == "rpc" {
		piRPC()
		return
	}

	mode := "echo"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	switch mode {
	case "echo":
		echo()
	case "hang":
		hang()
	case "error":
		fmt.Fprintln(os.Stderr, "testecho error")
		os.Exit(7)
	case "slow":
		for _, s := range []string{"slow-1", "slow-2", "slow-3"} {
			fmt.Println(s)
			time.Sleep(50 * time.Millisecond)
		}
	case "spawn":
		spawn()
	case "orphan":
		orphan()
	case "interaction":
		if err := interaction(os.Stdin, os.Stdout, false); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "interaction-secret":
		if err := interaction(os.Stdin, os.Stdout, true); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "interaction-permission":
		if err := permissionInteraction(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown testecho mode %q\n", mode)
		os.Exit(2)
	}
}

func permissionInteraction(input io.Reader, output io.Writer) error {
	prompt := map[string]any{
		"type": "a3_interaction", "id": "testecho-permission", "kind": "permission",
		"title": "TestEcho permission", "prompt": "Allow the test operation?",
		"choices": []map[string]any{
			{"id": "approve", "label": "Approve", "permissionEffect": "allow_once"},
			{"id": "deny", "label": "Deny", "permissionEffect": "deny_once"},
		},
	}
	if err := json.NewEncoder(output).Encode(prompt); err != nil {
		return fmt.Errorf("write permission interaction: %w", err)
	}
	scanner := bufio.NewScanner(input)
	if !scanner.Scan() {
		return io.ErrUnexpectedEOF
	}
	var response struct {
		Type      string   `json:"type"`
		ID        string   `json:"id"`
		ChoiceIDs []string `json:"choiceIds"`
		Cancel    bool     `json:"cancel"`
	}
	if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
		return fmt.Errorf("decode permission response: %w", err)
	}
	message := "permission cancelled"
	if !response.Cancel && len(response.ChoiceIDs) == 1 {
		switch response.ChoiceIDs[0] {
		case "approve":
			message = "permission approved"
		case "deny":
			message = "permission denied"
		default:
			return errors.New("unexpected permission choice")
		}
	}
	_, err := fmt.Fprintln(output, message)
	return err
}

func interaction(input io.Reader, output io.Writer, secret bool) error {
	prompt := map[string]any{
		"type":   "a3_interaction",
		"id":     "testecho-question",
		"title":  "TestEcho interaction",
		"prompt": "Choose how TestEcho should continue.",
	}
	if secret {
		prompt["kind"] = "text"
		prompt["prompt"] = "Enter a secret value."
		prompt["allowText"] = true
		prompt["secret"] = true
	} else {
		prompt["kind"] = "selection"
		prompt["choices"] = []map[string]any{
			{"id": "continue", "label": "Continue", "description": "Finish successfully."},
			{"id": "stop", "label": "Stop", "description": "Decline the operation."},
		}
	}

	encoder := json.NewEncoder(output)
	if err := encoder.Encode(prompt); err != nil {
		return fmt.Errorf("write interaction prompt: %w", err)
	}
	scanner := bufio.NewScanner(input)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("read interaction response: %w", err)
		}
		return io.ErrUnexpectedEOF
	}
	var response struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Cancel bool   `json:"cancel"`
	}
	if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
		return fmt.Errorf("decode interaction response: %w", err)
	}
	if response.Type != "a3_interaction_response" || response.ID != "testecho-question" {
		return errors.New("unexpected interaction response")
	}
	message := "interaction answered"
	if response.Cancel {
		message = "interaction cancelled"
	}
	if _, err := fmt.Fprintln(output, message); err != nil {
		return fmt.Errorf("write interaction acknowledgement: %w", err)
	}
	return nil
}

func piRPC() {
	type command struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Message string `json:"message"`
	}

	encoder := json.NewEncoder(os.Stdout)
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var cmd command
		if err := json.Unmarshal(scanner.Bytes(), &cmd); err != nil {
			_ = encoder.Encode(map[string]any{"type": "response", "command": "parse", "success": false, "error": err.Error()})
			continue
		}
		switch cmd.Type {
		case "prompt":
			_ = encoder.Encode(map[string]any{"id": cmd.ID, "type": "response", "command": "prompt", "success": true})
			_ = encoder.Encode(map[string]any{
				"type": "message_end",
				"message": map[string]any{
					"role":    "assistant",
					"content": []map[string]any{{"type": "text", "text": "rpc: " + cmd.Message}},
				},
			})
			_ = encoder.Encode(map[string]any{"type": "agent_settled"})
		case "get_state":
			_ = encoder.Encode(map[string]any{
				"id":      cmd.ID,
				"type":    "response",
				"command": "get_state",
				"success": true,
				"data":    map[string]any{"sessionId": "test-pi-session"},
			})
		}
	}
}

func echo() {
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		fmt.Printf("echo: %s\n", sc.Text())
	}
}

func hang() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	fmt.Println("ready")
	<-sig
	fmt.Println("terminated")
}

func spawn() {
	cmd := exec.Command(os.Args[0], "hang")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("child-pid: %d\n", cmd.Process.Pid)
	hang()
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
}

// orphan spawns a child that inherits stdout/stderr, then exits without stopping
// it. The orphaned child keeps the inherited pipes open, mimicking a dev server
// an agent starts and forgets to shut down before the provider exits.
func orphan() {
	cmd := exec.Command(os.Args[0], "hang")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("child-pid: %d\n", cmd.Process.Pid)
}
