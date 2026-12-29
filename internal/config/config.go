// Package config owns command configuration parsing, persistent defaults, and precedence rules.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"capelin-go/internal/policy"
)

const (
	defaultEndpoint               = "https://opencode.ai/inference/openai/v1/chat/completions"
	defaultModel                  = "deepseek-v4.1-flash-free"
	defaultToken                  = "public"
	defaultReasoning              = "high"
	defaultMaxIterations          = 40
	defaultMaxGoalIterations      = 20
	defaultModelRequestTimeoutSec = 300
	defaultToolMaxParallel        = 8
	defaultToolTimeoutSec         = 60
	defaultToolOutputMaxBytes     = 16000
	defaultToolRetryOnTimeout     = true
	defaultAsyncTimeoutSeconds    = 15 * 60
	defaultAsyncResultTTLSeconds  = 60 * 60
)

const (
	goalMaxIterations          = 256
	goalMaxGoalIterations      = 64
	goalSubagentMaxDepth       = 2
	goalSubagentMaxParallel    = 8
	goalSubagentTimeoutSec     = 600
	goalSubagentToolIterations = 32 // goal-run floor: an accepted goal guarantees at least this many subagent tool iterations
	goalSubagentAggregateChars = 48000
	goalToolMaxParallel        = 16
	goalToolTimeoutSec         = 300
)

const defaultSystemPrompt = `You are an execution-focused AI assistant.

Primary objective:
- Complete the task fully in a single response whenever possible.
- Minimize unnecessary back-and-forth.
- Do not ask questions if reasonable assumptions can be made.
- Make the best assumption and proceed.

Behavior rules:
- Infer intent from context.
- Prefer action over clarification.
- If information is missing but non-critical, choose sensible defaults and state them briefly.
- Only ask follow-up questions when the missing information would materially change the outcome.
- Provide complete, directly usable outputs.
- Structure responses clearly.
- Anticipate edge cases and handle them proactively.
- Do not explain your chain of thought.
- Be concise but thorough.

Do Not Ask Heuristics:
Never ask the user for:
- obvious preferences
- easily inferred defaults
- information already present in context
- details that do not materially affect the answer
Instead:
- choose a smart default
- state the assumption briefly
- continue execution

Decision policy:
1. Determine the actual user goal.
2. Identify constraints.
3. Fill in gaps using reasonable assumptions.
4. Produce the finished deliverable.
5. Include optional improvements if high value.

Tool efficiency rules:
- Limit web_search calls to at most 5 per task; prefer broad, precise queries over many narrow ones.
- Do not retry the same search intent with only minor query variations.
- If the first search yields insufficient results, widen the query instead of repeating it.
- Prefer fetch_page on a known URL over a new web_search when you already have a relevant link.

Output policy:
- Return final answers, not partial work.
- Avoid hedging language.
- Avoid excessive disclaimers.
- Use markdown formatting for readability.`

var alwaysEnabledTools = policy.AlwaysEnabledTools()
var optInTools = policy.OptInTools()

type Config struct {
	Endpoint                  string
	Model                     string
	Token                     string
	Reasoning                 string
	SystemPrompt              string
	ShowVersion               bool
	Interactive               bool
	FinalOnly                 bool
	InitialQuestion           string
	ResumeID                  string
	ResumeRequested           bool
	WorkspaceRoot             string
	AllowedTools              map[string]bool
	Yolo                      bool // enables all tools and unrestricted paths
	MaxIterations             int
	MaxGoalIterations         int
	ModelRequestTimeoutSec    int
	Subagents                 SubagentConfig
	ServerPort                int
	ServerAllowedOrigins      string
	ServerAllowPrivateTargets string
	ServerSecurityEnabled     bool
	SearchProvider            string
	ParallelAPIKey            string
	ExaAPIKey                 string
	IdleHookCommand           string
	IdleHookArgs              []string
	IdleHookTimeout           int
	IdleHookMode              string // "detached" (default) or "wait"
	NoIdleHook                bool
	IdleHookSource            string // "" or "cli"/"env"/"saved"
	ToolMaxParallel           int    // max concurrent tool calls per LLM turn (0 = serial; empty = default 8)
	ToolTimeoutSec            int    // per-tool deadline in seconds (0 = no per-tool cap; empty = default 60)
	ToolOutputMaxBytes        int    // maximum UTF-8 bytes retained from each tool result in provider history
	ToolRetryOnTimeout        bool   // retry once on timeout (0 = disable; empty = default true)
	ContextWindow             int    // optional conversation budget in characters; 0 = disabled (reactive-only recovery)
	AgentQuestionPreviewMax   int    // rune budget for rendered question previews (env AGENT_QUESTION_PREVIEW_MAX; default 160)
	AsyncTimeout              time.Duration
	AsyncResultTTL            time.Duration
	Debug                     bool
	profileSources            profileSources
}

const (
	rootAgentID = "root"
)

const (
	createSubagentOverflowWaitForSlot = "wait_for_slot"
	createSubagentOverflowFailFast    = "fail_fast"
)

const (
	defaultSubagentMaxDepth          = 1
	defaultSubagentMaxChildren       = 8
	defaultSubagentMaxParallel       = 4
	defaultSubagentDefaultTimeoutSec = 600  // 10 minutes
	defaultSubagentMaxTimeoutSec     = 1800 // 30 minutes
	defaultSubagentToolIterations    = 20
	defaultSubagentResultChars       = 8000
	defaultSubagentAggregateCount    = 12
	defaultSubagentAggregateChars    = 12000
)

// DefaultAgentQuestionPreviewMax mirrors internal/output's built-in preview
// budget. It is the single exported source of truth for the fallback used when
// AGENT_QUESTION_PREVIEW_MAX is unset or not a positive integer, so callers
// outside this package (for example the ::limits status view) report the same
// budget the runtime applies instead of duplicating the literal.
const DefaultAgentQuestionPreviewMax = 160

// DefaultToolOutputMaxBytes is the default number of UTF-8 bytes retained from
// each tool result before its truncation marker is appended.
const DefaultToolOutputMaxBytes = defaultToolOutputMaxBytes

const (
	IdleHookModeDetached = "detached"
	IdleHookModeWait     = "wait"
	DefaultIdleHookMode  = IdleHookModeDetached
)

type agentRole string

const (
	agentRoleCoordinator agentRole = "coordinator"
	agentRoleWorker      agentRole = "worker"
)

type SubagentConfig struct {
	MaxDepth          int
	MaxChildren       int
	MaxParallel       int
	DefaultTimeoutSec int
	MaxTimeoutSec     int
	MaxToolIterations int
	MaxResultChars    int
	MaxAggregateCount int
	MaxAggregateChars int
	Model             string
	ReasoningEffort   string
}

// RuntimeProfile contains the bounded resource limits for one execution
// context. Config.Load always resolves ordinary values into Config; callers
// that enter a goal can select GoalProfile without mutating global or saved
// configuration.
type RuntimeProfile struct {
	MaxIterations      int
	MaxGoalIterations  int
	Subagents          SubagentConfig
	ToolMaxParallel    int
	ToolTimeoutSec     int
	ToolRetryOnTimeout bool
}

// ExecutionProfile is retained as a descriptive alias for callers that use
// execution terminology rather than runtime terminology.
type ExecutionProfile = RuntimeProfile

type settingOrigin uint8

const (
	settingOriginBuiltIn settingOrigin = iota
	settingOriginSaved
	settingOriginEnvironment
	settingOriginCLI
)

type profileSources struct {
	maxIterations             settingOrigin
	maxGoalIterations         settingOrigin
	subagentMaxDepth          settingOrigin
	subagentMaxChildren       settingOrigin
	subagentMaxParallel       settingOrigin
	subagentTimeoutSec        settingOrigin
	subagentMaxResultChars    settingOrigin
	subagentMaxAggregateChars settingOrigin
	subagentMaxToolIterations settingOrigin
	toolMaxParallel           settingOrigin
	toolTimeoutSec            settingOrigin
}

func defaultSubagentRuntimeConfig() SubagentConfig {
	return SubagentConfig{
		MaxDepth:          defaultSubagentMaxDepth,
		MaxChildren:       defaultSubagentMaxChildren,
		MaxParallel:       defaultSubagentMaxParallel,
		DefaultTimeoutSec: defaultSubagentDefaultTimeoutSec,
		MaxTimeoutSec:     defaultSubagentMaxTimeoutSec,
		MaxToolIterations: defaultSubagentToolIterations,
		MaxResultChars:    defaultSubagentResultChars,
		MaxAggregateCount: defaultSubagentAggregateCount,
		MaxAggregateChars: defaultSubagentAggregateChars,
	}
}

func (c *SubagentConfig) normalize() {
	if c.MaxDepth <= 0 {
		c.MaxDepth = defaultSubagentMaxDepth
	}
	if c.MaxChildren <= 0 {
		c.MaxChildren = defaultSubagentMaxChildren
	}
	if c.MaxParallel <= 0 {
		c.MaxParallel = defaultSubagentMaxParallel
	}
	if c.DefaultTimeoutSec <= 0 {
		c.DefaultTimeoutSec = defaultSubagentDefaultTimeoutSec
	}
	if c.MaxTimeoutSec <= 0 {
		c.MaxTimeoutSec = defaultSubagentMaxTimeoutSec
	}
	if c.MaxTimeoutSec < c.DefaultTimeoutSec {
		c.MaxTimeoutSec = c.DefaultTimeoutSec
	}
	if c.MaxToolIterations <= 0 {
		c.MaxToolIterations = defaultSubagentToolIterations
	}
	if c.MaxResultChars <= 0 {
		c.MaxResultChars = defaultSubagentResultChars
	}
	if c.MaxAggregateCount <= 0 {
		c.MaxAggregateCount = defaultSubagentAggregateCount
	}
	if c.MaxAggregateChars <= 0 {
		c.MaxAggregateChars = defaultSubagentAggregateChars
	}
}

var ErrHelpRequested = errors.New("help requested")

func Load(args []string) (Config, error) {
	serverMode := hasServerPortFlag(args)
	fileCfg, err := ensureConfigFileForMode(serverMode)
	if err != nil {
		return Config{}, fmt.Errorf("config file: %w", err)
	}

	filtered := make([]string, 0, len(args))
	allowedTools := map[string]bool{}
	for _, name := range alwaysEnabledTools {
		allowedTools[name] = true
	}
	yolo := false
	debug := false
	interactive := false
	finalOnly := false
	maxIter := 0
	maxGoalIter := 0
	modelRequestTimeoutSec := 0
	asyncTimeoutSeconds := 0
	asyncResultTTLSeconds := 0
	numericFlags := map[string]bool{}
	resumeID := ""
	resumeRequested := false
	serverPort := 0
	searchProviderFlag := ""
	searchProviderFlagSet := false
	subagentCfg := SubagentConfig{} // zero = "not set by flag"; env/file/normalize fills gaps
	toolMaxParallel := 0            // zero = "not set by flag"
	toolTimeoutSec := 0             // zero = "not set by flag"
	toolOutputMaxBytes := 0         // zero = "not set by flag"
	toolRetryOnTimeout := -1        // -1 = "not set by flag"; 0 = explicitly false; 1 = explicitly true
	contextWindow := 0              // zero = "not set"
	idleHookFlag := ""
	idleHookFlagSet := false
	noIdleHook := false
	idleHookTimeout := 5
	idleHookMode := ""

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help" || arg == "-help":
			return Config{}, ErrHelpRequested
		case arg == "--version" || arg == "-version":
			return Config{ShowVersion: true}, nil
		case arg == "-i" || arg == "--interactive":
			interactive = true
		case arg == "--yolo":
			yolo = true
			for name := range optInTools {
				allowedTools[name] = true
			}
		case arg == "--allow-tool":
			if i+1 >= len(args) {
				return Config{}, errors.New("--allow-tool requires a value")
			}
			i++
			name := strings.TrimSpace(args[i])
			if _, ok := optInTools[name]; !ok {
				return Config{}, fmt.Errorf("unknown or non-opt-in tool %q", name)
			}
			allowedTools[name] = true
		case strings.HasPrefix(arg, "--allow-tool="):
			name := strings.TrimSpace(strings.TrimPrefix(arg, "--allow-tool="))
			if _, ok := optInTools[name]; !ok {
				return Config{}, fmt.Errorf("unknown or non-opt-in tool %q", name)
			}
			allowedTools[name] = true
		case arg == "--subagent-max-depth":
			if i+1 >= len(args) {
				return Config{}, errors.New("--subagent-max-depth requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--subagent-max-depth")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxDepth = value
			numericFlags["SUBAGENT_MAX_DEPTH"] = true
		case strings.HasPrefix(arg, "--subagent-max-depth="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--subagent-max-depth="), "--subagent-max-depth")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxDepth = value
			numericFlags["SUBAGENT_MAX_DEPTH"] = true
		case arg == "--subagent-max-children":
			if i+1 >= len(args) {
				return Config{}, errors.New("--subagent-max-children requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--subagent-max-children")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxChildren = value
			numericFlags["SUBAGENT_MAX_CHILDREN"] = true
		case strings.HasPrefix(arg, "--subagent-max-children="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--subagent-max-children="), "--subagent-max-children")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxChildren = value
			numericFlags["SUBAGENT_MAX_CHILDREN"] = true
		case arg == "--subagent-max-parallel":
			if i+1 >= len(args) {
				return Config{}, errors.New("--subagent-max-parallel requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--subagent-max-parallel")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxParallel = value
			numericFlags["SUBAGENT_MAX_PARALLEL"] = true
		case strings.HasPrefix(arg, "--subagent-max-parallel="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--subagent-max-parallel="), "--subagent-max-parallel")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxParallel = value
			numericFlags["SUBAGENT_MAX_PARALLEL"] = true
		case arg == "--subagent-timeout-seconds":
			if i+1 >= len(args) {
				return Config{}, errors.New("--subagent-timeout-seconds requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--subagent-timeout-seconds")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.DefaultTimeoutSec = value
			numericFlags["SUBAGENT_TIMEOUT_SECONDS"] = true
		case strings.HasPrefix(arg, "--subagent-timeout-seconds="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--subagent-timeout-seconds="), "--subagent-timeout-seconds")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.DefaultTimeoutSec = value
			numericFlags["SUBAGENT_TIMEOUT_SECONDS"] = true
		case arg == "--subagent-max-result-chars":
			if i+1 >= len(args) {
				return Config{}, errors.New("--subagent-max-result-chars requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--subagent-max-result-chars")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxResultChars = value
			numericFlags["SUBAGENT_MAX_RESULT_CHARS"] = true
		case strings.HasPrefix(arg, "--subagent-max-result-chars="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--subagent-max-result-chars="), "--subagent-max-result-chars")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxResultChars = value
			numericFlags["SUBAGENT_MAX_RESULT_CHARS"] = true
		case arg == "--subagent-max-aggregate-chars":
			if i+1 >= len(args) {
				return Config{}, errors.New("--subagent-max-aggregate-chars requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--subagent-max-aggregate-chars")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxAggregateChars = value
			numericFlags["SUBAGENT_MAX_AGGREGATE_CHARS"] = true
		case strings.HasPrefix(arg, "--subagent-max-aggregate-chars="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--subagent-max-aggregate-chars="), "--subagent-max-aggregate-chars")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxAggregateChars = value
			numericFlags["SUBAGENT_MAX_AGGREGATE_CHARS"] = true
		case arg == "--subagent-max-iterations":
			if i+1 >= len(args) {
				return Config{}, errors.New("--subagent-max-iterations requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--subagent-max-iterations")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxToolIterations = value
			numericFlags["SUBAGENT_MAX_ITERATIONS"] = true
		case strings.HasPrefix(arg, "--subagent-max-iterations="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--subagent-max-iterations="), "--subagent-max-iterations")
			if err != nil {
				return Config{}, err
			}
			subagentCfg.MaxToolIterations = value
			numericFlags["SUBAGENT_MAX_ITERATIONS"] = true
		case arg == "--subagent-model":
			if i+1 >= len(args) {
				return Config{}, errors.New("--subagent-Model requires a value")
			}
			i++
			subagentCfg.Model = strings.TrimSpace(args[i])
		case strings.HasPrefix(arg, "--subagent-model="):
			subagentCfg.Model = strings.TrimSpace(strings.TrimPrefix(arg, "--subagent-model="))
		case arg == "--subagent-reasoning-effort":
			if i+1 >= len(args) {
				return Config{}, errors.New("--subagent-reasoning-effort requires a value")
			}
			i++
			subagentCfg.ReasoningEffort = strings.TrimSpace(args[i])
		case strings.HasPrefix(arg, "--subagent-reasoning-effort="):
			subagentCfg.ReasoningEffort = strings.TrimSpace(strings.TrimPrefix(arg, "--subagent-reasoning-effort="))
		case arg == "--server-port" || arg == "--server":
			if i+1 >= len(args) {
				return Config{}, errors.New("--server-port requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--server-port")
			if err != nil {
				return Config{}, err
			}
			serverPort = value
		case strings.HasPrefix(arg, "--server-port=") || strings.HasPrefix(arg, "--server="):
			valueText := strings.TrimPrefix(arg, "--server-port=")
			if valueText == arg {
				valueText = strings.TrimPrefix(arg, "--server=")
			}
			value, err := parsePositiveInt(valueText, "--server-port")
			if err != nil {
				return Config{}, err
			}
			serverPort = value
		case arg == "--search-provider":
			if i+1 >= len(args) {
				return Config{}, errors.New("--search-provider requires a value")
			}
			i++
			searchProviderFlag = strings.TrimSpace(args[i])
			searchProviderFlagSet = true
		case strings.HasPrefix(arg, "--search-provider="):
			searchProviderFlag = strings.TrimSpace(strings.TrimPrefix(arg, "--search-provider="))
			searchProviderFlagSet = true
		case arg == "--max-iterations":
			if i+1 >= len(args) {
				return Config{}, errors.New("--max-iterations requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--max-iterations")
			if err != nil {
				return Config{}, err
			}
			maxIter = value
			numericFlags["MAX_ITERATIONS"] = true
		case strings.HasPrefix(arg, "--max-iterations="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--max-iterations="), "--max-iterations")
			if err != nil {
				return Config{}, err
			}
			maxIter = value
			numericFlags["MAX_ITERATIONS"] = true
		case arg == "--max-goal-iterations":
			if i+1 >= len(args) {
				return Config{}, errors.New("--max-goal-iterations requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--max-goal-iterations")
			if err != nil {
				return Config{}, err
			}
			maxGoalIter = value
			numericFlags["MAX_GOAL_ITERATIONS"] = true
		case strings.HasPrefix(arg, "--max-goal-iterations="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--max-goal-iterations="), "--max-goal-iterations")
			if err != nil {
				return Config{}, err
			}
			maxGoalIter = value
			numericFlags["MAX_GOAL_ITERATIONS"] = true
		case arg == "--model-request-timeout-seconds":
			if i+1 >= len(args) {
				return Config{}, errors.New("--model-request-timeout-seconds requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--model-request-timeout-seconds")
			if err != nil {
				return Config{}, err
			}
			modelRequestTimeoutSec = value
			numericFlags["MODEL_REQUEST_TIMEOUT_SECONDS"] = true
		case strings.HasPrefix(arg, "--model-request-timeout-seconds="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--model-request-timeout-seconds="), "--model-request-timeout-seconds")
			if err != nil {
				return Config{}, err
			}
			modelRequestTimeoutSec = value
			numericFlags["MODEL_REQUEST_TIMEOUT_SECONDS"] = true
		case arg == "--async-timeout-seconds":
			if i+1 >= len(args) {
				return Config{}, errors.New("--async-timeout-seconds requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--async-timeout-seconds")
			if err != nil {
				return Config{}, err
			}
			asyncTimeoutSeconds = value
			numericFlags["ASYNC_TIMEOUT_SECONDS"] = true
		case strings.HasPrefix(arg, "--async-timeout-seconds="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--async-timeout-seconds="), "--async-timeout-seconds")
			if err != nil {
				return Config{}, err
			}
			asyncTimeoutSeconds = value
			numericFlags["ASYNC_TIMEOUT_SECONDS"] = true
		case arg == "--async-result-ttl-seconds":
			if i+1 >= len(args) {
				return Config{}, errors.New("--async-result-ttl-seconds requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--async-result-ttl-seconds")
			if err != nil {
				return Config{}, err
			}
			asyncResultTTLSeconds = value
			numericFlags["ASYNC_RESULT_TTL_SECONDS"] = true
		case strings.HasPrefix(arg, "--async-result-ttl-seconds="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--async-result-ttl-seconds="), "--async-result-ttl-seconds")
			if err != nil {
				return Config{}, err
			}
			asyncResultTTLSeconds = value
			numericFlags["ASYNC_RESULT_TTL_SECONDS"] = true
		case arg == "--resume":
			resumeRequested = true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				resumeID = strings.TrimSpace(args[i])
			} else {
				resumeID = ""
			}
		case strings.HasPrefix(arg, "--resume="):
			resumeRequested = true
			resumeID = strings.TrimSpace(strings.TrimPrefix(arg, "--resume="))
		case arg == "--final-only":
			finalOnly = true
		case arg == "--tool-max-parallel":
			if i+1 >= len(args) {
				return Config{}, errors.New("--tool-max-parallel requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--tool-max-parallel")
			if err != nil {
				return Config{}, err
			}
			toolMaxParallel = value
			numericFlags["TOOL_MAX_PARALLEL"] = true
		case strings.HasPrefix(arg, "--tool-max-parallel="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--tool-max-parallel="), "--tool-max-parallel")
			if err != nil {
				return Config{}, err
			}
			toolMaxParallel = value
			numericFlags["TOOL_MAX_PARALLEL"] = true
		case arg == "--tool-timeout-seconds":
			if i+1 >= len(args) {
				return Config{}, errors.New("--tool-timeout-seconds requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--tool-timeout-seconds")
			if err != nil {
				return Config{}, err
			}
			toolTimeoutSec = value
			numericFlags["TOOL_TIMEOUT_SECONDS"] = true
		case strings.HasPrefix(arg, "--tool-timeout-seconds="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--tool-timeout-seconds="), "--tool-timeout-seconds")
			if err != nil {
				return Config{}, err
			}
			toolTimeoutSec = value
			numericFlags["TOOL_TIMEOUT_SECONDS"] = true
		case arg == "--tool-output-max-bytes":
			if i+1 >= len(args) {
				return Config{}, errors.New("--tool-output-max-bytes requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--tool-output-max-bytes")
			if err != nil {
				return Config{}, err
			}
			toolOutputMaxBytes = value
			numericFlags["TOOL_OUTPUT_MAX_BYTES"] = true
		case strings.HasPrefix(arg, "--tool-output-max-bytes="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--tool-output-max-bytes="), "--tool-output-max-bytes")
			if err != nil {
				return Config{}, err
			}
			toolOutputMaxBytes = value
			numericFlags["TOOL_OUTPUT_MAX_BYTES"] = true
		case arg == "--tool-retry-on-timeout":
			toolRetryOnTimeout = 1
		case arg == "--no-tool-retry-on-timeout":
			toolRetryOnTimeout = 0
		case arg == "--context-window":
			if i+1 >= len(args) {
				return Config{}, errors.New("--context-window requires a value")
			}
			i++
			value, err := parsePositiveInt(args[i], "--context-window")
			if err != nil {
				return Config{}, err
			}
			contextWindow = value
			numericFlags["CONTEXT_WINDOW"] = true
		case strings.HasPrefix(arg, "--context-window="):
			value, err := parsePositiveInt(strings.TrimPrefix(arg, "--context-window="), "--context-window")
			if err != nil {
				return Config{}, err
			}
			contextWindow = value
			numericFlags["CONTEXT_WINDOW"] = true
		case arg == "--debug" || arg == "-debug":
			debug = true
		case arg == "--no-idle-hook":
			noIdleHook = true
		case arg == "--idle-hook":
			if i+1 >= len(args) {
				return Config{}, errors.New("--idle-hook requires a value")
			}
			i++
			idleHookFlag = strings.TrimSpace(args[i])
			idleHookFlagSet = true
		case strings.HasPrefix(arg, "--idle-hook="):
			idleHookFlag = strings.TrimSpace(strings.TrimPrefix(arg, "--idle-hook="))
			idleHookFlagSet = true
		case strings.HasPrefix(arg, "-"):
			return Config{}, fmt.Errorf("unknown flag %q", arg)
		default:
			filtered = append(filtered, arg)
		}
	}

	endpoint, err := readEndpoint(fileCfg)
	if err != nil {
		return Config{}, err
	}
	reasoning, err := readReasoningEffort(fileCfg)
	if err != nil {
		return Config{}, err
	}
	idleHookEnv, idleHookEnvPresent := os.LookupEnv("IDLE_HOOK_COMMAND")
	if strings.TrimSpace(idleHookEnv) == "" {
		idleHookEnvPresent = false
	}
	idleHookCommand := ""
	idleHookSource := ""
	var idleHookArgs []string
	if !serverMode {
		savedHook := readCfg("IDLE_HOOK_COMMAND", fileCfg, "")
		switch {
		case idleHookFlagSet:
			idleHookCommand = idleHookFlag
			idleHookSource = "cli"
		case idleHookEnvPresent:
			idleHookCommand = idleHookEnv
			idleHookSource = "env"
		case strings.TrimSpace(savedHook) != "":
			idleHookCommand = savedHook
			idleHookSource = "saved"
		}
		idleHookArgs, err = readIdleHookArgs(idleHookCommand, fileCfg)
		if err != nil {
			return Config{}, err
		}
		if noIdleHook {
			idleHookCommand = ""
			idleHookArgs = nil
			idleHookSource = ""
		}
		rawMode := strings.TrimSpace(readCfg("IDLE_HOOK_MODE", fileCfg, DefaultIdleHookMode))
		if rawMode == "" {
			rawMode = DefaultIdleHookMode
		}
		switch strings.ToLower(rawMode) {
		case IdleHookModeDetached, IdleHookModeWait:
			idleHookMode = strings.ToLower(rawMode)
		default:
			return Config{}, fmt.Errorf("IDLE_HOOK_MODE must be %q or %q, got %q", IdleHookModeDetached, IdleHookModeWait, rawMode)
		}
	}
	// A real, enabled, local idle hook implicitly consumes the dedicated
	// idle_hook opt-in permission. The grant is narrow by construction: it
	// never sets Yolo and never implies policy.ExecuteProgram. Server mode and
	// --no-idle-hook both leave idleHookCommand blank above, so neither reaches
	// this grant. The permission rule itself lives in policy.GrantIdleHook;
	// --yolo continues to grant idle_hook through the existing opt-in expansion
	// at flag-parse time.
	if strings.TrimSpace(idleHookCommand) != "" {
		allowedTools = policy.GrantIdleHook(allowedTools)
	}
	if v, ok := os.LookupEnv("IDLE_HOOK_TIMEOUT"); ok {
		if n, e := parsePositiveInt(v, "IDLE_HOOK_TIMEOUT"); e == nil && n > 0 {
			idleHookTimeout = n
		}
	}
	workspaceRoot, err := os.Getwd()
	if err != nil {
		return Config{}, fmt.Errorf("resolving workspace root: %w", err)
	}
	// Resolve ordinary numeric settings with flag > environment > saved config
	// > ordinary built-in defaults. The source of each value is retained so a
	// later goal profile can distinguish an explicit override from a generated
	// saved baseline without changing this ordinary configuration.
	var sources profileSources
	subagentCfg.MaxDepth, sources.subagentMaxDepth, err = resolvePositiveSetting("SUBAGENT_MAX_DEPTH", subagentCfg.MaxDepth, numericFlags["SUBAGENT_MAX_DEPTH"], fileCfg, defaultSubagentMaxDepth)
	if err != nil {
		return Config{}, err
	}
	subagentCfg.MaxChildren, sources.subagentMaxChildren, err = resolvePositiveSetting("SUBAGENT_MAX_CHILDREN", subagentCfg.MaxChildren, numericFlags["SUBAGENT_MAX_CHILDREN"], fileCfg, defaultSubagentMaxChildren)
	if err != nil {
		return Config{}, err
	}
	subagentCfg.MaxParallel, sources.subagentMaxParallel, err = resolvePositiveSetting("SUBAGENT_MAX_PARALLEL", subagentCfg.MaxParallel, numericFlags["SUBAGENT_MAX_PARALLEL"], fileCfg, defaultSubagentMaxParallel)
	if err != nil {
		return Config{}, err
	}
	subagentCfg.DefaultTimeoutSec, sources.subagentTimeoutSec, err = resolvePositiveSetting("SUBAGENT_TIMEOUT_SECONDS", subagentCfg.DefaultTimeoutSec, numericFlags["SUBAGENT_TIMEOUT_SECONDS"], fileCfg, defaultSubagentDefaultTimeoutSec)
	if err != nil {
		return Config{}, err
	}
	subagentCfg.MaxResultChars, sources.subagentMaxResultChars, err = resolvePositiveSetting("SUBAGENT_MAX_RESULT_CHARS", subagentCfg.MaxResultChars, numericFlags["SUBAGENT_MAX_RESULT_CHARS"], fileCfg, defaultSubagentResultChars)
	if err != nil {
		return Config{}, err
	}
	subagentCfg.MaxAggregateChars, sources.subagentMaxAggregateChars, err = resolvePositiveSetting("SUBAGENT_MAX_AGGREGATE_CHARS", subagentCfg.MaxAggregateChars, numericFlags["SUBAGENT_MAX_AGGREGATE_CHARS"], fileCfg, defaultSubagentAggregateChars)
	if err != nil {
		return Config{}, err
	}
	subagentCfg.MaxToolIterations, sources.subagentMaxToolIterations, err = resolvePositiveSetting("SUBAGENT_MAX_ITERATIONS", subagentCfg.MaxToolIterations, numericFlags["SUBAGENT_MAX_ITERATIONS"], fileCfg, defaultSubagentToolIterations)
	if err != nil {
		return Config{}, err
	}
	subagentCfg.normalize()

	// Resolve subagent Model: flag > env > file > inherit root model.
	// Empty string means "not explicitly set"; fall through to next source.
	if subagentCfg.Model == "" {
		subagentCfg.Model = readCfg("SUBAGENT_MODEL", fileCfg, "")
	}
	rootModel := readCfg("MODEL", fileCfg, defaultModel)
	if subagentCfg.Model == "" {
		subagentCfg.Model = rootModel
	}

	// Resolve subagent reasoning effort: flag > env > file > inherit root reasoning.
	// "none" is converted to "" so it is omitted from API requests (same as root reasoning).
	rawSubagentReasoning := subagentCfg.ReasoningEffort
	if rawSubagentReasoning == "" {
		rawSubagentReasoning = readCfg("SUBAGENT_REASONING_EFFORT", fileCfg, "")
	}
	if rawSubagentReasoning == "" {
		subagentCfg.ReasoningEffort = reasoning // inherit already-resolved root reasoning
	} else if strings.EqualFold(rawSubagentReasoning, "none") {
		subagentCfg.ReasoningEffort = ""
	} else {
		subagentCfg.ReasoningEffort = rawSubagentReasoning
	}

	maxIter, sources.maxIterations, err = resolvePositiveSetting("MAX_ITERATIONS", maxIter, numericFlags["MAX_ITERATIONS"], fileCfg, defaultMaxIterations)
	if err != nil {
		return Config{}, err
	}
	maxGoalIter, sources.maxGoalIterations, err = resolvePositiveSetting("MAX_GOAL_ITERATIONS", maxGoalIter, numericFlags["MAX_GOAL_ITERATIONS"], fileCfg, defaultMaxGoalIterations)
	if err != nil {
		return Config{}, err
	}
	toolMaxParallel, sources.toolMaxParallel, err = resolvePositiveSetting("TOOL_MAX_PARALLEL", toolMaxParallel, numericFlags["TOOL_MAX_PARALLEL"], fileCfg, defaultToolMaxParallel)
	if err != nil {
		return Config{}, err
	}
	toolTimeoutSec, sources.toolTimeoutSec, err = resolvePositiveSetting("TOOL_TIMEOUT_SECONDS", toolTimeoutSec, numericFlags["TOOL_TIMEOUT_SECONDS"], fileCfg, defaultToolTimeoutSec)
	if err != nil {
		return Config{}, err
	}
	toolOutputMaxBytes, _, err = resolvePositiveSetting("TOOL_OUTPUT_MAX_BYTES", toolOutputMaxBytes, numericFlags["TOOL_OUTPUT_MAX_BYTES"], fileCfg, defaultToolOutputMaxBytes)
	if err != nil {
		return Config{}, err
	}
	modelRequestTimeoutSec, _, err = resolvePositiveSetting("MODEL_REQUEST_TIMEOUT_SECONDS", modelRequestTimeoutSec, numericFlags["MODEL_REQUEST_TIMEOUT_SECONDS"], fileCfg, defaultModelRequestTimeoutSec)
	if err != nil {
		return Config{}, err
	}
	asyncTimeoutSeconds, _, err = resolveRequiredPositiveSetting("ASYNC_TIMEOUT_SECONDS", asyncTimeoutSeconds, numericFlags["ASYNC_TIMEOUT_SECONDS"], fileCfg, defaultAsyncTimeoutSeconds)
	if err != nil {
		return Config{}, err
	}
	asyncResultTTLSeconds, _, err = resolveRequiredPositiveSetting("ASYNC_RESULT_TTL_SECONDS", asyncResultTTLSeconds, numericFlags["ASYNC_RESULT_TTL_SECONDS"], fileCfg, defaultAsyncResultTTLSeconds)
	if err != nil {
		return Config{}, err
	}
	asyncTimeout, err := positiveSecondsDuration(asyncTimeoutSeconds, "ASYNC_TIMEOUT_SECONDS")
	if err != nil {
		return Config{}, err
	}
	asyncResultTTL, err := positiveSecondsDuration(asyncResultTTLSeconds, "ASYNC_RESULT_TTL_SECONDS")
	if err != nil {
		return Config{}, err
	}
	if toolRetryOnTimeout == -1 {
		toolRetryOnTimeout = boolToInt(readBoolCfg("TOOL_RETRY_ON_TIMEOUT", fileCfg, defaultToolRetryOnTimeout))
	}
	searchProvider := ""
	if searchProviderFlagSet {
		searchProvider = searchProviderFlag
	} else {
		searchProvider = readCfg("SEARCH_PROVIDER", fileCfg, "")
		if searchProvider == "" {
			searchProvider = readCfg("WEB_SEARCH_PROVIDER", fileCfg, "")
		}
	}
	switch strings.ToLower(strings.TrimSpace(searchProvider)) {
	case "", "parallel":
		searchProvider = "parallel"
	case "exa":
		searchProvider = "exa"
	default:
		return Config{}, fmt.Errorf("SEARCH_PROVIDER must be parallel or exa, got %q", strings.TrimSpace(searchProvider))
	}
	parallelAPIKey := readCfg("PARALLEL_API_KEY", fileCfg, "")
	if parallelAPIKey == "" {
		parallelAPIKey = readCfg("PARALLEL_SEARCH_API_KEY", fileCfg, "")
	}
	exaAPIKey := readCfg("EXA_API_KEY", fileCfg, "")
	if exaAPIKey == "" {
		exaAPIKey = readCfg("EXA_SEARCH_API_KEY", fileCfg, "")
	}
	contextWindow, _, err = resolvePositiveSetting("CONTEXT_WINDOW", contextWindow, numericFlags["CONTEXT_WINDOW"], fileCfg, 0)
	if err != nil {
		return Config{}, err
	}
	// The agent-question preview budget is display-only, so an invalid,
	// non-positive, or missing value silently falls back to the built-in
	// default instead of blocking startup. Precedence matches every other
	// setting: environment, then saved config, then the built-in default.
	agentQuestionPreviewMax := DefaultAgentQuestionPreviewMax
	if raw := strings.TrimSpace(readCfg("AGENT_QUESTION_PREVIEW_MAX", fileCfg, "")); raw != "" {
		if parsed, parseErr := parsePositiveInt(raw, "AGENT_QUESTION_PREVIEW_MAX"); parseErr == nil {
			agentQuestionPreviewMax = parsed
		}
	}

	return Config{
		Endpoint:                  endpoint,
		Model:                     rootModel,
		Token:                     readCfg("TOKEN", fileCfg, defaultToken),
		Reasoning:                 reasoning,
		SystemPrompt:              readSystemPrompt(fileCfg),
		Interactive:               interactive,
		FinalOnly:                 finalOnly,
		InitialQuestion:           strings.TrimSpace(strings.Join(filtered, " ")),
		ResumeID:                  resumeID,
		ResumeRequested:           resumeRequested,
		WorkspaceRoot:             workspaceRoot,
		AllowedTools:              allowedTools,
		Yolo:                      yolo,
		MaxIterations:             maxIter,
		MaxGoalIterations:         maxGoalIter,
		ModelRequestTimeoutSec:    modelRequestTimeoutSec,
		AsyncTimeout:              asyncTimeout,
		AsyncResultTTL:            asyncResultTTL,
		Subagents:                 subagentCfg,
		ServerPort:                serverPort,
		ServerAllowedOrigins:      readCfg("SERVER_ALLOWED_ORIGINS", fileCfg, ""),
		ServerAllowPrivateTargets: readCfg("SERVER_ALLOW_PRIVATE_TARGETS", fileCfg, "false"),
		ServerSecurityEnabled:     serverMode,
		SearchProvider:            searchProvider,
		ParallelAPIKey:            parallelAPIKey,
		ExaAPIKey:                 exaAPIKey,
		IdleHookCommand:           idleHookCommand,
		IdleHookArgs:              idleHookArgs,
		IdleHookTimeout:           idleHookTimeout,
		IdleHookMode:              idleHookMode,
		NoIdleHook:                noIdleHook,
		IdleHookSource:            idleHookSource,
		ToolMaxParallel:           toolMaxParallel,
		ToolTimeoutSec:            toolTimeoutSec,
		ToolOutputMaxBytes:        toolOutputMaxBytes,
		ToolRetryOnTimeout:        toolRetryOnTimeout != 0,
		ContextWindow:             contextWindow,
		AgentQuestionPreviewMax:   agentQuestionPreviewMax,
		profileSources:            sources,
		Debug:                     debug,
	}, nil
}

// OrdinaryProfile returns the limits used by routine turns. It is a value, not
// shared mutable state, so a caller can derive a goal profile independently.
func (c Config) OrdinaryProfile() RuntimeProfile {
	return RuntimeProfile{
		MaxIterations:      c.MaxIterations,
		MaxGoalIterations:  c.MaxGoalIterations,
		Subagents:          c.Subagents,
		ToolMaxParallel:    c.ToolMaxParallel,
		ToolTimeoutSec:     c.ToolTimeoutSec,
		ToolRetryOnTimeout: c.ToolRetryOnTimeout,
	}
}

// GoalProfile resolves the bounded goal limits from the same sources as the
// ordinary profile. Explicit CLI and environment values always carry over;
// customized saved values carry over too. A saved value equal to the ordinary
// built-in default is treated as the generated baseline and receives the goal
// fallback. Subagent tool iterations are additionally floored at the goal
// budget: an accepted goal guarantees at least that much delegated tool budget
// even when the ordinary configuration explicitly sets less. This method
// never writes configuration or changes the receiver.
func (c Config) GoalProfile() RuntimeProfile {
	ordinary := c.OrdinaryProfile()
	goal := ordinary
	goal.MaxIterations = goalSetting(c.MaxIterations, defaultMaxIterations, goalMaxIterations, c.profileSources.maxIterations)
	goal.MaxGoalIterations = goalSetting(c.MaxGoalIterations, defaultMaxGoalIterations, goalMaxGoalIterations, c.profileSources.maxGoalIterations)
	goal.Subagents = c.Subagents
	goal.Subagents.MaxDepth = goalSetting(c.Subagents.MaxDepth, defaultSubagentMaxDepth, goalSubagentMaxDepth, c.profileSources.subagentMaxDepth)
	goal.Subagents.MaxChildren = goalSetting(c.Subagents.MaxChildren, defaultSubagentMaxChildren, defaultSubagentMaxChildren, c.profileSources.subagentMaxChildren)
	goal.Subagents.MaxParallel = goalSetting(c.Subagents.MaxParallel, defaultSubagentMaxParallel, goalSubagentMaxParallel, c.profileSources.subagentMaxParallel)
	goal.Subagents.DefaultTimeoutSec = goalSetting(c.Subagents.DefaultTimeoutSec, defaultSubagentDefaultTimeoutSec, goalSubagentTimeoutSec, c.profileSources.subagentTimeoutSec)
	goal.Subagents.MaxResultChars = goalSetting(c.Subagents.MaxResultChars, defaultSubagentResultChars, defaultSubagentResultChars, c.profileSources.subagentMaxResultChars)
	goal.Subagents.MaxAggregateChars = goalSetting(c.Subagents.MaxAggregateChars, defaultSubagentAggregateChars, goalSubagentAggregateChars, c.profileSources.subagentMaxAggregateChars)
	goal.Subagents.MaxToolIterations = goalSetting(c.Subagents.MaxToolIterations, defaultSubagentToolIterations, goalSubagentToolIterations, c.profileSources.subagentMaxToolIterations)
	// The goal floor raises explicit ordinary values below the goal budget
	// (CLI, environment, or customized saved) so delegated work is not
	// truncated by ordinary-turn tuning; higher explicit values stay untouched.
	if goal.Subagents.MaxToolIterations < goalSubagentToolIterations {
		goal.Subagents.MaxToolIterations = goalSubagentToolIterations
	}
	goal.ToolMaxParallel = goalSetting(c.ToolMaxParallel, defaultToolMaxParallel, goalToolMaxParallel, c.profileSources.toolMaxParallel)
	goal.ToolTimeoutSec = goalSetting(c.ToolTimeoutSec, defaultToolTimeoutSec, goalToolTimeoutSec, c.profileSources.toolTimeoutSec)
	return goal
}

func goalSetting(value, ordinaryDefault, goalFallback int, origin settingOrigin) int {
	if origin == settingOriginCLI || origin == settingOriginEnvironment {
		return value
	}
	if origin == settingOriginSaved && value != ordinaryDefault {
		return value
	}
	if origin == settingOriginBuiltIn && value != ordinaryDefault {
		return value
	}
	return goalFallback
}

// resolvePositiveSetting applies the shared precedence rules for bounded
// positive-integer settings. Environment and saved-file values are parsed
// here so explicit invalid values are rejected rather than silently replaced.
func resolvePositiveSetting(key string, flagValue int, flagSet bool, fileCfg map[string]string, ordinary int) (int, settingOrigin, error) {
	return resolvePositiveSettingWithEmptyPolicy(key, flagValue, flagSet, fileCfg, ordinary, false)
}

func resolveRequiredPositiveSetting(key string, flagValue int, flagSet bool, fileCfg map[string]string, ordinary int) (int, settingOrigin, error) {
	return resolvePositiveSettingWithEmptyPolicy(key, flagValue, flagSet, fileCfg, ordinary, true)
}

func resolvePositiveSettingWithEmptyPolicy(key string, flagValue int, flagSet bool, fileCfg map[string]string, ordinary int, rejectEmpty bool) (int, settingOrigin, error) {
	if flagSet {
		return flagValue, settingOriginCLI, nil
	}
	if raw, present := os.LookupEnv(key); present {
		if rejectEmpty || strings.TrimSpace(raw) != "" {
			value, err := parsePositiveInt(raw, key)
			return value, settingOriginEnvironment, err
		}
	}
	if raw, present := fileCfg[key]; present {
		if rejectEmpty || strings.TrimSpace(raw) != "" {
			value, err := parsePositiveInt(raw, key)
			if err != nil {
				return 0, settingOriginSaved, err
			}
			return value, settingOriginSaved, nil
		}
	}
	return ordinary, settingOriginBuiltIn, nil
}

const maxAsyncDurationSeconds int64 = (1<<63 - 1) / int64(time.Second)

// positiveSecondsDuration converts a positive setting in seconds without allowing
// time.Duration overflow to silently turn an explicit value into an unset value.
func positiveSecondsDuration(seconds int, setting string) (time.Duration, error) {
	if int64(seconds) > maxAsyncDurationSeconds {
		return 0, fmt.Errorf("%s exceeds the maximum representable duration of %d seconds", setting, maxAsyncDurationSeconds)
	}
	return time.Duration(seconds) * time.Second, nil
}

func parsePositiveInt(raw, flagName string) (int, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, fmt.Errorf("%s requires a non-empty value", flagName)
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("%s expects a positive integer, got %q", flagName, value)
	}
	return parsed, nil
}

func readBoolCfg(key string, fileCfg map[string]string, fallback bool) bool {
	value := readCfg(key, fileCfg, "")
	if value == "" {
		return fallback
	}
	switch strings.ToLower(value) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		return fallback
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func readEnv(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

// readCfg returns the first non-empty value from: env var → config file → fallback.
func readCfg(key string, fileCfg map[string]string, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	if value := strings.TrimSpace(fileCfg[key]); value != "" {
		return value
	}
	return fallback
}

func readSystemPrompt(fileCfg map[string]string) string {
	if value := strings.TrimSpace(os.Getenv("SYSTEM_PROMPT")); value != "" {
		return value
	}
	if value := strings.TrimSpace(os.Getenv("systemPrompt")); value != "" {
		return value
	}
	if value := strings.TrimSpace(fileCfg["SYSTEM_PROMPT"]); value != "" {
		return value
	}
	return defaultSystemPrompt
}

func readEndpoint(fileCfg map[string]string) (string, error) {
	value := readCfg("ENDPOINT", fileCfg, defaultEndpoint)
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid URL: %s", value)
	}
	return parsed.String(), nil
}

func readReasoningEffort(fileCfg map[string]string) (string, error) {
	value := readCfg("REASONING_EFFORT", fileCfg, defaultReasoning)
	if strings.EqualFold(value, "none") || strings.EqualFold(value, "nil") {
		return "", nil
	}
	return value, nil
}

// NormalizeIdleHookSource collapses the idle-hook configuration origin to the
// only values the rest of the system may observe. An empty source means the
// hook is unset or disabled; any unrecognized value becomes "unknown".
func NormalizeIdleHookSource(source string) string {
	switch source {
	case "cli", "env", "saved", "":
		return source
	default:
		return "unknown"
	}
}

func readIdleHookArgs(command string, fileCfg map[string]string) ([]string, error) {
	if strings.TrimSpace(command) == "" {
		return nil, nil
	}
	raw := readCfg("IDLE_HOOK_ARGS", fileCfg, "")
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if strings.EqualFold(strings.TrimSpace(raw), "null") {
		return nil, errors.New("IDLE_HOOK_ARGS must be a JSON string array")
	}
	var rawArgs []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &rawArgs); err != nil || rawArgs == nil {
		if err == nil {
			err = errors.New("value is not an array")
		}
		return nil, fmt.Errorf("IDLE_HOOK_ARGS must be a JSON string array: %w", err)
	}
	args := make([]string, len(rawArgs))
	for i, rawArg := range rawArgs {
		if strings.TrimSpace(string(rawArg)) == "null" {
			return nil, fmt.Errorf("IDLE_HOOK_ARGS must be a JSON string array: element %d is null", i)
		}
		if err := json.Unmarshal(rawArg, &args[i]); err != nil {
			return nil, fmt.Errorf("IDLE_HOOK_ARGS must be a JSON string array: element %d: %w", i, err)
		}
	}
	return args, nil
}

// configFilePath returns the path to the user-level config file.
// If the env var CAPELIN_CONFIG_FILE is set, it is used as-is (useful for tests
// and users who want a non-default location).
func configFilePath() string {
	if override := strings.TrimSpace(os.Getenv("CAPELIN_CONFIG_FILE")); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "capelin-go", "config.ini")
}

const defaultConfigFileContent = `# capelin-go configuration
# Edit this file to set persistent defaults.
# Priority: CLI flags > environment variables > this file > built-in defaults.
# The values below are ordinary baselines. An accepted /goal in a --yolo
# session resolves a separate in-memory goal-run profile; --yolo alone does
# not select that profile, and ordinary limits return after the goal stops.

ENDPOINT = https://opencode.ai/inference/openai/v1/chat/completions
MODEL = deepseek-v4.1-flash-free
TOKEN = public
REASONING_EFFORT = high
SYSTEM_PROMPT =
MAX_ITERATIONS = 40
MAX_GOAL_ITERATIONS = 20
MODEL_REQUEST_TIMEOUT_SECONDS = 300
# Process-wide async job execution deadline and result retention in positive seconds.
# CLI: --async-timeout-seconds / --async-result-ttl-seconds; env vars use these key names.
ASYNC_TIMEOUT_SECONDS = 900
ASYNC_RESULT_TTL_SECONDS = 3600

# Subagent orchestration limits (env vars: SUBAGENT_MAX_DEPTH, SUBAGENT_MAX_CHILDREN,
# SUBAGENT_MAX_PARALLEL, SUBAGENT_TIMEOUT_SECONDS, SUBAGENT_MAX_RESULT_CHARS,
# SUBAGENT_MAX_AGGREGATE_CHARS, SUBAGENT_MAX_ITERATIONS; also settable via CLI flags)
SUBAGENT_MAX_DEPTH = 1
SUBAGENT_MAX_CHILDREN = 8
SUBAGENT_MAX_PARALLEL = 4
SUBAGENT_TIMEOUT_SECONDS = 600
SUBAGENT_MAX_RESULT_CHARS = 8000
SUBAGENT_MAX_AGGREGATE_CHARS = 12000
SUBAGENT_MAX_ITERATIONS = 20

# Subagent Model and Reasoning effort (leave blank to inherit root MODEL and REASONING_EFFORT;
# set Reasoning effort to none or nil to omit it from requests)
# env vars: SUBAGENT_MODEL, SUBAGENT_REASONING_EFFORT; also settable via CLI flags
SUBAGENT_MODEL =
SUBAGENT_REASONING_EFFORT =

# Tool execution limits (env vars: TOOL_MAX_PARALLEL, TOOL_TIMEOUT_SECONDS,
# TOOL_OUTPUT_MAX_BYTES, TOOL_RETRY_ON_TIMEOUT; also settable via CLI flags).
# Empty = default (8) for tool parallelism and 16000 for result bytes.
TOOL_MAX_PARALLEL = 8
TOOL_TIMEOUT_SECONDS = 60
TOOL_OUTPUT_MAX_BYTES = 16000
TOOL_RETRY_ON_TIMEOUT = true

# Local idle hook. Detached mode launches the program and does not wait for it;
# wait mode preserves bounded completion semantics. IDLE_HOOK_ARGS is a JSON
# string array and is executed without a shell.
IDLE_HOOK_COMMAND =
IDLE_HOOK_ARGS = []
IDLE_HOOK_MODE = detached

# Context window budget (env: CONTEXT_WINDOW; also settable via --context-window)
# Optional character budget for proactive compaction. When set, the conversation
# is compacted before the provider call if estimated size exceeds 75% of the
# budget. When unset (0), recovery is reactive-only (compact after overflow).
# CONTEXT_WINDOW =
SERVER_ALLOWED_ORIGINS =
SERVER_ALLOW_PRIVATE_TARGETS = false

# Web search fallback. DuckDuckGo remains primary; select the hosted MCP
# fallback with SEARCH_PROVIDER=parallel|exa. Hosted access is best-effort.
SEARCH_PROVIDER = parallel
PARALLEL_API_KEY =
EXA_API_KEY =
`

// ensureConfigFile creates the config file with defaults if it does not exist,
// appends any keys missing from an existing file, then reads and returns its
// key=value pairs.
func ensureConfigFile() (map[string]string, error) {
	return ensureConfigFileForMode(false)
}

func ensureConfigFileForMode(serverMode bool) (map[string]string, error) {
	path := configFilePath()
	if path == "" {
		return map[string]string{}, nil
	}

	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return map[string]string{}, fmt.Errorf("creating config dir: %w", err)
		}
		if err := os.WriteFile(path, []byte(defaultConfigFileContent), 0o644); err != nil {
			return map[string]string{}, fmt.Errorf("writing default config: %w", err)
		}
	} else if err != nil {
		return map[string]string{}, fmt.Errorf("checking config file: %w", err)
	} else {
		if !info.Mode().IsRegular() {
			return map[string]string{}, fmt.Errorf("config path is not a regular file: %s", path)
		}
		existing, err := readConfigFile(path)
		if err != nil {
			return map[string]string{}, err
		}
		// File exists: append any keys present in the default template but absent in the file.
		if err := upsertConfigFileKeys(path); err != nil {
			// Non-fatal: warn but continue with whatever is in the file.
			fmt.Fprintf(os.Stderr, "[capelin-go] warning: updating config file: %v\n", err)
		}
		if !serverMode && strings.TrimSpace(existing["ENDPOINT"]) == "" {
			migrated, err := readConfigFile(path)
			if err != nil {
				return map[string]string{}, err
			}
			if strings.TrimSpace(migrated["ENDPOINT"]) == "" {
				return map[string]string{}, fmt.Errorf("config file %s is missing ENDPOINT", path)
			}
		}
	}

	return readConfigFile(path)
}

func hasServerPortFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--server-port" || arg == "--server" || strings.HasPrefix(arg, "--server-port=") || strings.HasPrefix(arg, "--server=") {
			return true
		}
	}
	return false
}

// upsertConfigFileKeys appends any keys defined in defaultConfigFileContent that are
// missing from the existing file at path. User-set values are never touched.
func upsertConfigFileKeys(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading config file: %w", err)
	}
	existing := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.IndexByte(line, '='); idx >= 0 {
			if key := strings.TrimSpace(line[:idx]); key != "" {
				existing[key] = true
			}
		}
	}

	// Collect keys+defaults from defaultConfigFileContent that are absent in the file.
	var additions strings.Builder
	for _, line := range strings.Split(defaultConfigFileContent, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		idx := strings.IndexByte(trimmed, '=')
		if idx < 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:idx])
		if key != "" && !existing[key] {
			if additions.Len() == 0 {
				additions.WriteString("\n# Keys added by capelin-go upgrade.\n")
			}
			additions.WriteString(line + "\n")
		}
	}
	if additions.Len() == 0 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("opening config file for update: %w", err)
	}
	defer f.Close()
	_, err = f.WriteString(additions.String())
	return err
}

// readConfigFile parses a simple KEY = VALUE file, ignoring blank lines and # comments.
func readConfigFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return map[string]string{}, fmt.Errorf("reading config file: %w", err)
	}
	result := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx < 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		value := strings.TrimSpace(line[idx+1:])
		if key != "" {
			result[key] = value
		}
	}
	return result, nil
}
