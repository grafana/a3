package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

func main() {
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
	default:
		fmt.Fprintf(os.Stderr, "unknown testecho mode %q\n", mode)
		os.Exit(2)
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
