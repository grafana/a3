package antigravity

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

const (
	// maxRecordBytes bounds one subagent record or message file.
	maxRecordBytes = 1 << 20
	// maxTranscriptRead bounds what one poll reads of one transcript.
	maxTranscriptRead = 1 << 20
	// maxStepBytes bounds one transcript line; a longer one is left out.
	maxStepBytes = 4 << 20
	// maxDetailBytes bounds the detail of an activity.
	maxDetailBytes = 2048
	// replyWait bounds how long Busy waits for the root's reply to a child
	// that ended, without a new step: agy may never wake the root.
	replyWait = 5 * time.Minute
	// timerGrace gives a one-shot schedule timer extra time after its
	// configured duration to fire and flush its message before Busy stops
	// holding the session for a silently cancelled timer.
	timerGrace = 30 * time.Second
)

// nativeID matches agy's conversation IDs, so an ID never leaves its folder.
var nativeID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// backgroundTaskLine matches agy's transcript notice for an async tool task.
var backgroundTaskLine = regexp.MustCompile(`Tool is running as a background task with task id:\s*([A-Za-z0-9-]+/task-\d+)`)

// DataDir returns agy's app data folder for a command with args, as agy
// 1.5 finds it: --gemini-dir, ~/.gemini by default, and below it
// --app-data-dir, antigravity-cli by default. agy joins the app data folder
// below the Gemini folder even when it is absolute. agy also reads
// ANTIGRAVITY_GEMINI_DIR and ANTIGRAVITY_APP_DATA_DIR, whose rules are not
// known here, so a command that sets one without the flag gets an error.
func DataDir(args []string, getenv func(string) string, home string) (string, error) {
	gemini, geminiSet := flagValue(args, "--gemini-dir")
	appData, appDataSet := flagValue(args, "--app-data-dir")
	for _, check := range []struct {
		set      bool
		variable string
	}{{geminiSet, "ANTIGRAVITY_GEMINI_DIR"}, {appDataSet, "ANTIGRAVITY_APP_DATA_DIR"}} {
		if !check.set && getenv(check.variable) != "" {
			return "", fmt.Errorf("%s sets agy's data folder, which a3 does not read", check.variable)
		}
	}
	if !geminiSet {
		gemini = filepath.Join(home, ".gemini")
	}
	if !appDataSet {
		appData = "antigravity-cli"
	}
	return filepath.Join(gemini, appData), nil
}

func flagValue(args []string, name string) (string, bool) {
	for i, arg := range args {
		if value, ok := strings.CutPrefix(arg, name+"="); ok {
			return value, true
		}
		if arg == name && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// Children follows the child conversations that one Antigravity
// conversation starts, such as with invoke_subagent, from the files that agy
// 1.5 writes in its app data folder:
//
//	brain/<root>/.system_generated/subagents/<child>.json  the child and its role
//	brain/<child>/.system_generated/messages/*.json        the launch, with the prompt
//	brain/<child>/.system_generated/logs/transcript.jsonl  the child's steps
//	brain/<root>/.system_generated/messages/*.json         the child's report
//
// The files are agy's own and not documented, so a file that does not decode
// is left out. Only the children that start after NewChildren are followed.
// A thread's ID is the child's conversation ID.
//
// agy 1.5 runs subagents and async background tasks (run_command after
// WaitMsBeforeAsync, one-shot schedule timers, workflows) apart from the
// root's ACP prompt: the tool returns at once, and the completion message
// wakes the root later with no prompt open. Busy tells the caller to keep
// the session open until that work finishes and the root answers.
type Children struct {
	dataDir string
	// brain is nil until agy makes the folder.
	brain *os.Root
	root  string
	// seen holds the children that were there before, and the followed ones.
	seen     map[string]bool
	children []*child
	// priorInbox and priorOffset snapshot children present before NewChildren
	// so a follow-up send_message from the root can adopt them without
	// replaying steps from earlier turns.
	priorInbox  map[string]map[string]bool
	priorOffset map[string]int64
	// tasks holds non-daemon background tasks started during this run that
	// have not yet posted a terminal message; endedTasks keeps finished ones
	// so a re-read line cannot re-add them, and daemonSteps marks tool result
	// step indices whose calls opted out of blocking (IsDaemon or cron).
	// stepTimerCondition and stepTimerDuration remember one-shot schedule
	// metadata from PLANNER_RESPONSE until its RUNNING step names the task ID;
	// taskCancelCondition and taskDeadlines let Busy clear timers that agy
	// cancels silently when a matching message arrives or whose window passed.
	// killSteps maps manage_task kill result steps to their target task ID.
	tasks               map[string]bool
	endedTasks          map[string]bool
	daemonSteps         map[int]bool
	stepTimerCondition  map[int]string
	stepTimerDuration   map[int]time.Duration
	killSteps           map[int]string
	taskCancelCondition map[string]string
	taskDeadlines       map[string]time.Time
	sawTasks            bool
	// before holds the root's message files that were there before, and
	// reports those that were read since.
	before, reports map[string]bool
	// expectedWakes counts HIGH-priority messages from tracked children and
	// tasks; deliveredSenders counts matching [Message] deliveries in the
	// root transcript. Keeping both closes the window where agy marks a
	// message read in read.json before appending SYSTEM_MESSAGE to the log.
	expectedWakes    map[string]int
	deliveredSenders map[string]int
	// rootLog reads the root's new steps. rootIdle reports that its last
	// step is a reply with no tool call, and unread a root message that wakes
	// it, which it has not read yet.
	rootLog  transcriptTail
	rootIdle bool
	unread   bool
	// changed is when the root, a child, or a tracked task last did something.
	changed time.Time
	now     func() time.Time
}

// transcriptTail reads the lines that agy adds to a transcript.
type transcriptTail struct {
	offset  int64
	partial []byte
	// skipping drops a line longer than maxStepBytes until its end.
	skipping bool
}

type child struct {
	id, title, prompt, status string
	log                       transcriptTail
	// texts is the text reported for each planner step, and lastText is the
	// latest non-empty text reported for the child so a matching report is not
	// emitted twice.
	texts    map[int]string
	lastText string
	// calls counts the tool calls reported for each planner step, and
	// results holds the steps that gave a call its result.
	calls   map[int]int
	results map[int]bool
	// pending are the calls that wait for their result step, in order.
	pending []pendingCall
	// inbox tracks message files already seen in this child's inbox so a new
	// root message (such as send_message) revives a completed child.
	// unreadFollowUps holds follow-up message IDs not yet confirmed read in the
	// child's read.json (tracked whenever read.json is present); lastFollowUp
	// is the newest timestamp seen on a non-launch root message;
	// deferredCompletion records that a qualifying report arrived while
	// read.json was temporarily unreadable and should complete the child once
	// read.json parses with all follow-ups read.
	inbox              map[string]bool
	unreadFollowUps    map[string]bool
	sawReadReceipts    bool
	lastFollowUp       time.Time
	deferredCompletion bool
}

type pendingCall struct {
	activity providers.Activity
	// silent keeps the call out of the child's activity stream unless it fails
	// (used for the child's report send_message to the root, whose text
	// arrives via readReports).
	silent bool
}

// NewChildren follows the children that the conversation root starts. The
// app data folder may not exist yet.
func NewChildren(dataDir, root string) (*Children, error) {
	if !nativeID.MatchString(root) {
		return nil, fmt.Errorf("the Antigravity conversation ID %q is not one agy makes", root)
	}
	c := &Children{
		dataDir: dataDir, root: root, seen: map[string]bool{}, before: map[string]bool{}, reports: map[string]bool{},
		priorInbox: map[string]map[string]bool{}, priorOffset: map[string]int64{},
		tasks: map[string]bool{}, endedTasks: map[string]bool{}, daemonSteps: map[int]bool{},
		stepTimerCondition: map[int]string{}, stepTimerDuration: map[int]time.Duration{},
		killSteps: map[int]string{}, taskCancelCondition: map[string]string{}, taskDeadlines: map[string]time.Time{},
		expectedWakes: map[string]int{}, deliveredSenders: map[string]int{},
		rootIdle: true, now: time.Now,
	}
	c.changed = c.now()
	if err := c.open(); err != nil {
		return nil, err
	}
	if c.brain == nil {
		return c, nil
	}
	before, err := c.childIDs()
	if err != nil {
		return nil, err
	}
	for _, id := range before {
		c.seen[id] = true
		inboxNames, err := c.messageFiles(id)
		if err != nil {
			return nil, err
		}
		seenInbox := make(map[string]bool, len(inboxNames))
		for _, name := range inboxNames {
			seenInbox[name] = true
		}
		c.priorInbox[id] = seenInbox
		if info, err := c.brain.Stat(filepath.Join(id, ".system_generated", "logs", "transcript.jsonl")); err == nil {
			c.priorOffset[id] = info.Size()
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("read the child transcript %s: %w", id, err)
		}
	}
	names, err := c.messageFiles(root)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		c.before[name] = true
		c.reports[name] = true
	}
	// Only the steps of this run matter.
	if info, err := c.brain.Stat(c.rootTranscript()); err == nil {
		c.rootLog.offset = info.Size()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read the root transcript: %w", err)
	}
	return c, nil
}

// Busy reports work that the root conversation still does for its children
// or background tasks: a running child or task, or a finished one whose
// report the root has not answered yet. It gives up on that answer after
// replyWait without a step.
func (c *Children) Busy() bool {
	c.expireTimers()
	if slices.ContainsFunc(c.children, func(followed *child) bool { return followed.status == "running" }) {
		return true
	}
	if len(c.tasks) > 0 {
		return true
	}
	if len(c.children) == 0 && !c.sawTasks {
		return false
	}
	return (c.unread || c.hasUndeliveredWake() || !c.rootIdle) && c.now().Sub(c.changed) < replyWait
}

func (c *Children) endTask(taskID string) {
	delete(c.tasks, taskID)
	delete(c.taskCancelCondition, taskID)
	delete(c.taskDeadlines, taskID)
	c.endedTasks[taskID] = true
}

func (c *Children) cancelMatchingTimers(sender string) {
	if sender == "" || sender == "user" || len(c.taskCancelCondition) == 0 {
		return
	}
	for taskID, cond := range c.taskCancelCondition {
		if taskID == sender {
			continue
		}
		if strings.EqualFold(cond, "any") || cond == sender {
			c.endTask(taskID)
		}
	}
}

func (c *Children) expireTimers() {
	if len(c.taskDeadlines) == 0 {
		return
	}
	now := c.now()
	for taskID, deadline := range c.taskDeadlines {
		if !now.Before(deadline) {
			c.endTask(taskID)
		}
	}
}

func (c *Children) hasUndeliveredWake() bool {
	for sender, expected := range c.expectedWakes {
		if expected > c.deliveredSenders[sender] {
			return true
		}
	}
	return false
}

// StopRunning ends the children that still run, as when the session ends
// before they do.
func (c *Children) StopRunning() []providers.Thread {
	var stopped []providers.Thread
	for _, followed := range c.children {
		if followed.status == "running" {
			followed.status = "stopped"
			stopped = append(stopped, followed.thread())
		}
	}
	return stopped
}

func (c *Children) rootTranscript() string {
	return filepath.Join(c.root, ".system_generated", "logs", "transcript.jsonl")
}

// Close closes the app data folder.
func (c *Children) Close() error {
	if c.brain == nil {
		return nil
	}
	return c.brain.Close()
}

func (c *Children) open() error {
	brain, err := os.OpenRoot(filepath.Join(c.dataDir, "brain"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open agy's brain folder: %w", err)
	}
	c.brain = brain
	return nil
}

// Poll reads what changed since the last poll. An error means the files
// cannot be read; the event still holds what was read before it.
func (c *Children) Poll() (providers.StreamEvent, error) {
	event := providers.StreamEvent{Recognized: true}
	if c.brain == nil {
		if err := c.open(); err != nil || c.brain == nil {
			return event, err
		}
	}
	ids, err := c.childIDs()
	if err != nil {
		return event, err
	}
	followUpInPoll := map[string]bool{}
	for _, id := range ids {
		if c.seen[id] {
			if priorInbox, ok := c.priorInbox[id]; ok {
				followUps, followUpTime, err := c.scanChildInbox(id, priorInbox)
				if err != nil {
					return event, err
				}
				if len(followUps) > 0 {
					record, recOK, err := c.record(id)
					if err != nil {
						return event, err
					}
					if !recOK || record.State != "SUBAGENT_STATE_KILLED" {
						unread := make(map[string]bool, len(followUps))
						for _, msgID := range followUps {
							unread[msgID] = true
						}
						started := &child{
							id: id, status: "running",
							log:   transcriptTail{offset: c.priorOffset[id]},
							texts: map[int]string{}, calls: map[int]int{}, results: map[int]bool{},
							inbox:           priorInbox,
							unreadFollowUps: unread,
							lastFollowUp:    followUpTime,
						}
						if recOK {
							started.title = record.SubagentDescriptor.Role
						}
						delete(c.priorInbox, id)
						delete(c.priorOffset, id)
						followUpInPoll[id] = true
						c.changed = c.now()
						c.children = append(c.children, started)
						event.Threads = append(event.Threads, started.thread())
					}
				}
			}
			continue
		}
		c.seen[id] = true
		c.changed = c.now()
		started := &child{id: id, status: "running", texts: map[int]string{}, calls: map[int]int{}, results: map[int]bool{}, inbox: map[string]bool{}, unreadFollowUps: map[string]bool{}}
		if record, ok, err := c.record(id); err != nil {
			return event, err
		} else if ok {
			started.title = record.SubagentDescriptor.Role
		}
		c.children = append(c.children, started)
		event.Threads = append(event.Threads, started.thread())
	}
	for _, followed := range c.children {
		if followed.status == "completed" {
			followUps, followUpTime, err := c.scanChildInbox(followed.id, followed.inbox)
			if err != nil {
				return event, err
			}
			if len(followUps) > 0 {
				record, ok, err := c.record(followed.id)
				if err != nil {
					return event, err
				}
				if !ok || record.State != "SUBAGENT_STATE_KILLED" {
					followed.status = "running"
					recordFollowUps(followed, followUps, followUpTime)
					followUpInPoll[followed.id] = true
					c.changed = c.now()
					event.Threads = append(event.Threads, followed.thread())
				}
			}
		}
		if followed.status != "running" {
			continue
		}
		sawFollowUp, err := c.follow(followed, &event)
		if err != nil {
			return event, err
		}
		if sawFollowUp {
			followUpInPoll[followed.id] = true
		}
	}
	if err := c.readRoot(); err != nil {
		return event, err
	}
	if err := c.readReports(&event, followUpInPoll); err != nil {
		return event, err
	}
	if len(event.Threads)+len(event.Text)+len(event.Activities) > 0 {
		c.changed = c.now()
	}
	return event, nil
}

// readRoot reads new steps of the root transcript, tracking detached
// background tasks, message deliveries, and whether the root is idle.
func (c *Children) readRoot() error {
	prefix := c.root + "/task-"
	return c.readLines(c.rootTranscript(), &c.rootLog, func(line []byte) {
		var step transcriptStep
		if json.Unmarshal(line, &step) != nil || step.Type == "CHECKPOINT" {
			return
		}
		c.changed = c.now()
		switch step.Type {
		case "PLANNER_RESPONSE":
			for i, call := range step.ToolCalls {
				resultStep := step.StepIndex + 1 + i
				if nonBlockingToolCall(call.Name, call.Args) {
					c.daemonSteps[resultStep] = true
					continue
				}
				switch call.Name {
				case "schedule":
					if cond := jsonStringValue(call.Args["TimerCondition"]); cond != "" && !strings.EqualFold(cond, "never") {
						c.stepTimerCondition[resultStep] = cond
					}
					if dur, ok := jsonFloatSeconds(call.Args["DurationSeconds"]); ok {
						c.stepTimerDuration[resultStep] = dur
					}
				case providers.ManageTaskTool:
					if target := manageTaskKillTarget(call.Args, c.root); target != "" {
						c.killSteps[resultStep] = target
					}
				}
			}
			c.rootIdle = strings.EqualFold(step.Status, "DONE") && len(step.ToolCalls) == 0
		case "SYSTEM_MESSAGE":
			c.rootIdle = false
			for _, msg := range deliveredMessages(step.Content) {
				c.deliveredSenders[msg.sender]++
				if !msg.progressNotice {
					c.cancelMatchingTimers(msg.sender)
				}
			}
		default:
			c.rootIdle = false
			status := strings.TrimSpace(step.Status)
			if target, ok := c.killSteps[step.StepIndex]; ok && strings.EqualFold(status, "DONE") {
				c.endTask(target)
				delete(c.killSteps, step.StepIndex)
			}
			if strings.EqualFold(status, "RUNNING") && !c.daemonSteps[step.StepIndex] {
				if match := backgroundTaskLine.FindStringSubmatch(step.Content); match != nil && strings.HasPrefix(match[1], prefix) {
					taskID := match[1]
					c.sawTasks = true
					if !c.endedTasks[taskID] && !c.tasks[taskID] {
						c.tasks[taskID] = true
						if cond := c.stepTimerCondition[step.StepIndex]; cond != "" {
							c.taskCancelCondition[taskID] = cond
						}
						if dur := c.stepTimerDuration[step.StepIndex]; dur > 0 {
							startedAt := parseMessageTime(step.CreatedAt)
							if startedAt.IsZero() {
								startedAt = c.now()
							}
							c.taskDeadlines[taskID] = startedAt.Add(dur + timerGrace)
						}
					}
				}
			}
		}
	})
}

// nonBlockingToolCall reports an async tool call meant to outlive the turn
// (IsDaemon commands/schedules, or recurring cron schedules), which must not
// keep the ACP session open after the prompt ends.
func nonBlockingToolCall(name string, args map[string]any) bool {
	if isJSONBoolTrue(args["IsDaemon"]) {
		return true
	}
	return name == "schedule" && hasJSONString(args["CronExpression"]) && !hasJSONString(args["DurationSeconds"])
}

func isJSONBoolTrue(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(strings.Trim(v, `"`)), "true")
	default:
		return false
	}
}

func hasJSONString(value any) bool {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(strings.Trim(v, `"`)) != ""
	case float64:
		return v != 0
	default:
		return false
	}
}

func jsonStringValue(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	var decoded string
	if json.Unmarshal([]byte(text), &decoded) == nil {
		return strings.TrimSpace(decoded)
	}
	return strings.TrimSpace(strings.Trim(text, `"`))
}

func jsonFloatSeconds(value any) (time.Duration, bool) {
	switch v := value.(type) {
	case float64:
		if v <= 0 {
			return 0, false
		}
		return time.Duration(v * float64(time.Second)), true
	case string:
		s := strings.TrimSpace(strings.Trim(v, `"`))
		parsed, err := strconv.ParseFloat(s, 64)
		if err != nil || parsed <= 0 {
			return 0, false
		}
		return time.Duration(parsed * float64(time.Second)), true
	default:
		return 0, false
	}
}

func manageTaskKillTarget(args map[string]any, root string) string {
	action := cmp.Or(jsonStringValue(args["Action"]), jsonStringValue(args["action"]))
	if !strings.EqualFold(action, "kill") {
		return ""
	}
	taskID := cmp.Or(jsonStringValue(args["TaskId"]), jsonStringValue(args["taskId"]), jsonStringValue(args["task_id"]))
	if taskID == "" {
		return ""
	}
	if strings.HasPrefix(taskID, "task-") {
		return root + "/" + taskID
	}
	return taskID
}

func isTaskProgressNotice(content string) bool {
	return strings.HasPrefix(strings.TrimSpace(content), "Background command is still running")
}

type deliveredMessage struct {
	sender         string
	progressNotice bool
}

// deliveredMessages extracts the sender and progress-notice flag of each
// HIGH-priority [Message] block in a root SYSTEM_MESSAGE step.
func deliveredMessages(content string) []deliveredMessage {
	var messages []deliveredMessage
	for line := range strings.Lines(content) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "[Message] ")
		if !ok {
			continue
		}
		header, body, _ := strings.Cut(rest, " content=")
		if strings.Contains(header, "priority=") && !strings.Contains(header, "priority=MESSAGE_PRIORITY_HIGH") {
			continue
		}
		progress := isTaskProgressNotice(body)
		for field := range strings.FieldsSeq(header) {
			if sender, ok := strings.CutPrefix(field, "sender="); ok && sender != "" {
				messages = append(messages, deliveredMessage{sender: sender, progressNotice: progress})
			}
		}
	}
	return messages
}

// follow reads a running child's prompt, steps and state, and reports whether
// a new non-launch root message arrived in its inbox during this poll.
func (c *Children) follow(followed *child, event *providers.StreamEvent) (bool, error) {
	followUps, followUpTime, err := c.scanChildInbox(followed.id, followed.inbox)
	if err != nil {
		return false, err
	}
	if len(followUps) > 0 {
		recordFollowUps(followed, followUps, followUpTime)
	}
	if followed.prompt == "" {
		prompt, err := c.launchPrompt(followed.id)
		if err != nil {
			return false, err
		}
		if prompt != "" {
			followed.prompt = prompt
			event.Threads = append(event.Threads, followed.thread())
		}
	}
	if err := c.readTranscript(followed, event); err != nil {
		return false, err
	}
	record, ok, err := c.record(followed.id)
	if err != nil {
		return false, err
	}
	if ok && record.State == "SUBAGENT_STATE_KILLED" {
		followed.status = "stopped"
		followed.deferredCompletion = false
		event.Threads = append(event.Threads, followed.thread())
		return len(followUps) > 0, nil
	}
	unreadFollowUp, receiptsOK, err := c.hasUnreadFollowUp(followed)
	if err != nil {
		return false, err
	}
	if followed.deferredCompletion && receiptsOK {
		followed.deferredCompletion = false
		if !unreadFollowUp {
			followed.status = "completed"
			event.Threads = append(event.Threads, followed.thread())
		}
	}
	return len(followUps) > 0, nil
}

// scanChildInbox marks newly readable messages in id's inbox as seen and
// returns the message IDs of any new non-launch root messages (such as
// send_message), along with the newest timestamp among those messages (zero if
// any newly seen follow-up lacked a parseable timestamp).
func (c *Children) scanChildInbox(id string, seen map[string]bool) ([]string, time.Time, error) {
	names, err := c.messageFiles(id)
	if err != nil {
		return nil, time.Time{}, err
	}
	var followUps []string
	var latest time.Time
	missingTimestamp := false
	for _, name := range names {
		if seen[name] {
			continue
		}
		var msg message
		ok, err := c.readJSON(filepath.Join(id, ".system_generated", "messages", name), &msg)
		if err != nil {
			return nil, time.Time{}, err
		}
		if !ok {
			continue
		}
		seen[name] = true
		tool := msg.SourceMetadata.Tool.ToolCall.Name
		if msg.Sender == c.root && tool != "invoke_subagent" && tool != "swarm" {
			followUps = append(followUps, strings.TrimSuffix(name, ".json"))
			ts := parseMessageTime(msg.Timestamp)
			if ts.IsZero() {
				missingTimestamp = true
			} else if ts.After(latest) {
				latest = ts
			}
		}
	}
	if missingTimestamp {
		latest = time.Time{}
	}
	return followUps, latest, nil
}

func recordFollowUps(followed *child, ids []string, ts time.Time) {
	followed.deferredCompletion = false
	if followed.unreadFollowUps == nil {
		followed.unreadFollowUps = make(map[string]bool, len(ids))
	}
	for _, id := range ids {
		followed.unreadFollowUps[id] = true
	}
	if ts.IsZero() {
		followed.lastFollowUp = time.Time{}
		return
	}
	if ts.After(followed.lastFollowUp) {
		followed.lastFollowUp = ts
	}
}

func (c *Children) hasUnreadFollowUp(followed *child) (unread, receiptsOK bool, err error) {
	if followed.sawReadReceipts && len(followed.unreadFollowUps) == 0 {
		return false, true, nil
	}
	var receipts map[string]bool
	ok, err := c.readJSON(filepath.Join(followed.id, ".system_generated", "messages", "read.json"), &receipts)
	if err != nil {
		return false, false, err
	}
	if ok {
		followed.sawReadReceipts = true
		for id := range followed.unreadFollowUps {
			if receipts[id] {
				delete(followed.unreadFollowUps, id)
			}
		}
	}
	return followed.sawReadReceipts && len(followed.unreadFollowUps) > 0, ok, nil
}

func parseMessageTime(raw string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}
	}
	return t
}

func hasUnsettledFollowUp(followed *child, reportTime time.Time, followUpInPoll, unreadFollowUp bool) bool {
	if unreadFollowUp {
		return true
	}
	if !followed.lastFollowUp.IsZero() && !reportTime.IsZero() {
		if followUpInPoll {
			return !reportTime.After(followed.lastFollowUp)
		}
		return reportTime.Before(followed.lastFollowUp)
	}
	return followUpInPoll
}

func (followed *child) thread() providers.Thread {
	return providers.Thread{ID: followed.id, Status: followed.status, Title: followed.title, Prompt: followed.prompt}
}

func (c *Children) childIDs() ([]string, error) {
	names, err := c.jsonFiles(filepath.Join(c.root, ".system_generated", "subagents"))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, name := range names {
		if id := strings.TrimSuffix(name, ".json"); nativeID.MatchString(id) && id != c.root {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (c *Children) messageFiles(conversation string) ([]string, error) {
	names, err := c.jsonFiles(filepath.Join(conversation, ".system_generated", "messages"))
	// read.json holds agy's read receipts, not a message.
	return slices.DeleteFunc(names, func(name string) bool { return name == "read.json" }), err
}

// jsonFiles lists the JSON files of a folder in name order; a missing
// folder has none.
func (c *Children) jsonFiles(dir string) ([]string, error) {
	folder, err := c.brain.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	defer func() { _ = folder.Close() }()
	entries, err := folder.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

// readJSON decodes a small JSON file. A missing, large or partly written
// file reports false.
func (c *Children) readJSON(name string, out any) (bool, error) {
	file, err := c.brain.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open %s: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
	if err != nil {
		return false, fmt.Errorf("read %s: %w", name, err)
	}
	if len(data) > maxRecordBytes {
		return false, nil
	}
	return json.Unmarshal(data, out) == nil, nil
}

type subagentRecord struct {
	State              string `json:"state"`
	SubagentDescriptor struct {
		Role string `json:"role"`
	} `json:"subagentDescriptor"`
}

func (c *Children) record(id string) (subagentRecord, bool, error) {
	var record subagentRecord
	ok, err := c.readJSON(filepath.Join(c.root, ".system_generated", "subagents", id+".json"), &record)
	return record, ok, err
}

type message struct {
	Sender         string `json:"sender"`
	Priority       string `json:"priority"`
	Timestamp      string `json:"timestamp"`
	Content        string `json:"content"`
	SourceMetadata struct {
		ConversationID string `json:"conversationId"`
		Tool           struct {
			ToolCall struct {
				Name string `json:"name"`
			} `json:"toolCall"`
		} `json:"tool"`
	} `json:"sourceMetadata"`
}

// launchPrompt is the content of the root's message that started the child.
func (c *Children) launchPrompt(id string) (string, error) {
	names, err := c.messageFiles(id)
	if err != nil {
		return "", err
	}
	for _, name := range names {
		var launch message
		ok, err := c.readJSON(filepath.Join(id, ".system_generated", "messages", name), &launch)
		if err != nil {
			return "", err
		}
		tool := launch.SourceMetadata.Tool.ToolCall.Name
		if ok && launch.Sender == c.root && (tool == "invoke_subagent" || tool == "swarm") {
			return strings.TrimSpace(launch.Content), nil
		}
	}
	return "", nil
}

// readReports ends each child and background task that reported to the root:
// with its own message, or with agy's notice that a child went idle, which
// names the child in its metadata. It also finds a new message that wakes the
// root and that the root has not read: agy marks a read message in read.json,
// by its ID.
func (c *Children) readReports(event *providers.StreamEvent, followUpInPoll map[string]bool) error {
	names, err := c.messageFiles(c.root)
	if err != nil {
		return err
	}
	var receipts map[string]bool
	if _, err := c.readJSON(filepath.Join(c.root, ".system_generated", "messages", "read.json"), &receipts); err != nil {
		return err
	}
	unread := false
	for _, name := range names {
		if c.before[name] {
			continue
		}
		if !receipts[strings.TrimSuffix(name, ".json")] {
			var waking message
			ok, err := c.readJSON(filepath.Join(c.root, ".system_generated", "messages", name), &waking)
			if err != nil {
				return err
			}
			unread = unread || (ok && waking.Priority == "MESSAGE_PRIORITY_HIGH" && waking.Sender != "user")
		}
		if c.reports[name] {
			continue
		}
		var report message
		ok, err := c.readJSON(filepath.Join(c.root, ".system_generated", "messages", name), &report)
		if err != nil {
			return err
		}
		if !ok {
			// A file that agy still writes is read again at the next poll.
			continue
		}
		c.reports[name] = true
		taskPrefix := c.root + "/task-"
		if c.tasks[report.Sender] || strings.HasPrefix(report.Sender, taskPrefix) {
			wasTracked := c.tasks[report.Sender]
			if !isTaskProgressNotice(report.Content) {
				c.endTask(report.Sender)
				c.cancelMatchingTimers(report.Sender)
			}
			if wasTracked && report.Priority == "MESSAGE_PRIORITY_HIGH" {
				c.expectedWakes[report.Sender]++
			}
			if wasTracked {
				c.changed = c.now()
			}
			continue
		}
		from := report.Sender
		fromChild := from != "system"
		if from == "system" {
			from = report.SourceMetadata.ConversationID
		}
		c.cancelMatchingTimers(report.Sender)
		if from != "" && from != report.Sender {
			c.cancelMatchingTimers(from)
		}
		for _, followed := range c.children {
			if followed.id != from {
				continue
			}
			if fromChild {
				if text := strings.TrimSpace(report.Content); text != "" && text != followed.lastText {
					followed.lastText = text
					event.Text = append(event.Text, providers.TextFragment{
						ID:       "antigravity:" + followed.id + ":report:" + strings.TrimSuffix(name, ".json"),
						ThreadID: followed.id,
						Text:     text,
						Complete: true,
					})
				}
			}
			if followed.status == "running" {
				unreadFollowUp, receiptsOK, err := c.hasUnreadFollowUp(followed)
				if err != nil {
					return err
				}
				reportTime := parseMessageTime(report.Timestamp)
				if !hasUnsettledFollowUp(followed, reportTime, followUpInPoll[followed.id], unreadFollowUp) {
					followed.status = "completed"
					followed.deferredCompletion = false
					event.Threads = append(event.Threads, followed.thread())
				} else if unreadFollowUp && !receiptsOK && !hasUnsettledFollowUp(followed, reportTime, followUpInPoll[followed.id], false) {
					followed.deferredCompletion = true
				}
			}
			if report.Priority == "MESSAGE_PRIORITY_HIGH" {
				c.expectedWakes[report.Sender]++
				c.changed = c.now()
			}
		}
	}
	if unread != c.unread {
		c.unread = unread
		c.changed = c.now()
	}
	return nil
}

// readTranscript reads the lines that the child added to its transcript.
func (c *Children) readTranscript(followed *child, event *providers.StreamEvent) error {
	name := filepath.Join(followed.id, ".system_generated", "logs", "transcript.jsonl")
	return c.readLines(name, &followed.log, func(line []byte) { followed.step(line, c.root, event) })
}

// readLines passes each line that agy added to a transcript since the last
// read to handle. A line that agy still writes waits for the next read.
func (c *Children) readLines(name string, tail *transcriptTail, handle func([]byte)) error {
	file, err := c.brain.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	if info.Size() < tail.offset {
		// agy wrote the transcript again; the steps seen before are not
		// reported twice.
		*tail = transcriptTail{}
	}
	data := make([]byte, min(info.Size()-tail.offset, maxTranscriptRead))
	n, err := file.ReadAt(data, tail.offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read %s: %w", name, err)
	}
	tail.offset += int64(n)
	data = append(tail.partial, data[:n]...)
	tail.partial = nil
	for {
		line, rest, complete := bytes.Cut(data, []byte("\n"))
		if !complete {
			break
		}
		if tail.skipping {
			tail.skipping = false
		} else {
			handle(line)
		}
		data = rest
	}
	if len(data) > maxStepBytes {
		data, tail.skipping = nil, true
	}
	if !tail.skipping {
		tail.partial = data
	}
	return nil
}

type transcriptStep struct {
	StepIndex int    `json:"step_index"`
	Type      string `json:"type"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	Content   string `json:"content"`
	Error     string `json:"error"`
	ToolCalls []struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"tool_calls"`
}

// step reports one transcript line: a planner step's text and tool calls,
// or the result of the oldest call that waits for one. agy writes a step
// again as it changes, so a step reports only what is new.
func (followed *child) step(line []byte, root string, event *providers.StreamEvent) {
	var step transcriptStep
	if json.Unmarshal(line, &step) != nil {
		return
	}
	prefix := "antigravity:" + followed.id + ":" + strconv.Itoa(step.StepIndex)
	switch step.Type {
	case "CHECKPOINT", "SYSTEM_MESSAGE", "USER_INPUT":
		// The launch and messages from other conversations.
	case "PLANNER_RESPONSE":
		if text := strings.TrimSpace(step.Content); text != "" {
			seen, known := followed.texts[step.StepIndex]
			delta, grew := strings.CutPrefix(text, seen)
			switch {
			case !known:
				event.Text = append(event.Text, providers.TextFragment{ID: prefix, ThreadID: followed.id, Text: text, Complete: true})
				followed.lastText = text
			case grew && delta != "":
				event.Text = append(event.Text, providers.TextFragment{ID: prefix, ThreadID: followed.id, Delta: delta})
				followed.lastText = text
			}
			followed.texts[step.StepIndex] = text
		}
		for i := followed.calls[step.StepIndex]; i < len(step.ToolCalls); i++ {
			call := step.ToolCalls[i]
			activity, silent := toolActivity(prefix+":"+strconv.Itoa(i), call.Name, call.Args, root)
			activity.ThreadID = followed.id
			followed.pending = append(followed.pending, pendingCall{activity: activity, silent: silent})
			if !silent {
				event.Activities = append(event.Activities, activity)
			}
		}
		followed.calls[step.StepIndex] = max(followed.calls[step.StepIndex], len(step.ToolCalls))
	case "ERROR_MESSAGE":
		text := strings.TrimSpace(cmp.Or(step.Error, step.Content))
		if text == "" {
			return
		}
		label, _, _ := strings.Cut(text, "\n")
		event.Activities = append(event.Activities, providers.Activity{
			ID: prefix + ":error", ThreadID: followed.id, Kind: "tool", Status: "failed", Label: label, Detail: boundedDetail(text),
		})
	default:
		status := strings.ToUpper(strings.TrimSpace(step.Status))
		if status == "RUNNING" || status == "PENDING" || status == "IN_PROGRESS" ||
			followed.results[step.StepIndex] || len(followed.pending) == 0 {
			return
		}
		followed.results[step.StepIndex] = true
		pending := followed.pending[0]
		followed.pending = followed.pending[1:]
		activity := pending.activity
		activity.Status = "completed"
		switch status {
		case "ERROR", "FAILED", "CANCELED", "CANCELLED":
			activity.Status = "failed"
		}
		activity.Detail = boundedDetail(cmp.Or(step.Error, step.Content))
		if !pending.silent || activity.Status == "failed" {
			event.Activities = append(event.Activities, activity)
		}
	}
}

// labelArgs are the arguments that name what a tool call acts on, in order.
var labelArgs = []string{
	"CommandLine", "AbsolutePath", "TargetFile", "Path", "path", "File",
	"Query", "query", "Pattern", "SearchPath", "SearchDirectory", "DirectoryPath",
	"Url", "url", "Role", "toolSummary",
}

// toolActivity is a running tool call of a child. agy keeps each argument
// value as JSON text. A send_message call to the root is silent unless it
// fails because readReports emits its content as the child's report text.
func toolActivity(id, name string, args map[string]any, root string) (providers.Activity, bool) {
	decoded := make(map[string]any, len(args))
	for key, value := range args {
		if text, ok := value.(string); ok {
			var inner any
			if json.Unmarshal([]byte(text), &inner) == nil {
				value = inner
			}
		}
		decoded[key] = value
	}
	label := name
	for _, key := range labelArgs {
		if text, ok := decoded[key].(string); ok && text != "" {
			label = text
			break
		}
	}
	silent := false
	tool := name
	switch name {
	case providers.ManageTaskTool:
		action, taskID, _ := providers.ManageTaskInput(decoded)
		tool, label = providers.FormatManageTask(action, taskID, nil)
	case "send_message":
		if recipient, ok := decoded["Recipient"].(string); ok && recipient == root {
			silent = true
		} else if msg, ok := decoded["Message"].(string); ok {
			if line := firstLine(msg); line != "" {
				label = line
			}
		}
	}
	detail := ""
	if len(decoded) > 0 {
		if encoded, err := json.Marshal(decoded); err == nil {
			detail = boundedDetail(string(encoded))
		}
	}
	return providers.Activity{ID: id, Kind: toolKind(name), Status: "running", Label: label, Detail: detail, Tool: tool}, silent
}

func toolKind(name string) string {
	switch name {
	case "run_command", "send_command_input", "command_status":
		return "command"
	case "write_file", "edit_file", "write_to_file", "replace_file_content", "multi_replace_file_content":
		return "file-change"
	case "search_web", "read_url_content":
		return "web-search"
	case "invoke_subagent":
		return "delegated-agent"
	default:
		return "tool"
	}
}

func firstLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return boundedString(trimmed, 120)
		}
	}
	return ""
}

func boundedDetail(detail string) string {
	return boundedString(detail, maxDetailBytes)
}

func boundedString(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	end := limit
	for end > 0 && !utf8.ValidString(text[:end]) {
		end--
	}
	return text[:end] + "…"
}
