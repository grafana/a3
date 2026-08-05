package a3_test

import (
	"fmt"

	"github.com/grafana/a3"
)

func ExampleConversation_IsRootThread() {
	conversation := &a3.Conversation{}

	fmt.Println(conversation.IsRootThread(""))
	fmt.Println(conversation.IsRootThread("child"))
	// Output:
	// true
	// false
}
