package a3

import "testing"

func TestTaskListsExposeTypedSteps(t *testing.T) {
	c := &Conversation{streamNotify: make(chan struct{})}
	c.appendActivity(ActivityEvent{ID: "tasks", Kind: ActivityKindTasks, Status: StatusCompleted, Detail: `[{"text":"Read code","status":"completed"},{"text":"Fix it","status":"running"}]`})
	c.closeStream()
	for e := range c.Stream(t.Context()) {
		v := e.(ActivityEvent)
		if len(v.Steps) != 2 || v.Steps[1].Status != TaskStatusRunning || v.Steps[1].Text != "Fix it" {
			t.Fatalf("steps=%+v", v.Steps)
		}
	}
}
