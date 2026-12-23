package proc

import "strings"

// OwnerEnv names the environment variable that marks a started command and,
// by inheritance, every process it starts. A CLI often runs its commands in a
// process group or session of their own, and a dev server it leaves running
// is detached on purpose, so a process group kill cannot reach them. The
// variable survives both, and KillOwned finds the processes by it on Linux and
// macOS when the environment is readable. macOS reports errors.ErrUnsupported
// if ownership inspection is incomplete. Windows retains kernel Job membership under the root's owner value,
// including descendants that remove the variable.
const OwnerEnv = "A3_PROCESS_OWNER"

// OwnedProcess is a running process associated with an owner.
type OwnedProcess struct {
	PID int
	// Owner is the inherited OwnerEnv value on Unix, or the registered root
	// owner of a Windows Job member.
	Owner string
	// Args are its command line, the executable first. Empty when the
	// system did not give them.
	Args []string
}

// ownsValue reports whether env, a list of KEY=value entries, marks owner.
func ownsValue(env []string, owner string) bool {
	_, ok := ownerValue(env, owner)
	return ok
}

// ownerValue returns the OwnerEnv value in env that marks owner.
func ownerValue(env []string, owner string) (string, bool) {
	for _, entry := range env {
		value, ok := strings.CutPrefix(entry, OwnerEnv+"=")
		if ok && (value == owner || strings.HasPrefix(value, owner+"/")) {
			return value, true
		}
	}
	return "", false
}

// UnmarkedProcess is a process of the current user whose environment the
// system does not show; see Unmarked.
type UnmarkedProcess struct {
	Ref ProcessRef
	// Args are its command line, the executable first.
	Args []string
}
