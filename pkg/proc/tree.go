package proc

// ProcessRef names one running process by its ID and its start time, so a
// later kill cannot reach another process that reused the ID.
type ProcessRef struct {
	PID   int
	Start int64
}

// processEntry is one row of the current user's process table.
type processEntry struct {
	ref  ProcessRef
	ppid int
}

// descendantsOf walks the table from root down: the children of root, their
// children, and so on. root itself is not in the result.
func descendantsOf(table []processEntry, root int) []ProcessRef {
	children := map[int][]processEntry{}
	for _, entry := range table {
		children[entry.ppid] = append(children[entry.ppid], entry)
	}
	var found []ProcessRef
	queue := []int{root}
	seen := map[int]bool{root: true}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		for _, child := range children[parent] {
			if seen[child.ref.PID] {
				continue
			}
			seen[child.ref.PID] = true
			found = append(found, child.ref)
			queue = append(queue, child.ref.PID)
		}
	}
	return found
}
