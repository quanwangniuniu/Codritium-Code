package llm

import (
	"context"
	"log"
	"sync"

	"github.com/google/uuid"
)

// AgentFactory builds a fresh Agent given a session id and challenge slug.
// Returned Agent must be ready to receive RunTurn calls — its Workspace,
// system prompt, deny rules, and stream client should already be set.
type AgentFactory func(ctx context.Context, sessionID uuid.UUID, challengeSlug string) (*Agent, error)

// AgentRegistry keeps one Agent per active session in process memory.
// Server restart drops everything (acceptable for v0.8; v1.0 will
// rehydrate from session_messages — decision_log D2 forward).
type AgentRegistry struct {
	mu      sync.Mutex
	agents  map[uuid.UUID]*Agent
	factory AgentFactory
}

func NewAgentRegistry(factory AgentFactory) *AgentRegistry {
	return &AgentRegistry{
		agents:  make(map[uuid.UUID]*Agent),
		factory: factory,
	}
}

// Get returns the cached Agent for sessionID without creating one. A
// session with no Agent has nothing the backend changed on its own.
func (r *AgentRegistry) Get(sessionID uuid.UUID) (*Agent, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.agents[sessionID]
	return a, ok
}

// SealForSubmit runs the submit-time sync check on the session's
// workspace and, when the files are in sync, seals it (see
// Workspace.SealIfInSync). A session with no Agent has no backend changes
// to lose and reports Sealed.
func (r *AgentRegistry) SealForSubmit(sessionID uuid.UUID, files, baseHashes map[string]string) SyncResult {
	a, ok := r.Get(sessionID)
	if !ok || a.Workspace == nil {
		return SyncResult{Sealed: true}
	}
	return a.Workspace.SealIfInSync(files, baseHashes)
}

// Unseal reopens the session's workspace after a failed submission.
func (r *AgentRegistry) Unseal(sessionID uuid.UUID) {
	if a, ok := r.Get(sessionID); ok && a.Workspace != nil {
		a.Workspace.Unseal()
	}
}

// GetOrCreate returns the existing Agent for sessionID, or constructs a
// fresh one via the factory and caches it.
func (r *AgentRegistry) GetOrCreate(ctx context.Context, sessionID uuid.UUID, challengeSlug string) (*Agent, error) {
	r.mu.Lock()
	if a, ok := r.agents[sessionID]; ok {
		r.mu.Unlock()
		return a, nil
	}
	r.mu.Unlock()

	a, err := r.factory(ctx, sessionID, challengeSlug)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// re-check in case another goroutine raced us
	if existing, ok := r.agents[sessionID]; ok {
		return existing, nil
	}
	r.agents[sessionID] = a
	return a, nil
}

// Drop forgets the Agent for sessionID (e.g. when the session is
// submitted), cancels any turn it is still running, and removes its reply
// text and scratch directory. Safe to call when no Agent is cached.
func (r *AgentRegistry) Drop(sessionID uuid.UUID) {
	r.mu.Lock()
	a, ok := r.agents[sessionID]
	delete(r.agents, sessionID)
	r.mu.Unlock()
	if !ok {
		return
	}
	a.Close()
	if a.Text != nil {
		a.Text.Forget(sessionID)
	}
	if a.TmpFS == nil {
		return
	}
	if err := a.TmpFS.Cleanup(); err != nil {
		log.Printf("agent registry: cleanup tmpfs for %s: %v", sessionID, err)
	}
}
