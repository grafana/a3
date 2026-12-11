package cursorsdk

// This file is the Go side of the worker protocol. worker/protocol.mjs is the
// Node side; keep the two in step and bump protocolVersion on a change that
// an older worker would misread.
//
// The protocol is JSON lines: one object per line, each with a "type". a3
// writes requests to the worker's stdin; the worker writes messages to its
// stdout and logs to stderr. One worker process runs one turn:
//
//	a3 → start            open or resume the agent and send the message
//	     ← agent          the agent's ID, the conversation to resume later
//	     ← run            the run's ID
//	     ← update ...     the SDK's interaction updates, as the SDK sends them
//	a3 → steer            add text to the running run (any time after run)
//	     ← steered        the outcome of one steer
//	a3 → cancel           cancel the run
//	     ← contextUsage   the context window after the run, when Cursor saved it
//	     ← done           the run's end, with the turn's token usage when Cursor
//	                      reported it; the worker then exits
//
// An MCP server whose tools a3 pre-approves goes in relayedServers instead
// of mcpServers: the worker lists its tools itself and offers them as the
// SDK's in-process custom tools, whose calls it forwards to the server. The
// SDK's local runtime cannot ask before an MCP call, so a sandboxed run
// refuses one; it runs custom tools without asking.
//
// A models request lists the account's models instead, and is answered by
// one models message. A login request signs the user in with Cursor's browser
// sign-in: the worker reports the sign-in page in a loginUrl message, writes
// the key Cursor mints to the 0600 file the request names, and ends with a
// login message; a cancel request ends the sign-in. A secret, the API key or
// an MCP header, only ever travels in a request on stdin or in that file,
// never on stdout, which a3 keeps as the conversation's output.
const protocolVersion = 3

// Request types, a3 to worker.
const (
	requestStart  = "start"
	requestSteer  = "steer"
	requestCancel = "cancel"
	requestModels = "models"
	requestLogin  = "login"
)

// Message types, worker to a3.
const (
	messageAgent        = "agent"
	messageRun          = "run"
	messageUpdate       = "update"
	messageSteered      = "steered"
	messageContextUsage = "contextUsage"
	messageDone         = "done"
	messageModels       = "models"
	messageLoginURL     = "loginUrl"
	messageLogin        = "login"
)

// startRequest opens the agent, or resumes AgentID, and sends Message, or
// summarizes the conversation.
type startRequest struct {
	Type    string `json:"type"`
	Version int    `json:"version"`
	// SDKDir holds node_modules/@cursor/sdk.
	SDKDir string `json:"sdkDir"`
	APIKey string `json:"apiKey,omitempty"`
	// AgentID resumes an earlier agent. Empty creates one.
	AgentID        string               `json:"agentId,omitempty"`
	Cwd            string               `json:"cwd"`
	Model          *modelSelection      `json:"model,omitempty"`
	Mode           string               `json:"mode"`
	Sandbox        *bool                `json:"sandbox,omitempty"`
	LocalNetwork   bool                 `json:"localNetwork,omitempty"`
	AutoReview     bool                 `json:"autoReview"`
	SettingSources []string             `json:"settingSources"`
	MCPServers     map[string]mcpServer `json:"mcpServers,omitempty"`
	RelayedServers []relayedServer      `json:"relayedServers,omitempty"`
	Message        userMessage          `json:"message"`
	Summarize      bool                 `json:"summarize,omitempty"`
}

// modelSelection is the SDK's ModelSelection.
type modelSelection struct {
	ID     string           `json:"id"`
	Params []modelParameter `json:"params,omitempty"`
}

type modelParameter struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

// mcpServer is the SDK's McpServerConfig: an "http" server at URL, or a
// "stdio" server that the agent starts with Command.
type mcpServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// relayedServer is a streamable HTTP MCP server whose Tools the worker offers
// as custom tools.
type relayedServer struct {
	Name    string            `json:"name"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Tools   []string          `json:"tools"`
}

// userMessage is the SDK's SDKUserMessage.
type userMessage struct {
	Text   string      `json:"text"`
	Images []userImage `json:"images,omitempty"`
}

type userImage struct {
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

type steerRequest struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Text string `json:"text"`
}

type cancelRequest struct {
	Type string `json:"type"`
}

// loginRequest signs in with Cursor's browser sign-in and writes the
// credential to CredentialFile, which must not exist yet.
type loginRequest struct {
	Type           string `json:"type"`
	Version        int    `json:"version"`
	SDKDir         string `json:"sdkDir"`
	APIKeyName     string `json:"apiKeyName"`
	CredentialFile string `json:"credentialFile"`
}

type modelsRequest struct {
	Type    string `json:"type"`
	Version int    `json:"version"`
	SDKDir  string `json:"sdkDir"`
	APIKey  string `json:"apiKey,omitempty"`
}

// message is any worker message. Each type fills its own fields.
type message struct {
	Type string `json:"type"`
	// agent
	AgentID string `json:"agentId,omitempty"`
	// run
	RunID string `json:"runId,omitempty"`
	// update
	Update *update `json:"update,omitempty"`
	// steered: ID is the steer request's ID; Outcome is one of the steer
	// outcomes below.
	ID      string `json:"id,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	// contextUsage
	UsedTokens int `json:"usedTokens,omitempty"`
	MaxTokens  int `json:"maxTokens,omitempty"`
	// done: Status is the SDK's RunResultStatus.
	Status string `json:"status,omitempty"`
	// done, steered and models: what failed.
	Error *workerError `json:"error,omitempty"`
	// models
	Models []model `json:"models,omitempty"`
	// loginUrl: the sign-in page to open.
	URL string `json:"url,omitempty"`
}

// The outcomes of a steer, from the SDK's SteerAckOutcome.
const (
	// steerDelivered: the run has the text.
	steerDelivered = "delivered"
	// steerFollowUp: nothing took the text; the caller keeps it for the next
	// turn.
	steerFollowUp = "followup"
	// steerQueued: Cursor queued the text as a run that follows this one;
	// the worker waits for that run too.
	steerQueued = "queued"
)

// The SDK's RunResultStatus values.
const (
	statusFinished  = "finished"
	statusCancelled = "cancelled"
	statusError     = "error"
)

type workerError struct {
	Message string `json:"message"`
	Code    string `json:"code,omitempty"`
}

// model is one entry of the SDK's model catalog, as the worker trims it: the
// fields a3 reads, every value a string.
type model struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	// Parameters are the parameters the model's value takes and their values.
	Parameters []modelParameterDefinition `json:"parameters,omitempty"`
	// Variants are the combinations Cursor names, such as "Opus 5.5 High".
	Variants []modelVariant `json:"variants,omitempty"`
}

type modelParameterDefinition struct {
	ID          string                `json:"id"`
	DisplayName string                `json:"displayName"`
	Values      []modelParameterValue `json:"values"`
}

type modelParameterValue struct {
	Value       string `json:"value"`
	DisplayName string `json:"displayName"`
}

type modelVariant struct {
	Params      []modelParameter `json:"params"`
	DisplayName string           `json:"displayName"`
	// IsDefault marks the variant Cursor selects when a value names none.
	IsDefault bool `json:"isDefault,omitempty"`
}
