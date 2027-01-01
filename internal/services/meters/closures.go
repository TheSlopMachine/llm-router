package meters

import (
	"cmp"
	"slices"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// A credential leaves routing for two reasons: a meter that covers it is
// exhausted, or a block closes it. Blocks hold what no meter describes, such
// as a rejected key or a short rate limit. They never reach the history.

// The pause of a closure whose end nobody knows doubles with every refusal
// in a row, between these bounds. A served request starts it over.
const (
	firstPause   = time.Minute
	longestPause = 6 * time.Hour
)

// pause returns how long the given refusal in a row closes a scope.
func pause(refusals int) time.Duration {
	length := firstPause
	for range refusals - 1 {
		length *= 2
		if length >= longestPause {
			return longestPause
		}
	}
	return length
}

// blockState is one block. It outlives its end for a while, to remember the
// refusals in a row.
type blockState struct {
	reason   string
	code     string
	until    time.Time
	refusals int
}

// forgotten reports whether a block no longer matters.
func (block blockState) forgotten(now time.Time) bool {
	if block.until.After(now) {
		return false
	}
	return block.refusals == 0 || !block.until.Add(longestPause).After(now)
}

func blockCovers(scope luaplugin.BlockScope, credentialID, model, group string) bool {
	return scope.CredentialID == credentialID &&
		(scope.Model == "" || scope.Model == model) && (scope.Group == "" || scope.Group == group)
}

// Block closes a credential, or one model or meter group of it, and returns
// when it opens again. Without a duration the pause grows with every refusal
// in a row. Requests that ran in parallel are one refusal, and a block never
// shortens a longer one.
func (s *Service) Block(scope luaplugin.BlockScope, reason, code string, duration time.Duration) time.Time {
	now := s.now().UTC()
	s.mutex.Lock()
	defer s.mutex.Unlock()
	block := s.blocks[scope.ProviderID][scope]
	closed := block.until.After(now)
	if duration <= 0 {
		if closed {
			return block.until
		}
		block.refusals++
		duration = pause(block.refusals)
	}
	until := now.Add(duration)
	if closed && !until.After(block.until) {
		return block.until
	}
	block.reason, block.code, block.until = reason, code, until
	s.setBlock(scope, block)
	s.changes.note(scope.ProviderID, luaplugin.TopicCredentials)
	return until
}

// setBlock stores a block in memory. The caller holds the mutex.
func (s *Service) setBlock(scope luaplugin.BlockScope, block blockState) {
	if s.blocks[scope.ProviderID] == nil {
		s.blocks[scope.ProviderID] = map[luaplugin.BlockScope]blockState{}
	}
	s.blocks[scope.ProviderID][scope] = block
	s.blocksChanged = true
}

// dropBlocks removes the blocks that match. The caller holds the mutex.
func (s *Service) dropBlocks(matches func(scope luaplugin.BlockScope, block blockState) bool) {
	now := s.now()
	for providerID, blocks := range s.blocks {
		for scope, block := range blocks {
			if matches(scope, block) {
				delete(blocks, scope)
				s.blocksChanged = true
				if block.until.After(now) {
					s.changes.note(providerID, luaplugin.TopicCredentials)
				}
			}
		}
		if len(blocks) == 0 {
			delete(s.blocks, providerID)
		}
	}
}

// Unblock ends every block of a credential.
func (s *Service) Unblock(providerID, credentialID string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.dropBlocks(func(scope luaplugin.BlockScope, _ blockState) bool {
		return scope.ProviderID == providerID && scope.CredentialID == credentialID
	})
}

// UnblockModel ends the block of one model on a credential.
func (s *Service) UnblockModel(providerID, credentialID, model string) {
	if model == "" {
		return
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.dropBlocks(func(scope luaplugin.BlockScope, _ blockState) bool {
		return scope.ProviderID == providerID && scope.CredentialID == credentialID && scope.Model == model
	})
}

// Blocks lists the active blocks of a credential, the whole key first.
func (s *Service) Blocks(providerID, credentialID string) []luaplugin.Block {
	now := s.now()
	output := []luaplugin.Block{}
	s.mutex.RLock()
	for scope, block := range s.blocks[providerID] {
		if scope.CredentialID == credentialID && block.until.After(now) {
			output = append(output, luaplugin.Block{Model: scope.Model, Group: scope.Group, Reason: block.reason, Code: block.code, Until: block.until})
		}
	}
	s.mutex.RUnlock()
	slices.SortFunc(output, func(first, second luaplugin.Block) int {
		return cmp.Or(cmp.Compare(first.Model, second.Model), cmp.Compare(first.Group, second.Group))
	})
	return output
}

// Closed reports what keeps a credential from serving a model, or nil. Of
// several closures it returns the one that ends last. Without a model it
// answers for the whole key.
func (s *Service) Closed(providerID, credentialID, model, group string) *luaplugin.Closure {
	now := s.now()
	var closure *luaplugin.Closure
	note := func(meter, reason, code string, until time.Time) {
		if until.After(now) && (closure == nil || until.After(closure.Until)) {
			closure = &luaplugin.Closure{Meter: meter, Reason: reason, Code: code, Until: until}
		}
	}
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	for _, entry := range s.exhausted[providerID] {
		if covers(entry.scope, entry.key, credentialID, model, group) {
			note(entry.key.Meter, entry.title, "", entry.until)
		}
	}
	for scope, block := range s.blocks[providerID] {
		if blockCovers(scope, credentialID, model, group) {
			note("", block.reason, block.code, block.until)
		}
	}
	return closure
}

// served starts the growing pauses over that cover a request that worked.
// Closures that still run keep their end. The caller holds the mutex.
func (s *Service) served(request Request) {
	now := s.now()
	for scope, block := range s.blocks[request.ProviderID] {
		if block.refusals == 0 || !blockCovers(scope, request.CredentialID, request.Model, request.Group) {
			continue
		}
		block.refusals = 0
		s.blocksChanged = true
		if block.forgotten(now) {
			delete(s.blocks[request.ProviderID], scope)
		} else {
			s.blocks[request.ProviderID][scope] = block
		}
	}
	for scope, state := range s.states {
		if scope.ProviderID == request.ProviderID && state.row.Refusals > 0 &&
			covers(state.row.Scope, scope, request.CredentialID, request.Model, request.Group) {
			state.row.Refusals, state.changed = 0, true
		}
	}
}

// closeMeter takes an exhausted scope out of routing until its reset. When
// nobody knows the end, the pause grows. That includes an upstream that
// refuses although it may charge beyond the limit: a top-up can end it any
// time.
func closeMeter(row *record.MeterState, definition luaplugin.MeterDescriptor, now time.Time) {
	resets := row.ResetsAt != nil && row.ResetsAt.After(now)
	if resets && definition.Overage == nil {
		row.ExhaustedUntil = row.ResetsAt
		return
	}
	row.Refusals++
	until := now.Add(pause(row.Refusals))
	if resets && row.ResetsAt.Before(until) {
		until = *row.ResetsAt
	}
	row.ExhaustedUntil = &until
}
