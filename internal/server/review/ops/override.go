package ops

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// OverrideArgs carries the server-controlled values that get baked into the op
// JSON before it's written.
type OverrideArgs struct {
	AuthorULID string
	Now        time.Time
	// Agent is set when the op is written with an agent's token
	// (devices.Device.Agent): its client_kind is "agent" whatever the
	// client sent. Otherwise the client's client_kind stands, "human"
	// when it sent none, so a person can mark an op as an agent's but an
	// agent can never mark one as a person's.
	Agent bool
}

// ApplyServerOverrides parses raw op JSON, applies the server's
// author/created_at overrides (and client_kind "agent" for an agent's
// token, OverrideArgs.Agent), validates or generates op_id, normalizes
// tool_name, validates the resulting envelope, refuses text review data
// cannot store (CheckOpText), and returns the re-marshaled JSON plus the
// parsed envelope.
func ApplyServerOverrides(raw []byte, args OverrideArgs) ([]byte, Envelope, error) {
	if !ulid.Valid(args.AuthorULID) {
		return nil, Envelope{}, fmt.Errorf("invalid author ulid %q", args.AuthorULID)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, Envelope{}, fmt.Errorf("parse op json: %w", err)
	}

	var op string
	if err := json.Unmarshal(m["op"], &op); err != nil || op == "" {
		return nil, Envelope{}, fmt.Errorf("missing or invalid op kind")
	}

	var opID string
	if r, ok := m["op_id"]; ok && len(r) > 0 && string(r) != "null" {
		if err := json.Unmarshal(r, &opID); err != nil {
			return nil, Envelope{}, fmt.Errorf("invalid op_id encoding: %w", err)
		}
		if !ulid.Valid(opID) {
			return nil, Envelope{}, fmt.Errorf("invalid op_id %q", opID)
		}
	} else {
		gen, err := ulid.New()
		if err != nil {
			return nil, Envelope{}, fmt.Errorf("generate op_id: %w", err)
		}
		opID = gen
	}

	var clientKind string
	if r, ok := m["client_kind"]; ok {
		json.Unmarshal(r, &clientKind)
	}
	switch {
	case args.Agent:
		clientKind = "agent"
	case clientKind == "":
		clientKind = "human"
	}

	var toolName string
	if r, ok := m["tool_name"]; ok {
		json.Unmarshal(r, &toolName)
	}
	toolName = NormalizeToolName(toolName)

	createdAt := args.Now.UTC().Format(time.RFC3339)
	env := Envelope{
		Op:         op,
		OpID:       opID,
		Author:     args.AuthorULID,
		CreatedAt:  createdAt,
		ClientKind: clientKind,
		ToolName:   toolName,
	}
	if err := env.Validate(); err != nil {
		return nil, Envelope{}, fmt.Errorf("envelope: %w", err)
	}

	set := func(key string, v any) {
		b, _ := json.Marshal(v)
		m[key] = b
	}
	set("op", op)
	set("op_id", opID)
	set("author", args.AuthorULID)
	set("created_at", createdAt)
	set("client_kind", clientKind)
	set("tool_name", toolName)

	// Marshal with sorted keys so identical inputs produce byte-identical
	// blobs (Go's default map marshaling has nondeterministic key order).
	// Stable bytes mean stable blob SHAs, which keeps reflog diffs and any
	// content-addressed dedup story sane.
	out, err := marshalSortedMap(m)
	if err != nil {
		return nil, Envelope{}, fmt.Errorf("marshal op: %w", err)
	}
	if err := CheckOpText(out); err != nil {
		return nil, Envelope{}, err
	}
	return out, env, nil
}

func marshalSortedMap(m map[string]json.RawMessage) ([]byte, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(m[k])
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
