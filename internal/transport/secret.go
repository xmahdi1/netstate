package transport

import (
	"context"
	"fmt"
	"io"

	"github.com/xmahdi1/netstate/internal/intent"
)

// SecretResolver looks up an enrolled credential reference. Implementations
// must honor context cancellation and avoid logging references or values.
type SecretResolver interface {
	Resolve(context.Context, intent.CredentialRef) (Secret, error)
}

const redacted = "[redacted]"

// Secret holds an in-memory credential supplied by a resolver.
type Secret struct {
	value string
}

func NewSecret(value string) Secret {
	return Secret{value: value}
}

func (Secret) Format(out fmt.State, _ rune) {
	_, _ = io.WriteString(out, redacted)
}

func (Secret) MarshalJSON() ([]byte, error) {
	return []byte(`"[redacted]"`), nil
}
