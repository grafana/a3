package a3

import (
	"reflect"
	"testing"
)

func TestThreadAndActivityUseSharedStatus(t *testing.T) {
	t.Parallel()

	var thread Status = ThreadEvent{}.Status
	var activity Status = ActivityEvent{}.Status
	_ = thread
	_ = activity

	got := []Status{StatusRunning, StatusCompleted, StatusFailed, StatusStopped}
	want := []Status{"running", "completed", "failed", "stopped"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("statuses = %#v, want %#v", got, want)
	}
}
