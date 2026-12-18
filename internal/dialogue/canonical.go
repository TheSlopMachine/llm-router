// Package dialogue tracks conversation sessions across stateless /v1 calls
// using canonical incremental message prefix hashes and a TTL cache.
package dialogue

import (
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

const (
	// hashSeed versions the prefix hash domain so future canonicalization
	// changes cannot collide with older stored entries.
	hashSeed = "llm-router/dialogue/1"

	// sessionNamespace seeds deterministic UUID v5 conversion for explicit
	// client session identifiers that are not already UUIDs.
	sessionNamespace = "b4c2d8a0-6e3f-4a1d-9c5b-7e2f8a1d3c4e"
)

// Hash identifies a conversation prefix.
type Hash [32]byte

// String returns the lowercase hex representation of the hash.
func (h Hash) String() string {
	return hex.EncodeToString(h[:])
}

func seedHash() Hash {
	return sha256.Sum256([]byte(hashSeed))
}

// Fingerprint computes the prefix hash up to the last assistant message
// (trimmedHash) and the full hash across all request messages (requestHash)
// in a single pass. hasAssistant reports whether any assistant message appeared.
func Fingerprint(messages []models.ChatMessage) (trimmedHash string, requestHash Hash, hasAssistant bool) {
	current := seedHash()
	for _, message := range messages {
		current = Extend(current, message)
		if message.Role == "assistant" {
			trimmedHash = current.String()
			hasAssistant = true
		}
	}
	return trimmedHash, current, hasAssistant
}

// Extend advances a prefix hash by one canonicalized message.
func Extend(previous Hash, message models.ChatMessage) Hash {
	canonical := canonicalizeMessage(message)
	encoded, err := json.Marshal(canonical)
	if err != nil {
		encoded = []byte(message.Role)
	}
	digest := sha256.New()
	digest.Write(previous[:])
	digest.Write([]byte{0})
	digest.Write(encoded)
	var next Hash
	copy(next[:], digest.Sum(nil))
	return next
}

// NewSessionID generates an RFC 4122 version 4 UUID string.
func NewSessionID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		sum := sha256.Sum256([]byte(hashSeed + ":fallback"))
		copy(raw[:], sum[:16])
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	return formatUUID(raw)
}

// NormalizeSessionID maps an explicit client session identifier to a
// canonical lowercase hyphenated UUID. Valid UUID inputs keep their value;
// arbitrary strings map deterministically through UUID v5.
func NormalizeSessionID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if parsed, ok := parseUUID(trimmed); ok {
		return formatUUID(parsed)
	}
	namespace, _ := parseUUID(sessionNamespace)
	payload := make([]byte, 0, len(namespace)+len(trimmed))
	payload = append(payload, namespace[:]...)
	payload = append(payload, trimmed...)
	sum := sha1.Sum(payload)
	sum[6] = (sum[6] & 0x0f) | 0x50
	sum[8] = (sum[8] & 0x3f) | 0x80
	var out [16]byte
	copy(out[:], sum[:16])
	return formatUUID(out)
}

func formatUUID(raw [16]byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

func parseUUID(text string) ([16]byte, bool) {
	var out [16]byte
	clean := strings.ReplaceAll(text, "-", "")
	if len(clean) != 32 {
		return out, false
	}
	decoded, err := hex.DecodeString(clean)
	if err != nil {
		return out, false
	}
	copy(out[:], decoded)
	return out, true
}

type canonicalMessage struct {
	Role       string          `json:"r"`
	Parts      []canonicalPart `json:"p,omitempty"`
	ToolCalls  []canonicalCall `json:"c,omitempty"`
	ToolCallID string          `json:"i,omitempty"`
	Name       string          `json:"n,omitempty"`
}

type canonicalPart struct {
	Kind  string `json:"k"`
	Value string `json:"v"`
	Extra string `json:"e,omitempty"`
}

type canonicalCall struct {
	ID        string `json:"i"`
	Name      string `json:"n"`
	Arguments string `json:"a"`
}

func canonicalizeMessage(message models.ChatMessage) canonicalMessage {
	role := message.Role
	if role == "developer" {
		role = "system"
	}
	result := canonicalMessage{Role: role}
	if role == "assistant" {
		// Clients trim surrounding whitespace and drop reasoning_content or
		// refusal on subsequent turns, so exclude those fields from the hash.
		text := message.Content
		if len(message.ContentParts) > 0 {
			text = joinTextParts(message.ContentParts)
		}
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			result.Parts = []canonicalPart{{Kind: "t", Value: trimmed}}
		}
		for _, toolCall := range message.ToolCalls {
			result.ToolCalls = append(result.ToolCalls, canonicalCall{
				ID:        toolCall.ID,
				Name:      toolCall.Function.Name,
				Arguments: canonicalArguments(toolCall.Function.Arguments),
			})
		}
		return result
	}
	if len(message.ContentParts) > 0 {
		for _, part := range message.ContentParts {
			result.Parts = append(result.Parts, canonicalizePart(part)...)
		}
	} else if message.Content != "" {
		result.Parts = []canonicalPart{{Kind: "t", Value: message.Content}}
	}
	if role == "tool" {
		result.ToolCallID = message.ToolCallID
		result.Name = message.Name
	}
	return result
}

func joinTextParts(parts []models.ChatMessageContentPart) string {
	var builder strings.Builder
	for _, part := range parts {
		if part.Type == "" || part.Type == "text" {
			builder.WriteString(part.Text)
		}
	}
	return builder.String()
}

func canonicalizePart(part models.ChatMessageContentPart) []canonicalPart {
	switch part.Type {
	case "", "text":
		if part.Text == "" {
			return nil
		}
		return []canonicalPart{{Kind: "t", Value: part.Text}}
	case "image_url":
		if part.ImageURL == nil {
			return []canonicalPart{{Kind: "img", Value: ""}}
		}
		return []canonicalPart{{Kind: "img", Value: digestString(part.ImageURL.URL), Extra: part.ImageURL.Detail}}
	case "input_audio":
		if part.InputAudio == nil {
			return []canonicalPart{{Kind: "aud", Value: ""}}
		}
		return []canonicalPart{{Kind: "aud", Value: digestString(part.InputAudio.Data), Extra: part.InputAudio.Format}}
	case "file":
		if part.File == nil {
			return []canonicalPart{{Kind: "file", Value: ""}}
		}
		return []canonicalPart{{Kind: "file", Value: digestString(part.File.FileData), Extra: part.File.Filename}}
	case "tool_use":
		return []canonicalPart{{Kind: "tu", Value: part.Name, Extra: part.ID + ":" + canonicalArguments(string(part.Input))}}
	case "tool_result":
		var nested []canonicalPart
		nested = append(nested, canonicalPart{Kind: "tr", Value: part.ToolUseID, Extra: part.ContentText})
		for _, child := range part.Content {
			nested = append(nested, canonicalizePart(child)...)
		}
		return nested
	default:
		if part.Text != "" {
			return []canonicalPart{{Kind: part.Type, Value: part.Text}}
		}
		return []canonicalPart{{Kind: part.Type, Value: ""}}
	}
}

func digestString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// canonicalArguments normalizes JSON object key ordering and whitespace so
// protocols that decode and re-encode tool call arguments hash identically.
func canonicalArguments(arguments string) string {
	trimmed := strings.TrimSpace(arguments)
	if trimmed == "" {
		return ""
	}
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil || decoder.More() {
		return arguments
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return arguments
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}
