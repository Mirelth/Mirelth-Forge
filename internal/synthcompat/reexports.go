// Package synthcompat re-exports the lightweight Mirelth-Synth v9 public API
// used by Mirelth-Forge and provides pure-Go local implementations for the small
// set of v8 helpers not exported by Synth v9's slim packages.
package synthcompat

import (
	v9pkg "github.com/Mirelth/Mirelth-Synth/v9/synth/pkg"
	v9core "github.com/Mirelth/Mirelth-Synth/v9/synth/pkg/core"
	v9llm "github.com/Mirelth/Mirelth-Synth/v9/synth/pkg/llm"
	v9wasm "github.com/Mirelth/Mirelth-Synth/v9/synth/pkg/wasm"
)

// Version reports the migrated Mirelth-Synth version.
const Version = v9pkg.Version

// Agent, message, and streaming types from Synth v9.
type (
	AgentOption     = v9pkg.AgentOption
	CapabilityAgent = v9pkg.CapabilityAgent
	Message         = v9pkg.Message
	StreamEvent     = v9pkg.StreamEvent
	ToolCall        = v9pkg.ToolCall
)

const (
	RoleUser              = v9pkg.RoleUser
	StreamEventToken      = v9pkg.StreamEventToken
	StreamEventThought    = v9pkg.StreamEventThought
	StreamEventToolCall   = v9pkg.StreamEventToolCall
	StreamEventToolResult = v9pkg.StreamEventToolResult
	StreamEventComplete   = v9pkg.StreamEventComplete
	StreamEventError      = v9pkg.StreamEventError
)

var (
	NewAgent        = v9pkg.NewAgent
	UserMessage     = v9pkg.UserMessage
	WithMaxTurns    = v9pkg.WithMaxTurns
	WithMemory      = v9pkg.WithMemory
	WithSessionID   = v9pkg.WithSessionID
	WithTemperature = v9pkg.WithTemperature
	WithToolkit     = v9pkg.WithToolkit
)

// Memory types and SQLite/in-memory store constructors from Synth v9.
type (
	Memory        = v9pkg.Memory
	MemoryStore   = v9pkg.MemoryStore
	Episode       = v9pkg.Episode
	ListOptions   = v9pkg.ListOptions
	SearchOptions = v9pkg.SearchOptions
	SQLiteStore   = v9pkg.SQLiteStore
)

var (
	NewSQLiteStore = v9pkg.NewSQLiteStore
	WithInMemory   = v9pkg.WithInMemory
)

// Tool registry and executor types from Synth v9.
type (
	Tool             = v9pkg.Tool
	ToolExecutor     = v9pkg.ToolExecutor
	ToolFunctionCall = v9pkg.ToolFunctionCall
	ToolRegistry     = v9pkg.ToolRegistry
	ToolResult       = v9pkg.ToolResult
)

var (
	NewToolErrorResult = v9pkg.NewToolErrorResult
	NewToolExecutor    = v9pkg.NewToolExecutor
	NewToolRegistry    = v9pkg.NewToolRegistry
	NewToolResult      = v9pkg.NewToolResult
)

// Sentinel errors from Synth v9 (exact package identity for errors.Is).
var (
	ErrCircuitOpen      = v9pkg.ErrCircuitOpen
	ErrFallbackFailed   = v9pkg.ErrFallbackFailed
	ErrRetriesExhausted = v9pkg.ErrRetriesExhausted
)

// LLM provider types, structs, and constructors from Synth v9.
type (
	APIError             = v9pkg.APIError
	ChatMessage          = v9pkg.ChatMessage
	ChatMessageExt       = v9llm.ChatMessageExt
	Chunk                = v9pkg.Chunk
	CompletionRequest    = v9pkg.CompletionRequest
	CompletionRequestExt = v9llm.CompletionRequestExt
	CompletionResponse   = v9pkg.CompletionResponse
	Config               = v9pkg.Config
	DemoProvider         = v9pkg.DemoProvider
	FunctionCall         = v9pkg.FunctionCall
	FunctionDefinition   = v9pkg.FunctionDefinition
	ModelInfo            = v9pkg.ModelInfo
	MultimodalContent    = v9llm.MultimodalContent
	Provider             = v9pkg.Provider
	ResilientProvider    = v9llm.ResilientProvider
	ToolCallRequest      = v9pkg.ToolCallRequest
	ToolCallResponse     = v9pkg.ToolCallResponse
	ToolDefinition       = v9pkg.ToolDefinition
	Usage                = v9pkg.Usage
)

var (
	DefaultResilientConfig   = v9llm.DefaultResilientConfig
	NewCohereProvider        = v9llm.NewCohereProvider
	NewDeepSeekProvider      = v9pkg.NewDeepSeekProvider
	NewDemoProvider          = v9pkg.NewDemoProvider
	NewGeminiProvider        = v9pkg.NewGeminiProvider
	NewGLMProvider           = v9pkg.NewGLMProvider
	NewImageB64Content       = v9llm.NewImageB64Content
	NewMistralProvider       = v9llm.NewMistralProvider
	NewOllamaProvider        = v9pkg.NewOllamaProvider
	NewOpenAIProvider        = v9pkg.NewOpenAIProvider
	NewQwenProvider          = v9pkg.NewQwenProvider
	NewResilientProvider     = v9llm.NewResilientProvider
	NewTextContent           = v9llm.NewTextContent
	NewUserMultimodalMessage = v9llm.NewUserMultimodalMessage
)

// AG-UI SSE types and handler constructor from Synth v9 core.
type (
	AGUIEvent   = v9core.AGUIEvent
	AGUIRequest = v9core.AGUIRequest
)

const (
	AGUIEventRunStarted         = v9core.AGUIEventRunStarted
	AGUIEventRunFinished        = v9core.AGUIEventRunFinished
	AGUIEventRunError           = v9core.AGUIEventRunError
	AGUIEventTextMessageStart   = v9core.AGUIEventTextMessageStart
	AGUIEventTextMessageContent = v9core.AGUIEventTextMessageContent
	AGUIEventTextMessageEnd     = v9core.AGUIEventTextMessageEnd
	AGUIEventToolCallStart      = v9core.AGUIEventToolCallStart
	AGUIEventToolCallArgs       = v9core.AGUIEventToolCallArgs
	AGUIEventToolCallEnd        = v9core.AGUIEventToolCallEnd
	AGUIEventToolCallResult     = v9core.AGUIEventToolCallResult
)

var NewAGUIHandler = v9core.NewAGUIHandler

// WASM sandbox and Ed25519 signature helpers from Synth v9 wasm.
type (
	WASMSandbox      = v9wasm.Sandbox
	WASMToolAdapter  = v9wasm.WASMToolAdapter
	WASMToolMetadata = v9wasm.ToolMetadata
)

var (
	DefaultWASMSandboxConfig = v9wasm.DefaultSandboxConfig
	NewWASMSandbox           = v9wasm.NewSandbox
	NewWASMToolAdapter       = v9wasm.NewWASMToolAdapter
	WASMGenerateKeyPair      = v9wasm.GenerateKeyPair
	WASMKeyFingerprint       = v9wasm.KeyFingerprint
	WASMSignWASM             = v9wasm.SignWASM
	WASMVerifySignature      = v9wasm.VerifySignature
)
