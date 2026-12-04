// Package taskid provides a per-request task identifier (UUID v4) that is
// threaded through a context.Context for log correlation and response tracing.
package taskid

import (
	"context"
	"crypto/rand"
	"fmt"
)

type ctxKey struct{}

// New returns a new random RFC 4122 UUID v4 string in the canonical
// 8-4-4-4-12 form, e.g. "0bf9909d-0f1d-49f1-875c-b9745ca12589".
func New() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand.Read never fails on supported platforms.  If it ever
		// does, return a syntactically valid (but constant) value rather than
		// an empty or malformed identifier.
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// WithValue returns a copy of ctx carrying id as the task identifier.
func WithValue(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext returns the task identifier stored in ctx, or "" when none is
// present.
func FromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}
