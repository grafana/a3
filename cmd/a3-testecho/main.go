package main

import (
	"bufio"
	"encoding/json"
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
	case "raw":
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "raw-output":
		if _, err := os.Stdout.Write([]byte("stdout\r\npartial-stdout")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if _, err := os.Stderr.Write([]byte("stderr\r\npartial-stderr")); err != nil {
			os.Exit(1)
		}
	case "hang":
		hang()
	case "signal-exit":
		signalExit()
	case "signal-output-exit":
		signalOutputExit()
	case "signal-default":
		fmt.Println("ready")
		for {
			time.Sleep(time.Hour)
		}
	case "ignore":
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
		fmt.Println("ready")
		for {
			time.Sleep(time.Hour)
		}
	case "spawn-ignore":
		spawnIgnore()
	case "spawn-flood-ignore":
		spawnFloodIgnore()
	case "flood-ignore":
		floodIgnore()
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
	default:
		fmt.Fprintf(os.Stderr, "unknown testecho mode %q\n", mode)
		os.Exit(2)
	}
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

func signalExit() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	fmt.Println("ready")
	switch <-sig {
	case os.Interrupt:
		os.Exit(42)
	case syscall.SIGTERM:
		os.Exit(43)
	default:
		os.Exit(44)
	}
}

func signalOutputExit() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	fmt.Println("ready")
	<-sig
	if _, err := os.Stdout.Write([]byte("final-stdout\r\npartial-stdout")); err != nil {
		os.Exit(1)
	}
	if _, err := os.Stderr.Write([]byte("final-stderr\r\npartial-stderr")); err != nil {
		os.Exit(1)
	}
	os.Exit(43)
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

func spawnIgnore() {
	cmd := exec.Command(os.Args[0], "ignore")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	signal.Ignore(os.Interrupt, syscall.SIGTERM)
	fmt.Printf("child-pid: %d\n", cmd.Process.Pid)
	for {
		time.Sleep(time.Hour)
	}
}

func spawnFloodIgnore() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: a3-testecho spawn-flood-ignore <pid-file> <stdout|stderr>")
		os.Exit(2)
	}
	pidFile := os.Args[2]
	stream := os.Args[3]
	cmd := exec.Command(os.Args[0], "flood-ignore", stream)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d %d", os.Getpid(), cmd.Process.Pid)), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = cmd.Process.Kill()
		os.Exit(1)
	}
	signal.Ignore(os.Interrupt, syscall.SIGTERM)
	for {
		time.Sleep(time.Hour)
	}
}

func floodIgnore() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: a3-testecho flood-ignore <stdout|stderr>")
		os.Exit(2)
	}
	var out io.Writer
	switch os.Args[2] {
	case "stdout":
		out = os.Stdout
	case "stderr":
		out = os.Stderr
	default:
		fmt.Fprintf(os.Stderr, "unknown flood stream %q\n", os.Args[2])
		os.Exit(2)
	}
	signal.Ignore(os.Interrupt, syscall.SIGTERM)
	payload := make([]byte, 64*1024)
	for {
		if _, err := out.Write(payload); err != nil {
			os.Exit(0)
		}
	}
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
