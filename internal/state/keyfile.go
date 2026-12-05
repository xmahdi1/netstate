package state

import (
	"context"

	"github.com/xmahdi1/netstate/internal/intent"
)

// FileSnapshotKeys reads the raw key from an owner-only file when the store
// needs it. The path is not a credential and no key bytes enter CLI arguments.
func FileSnapshotKeys(path string) SnapshotKeyProvider {
	return func(ctx context.Context, _ intent.Name) ([32]byte, error) {
		if err := ctx.Err(); err != nil {
			return [32]byte{}, err
		}
		return readSnapshotKeyFile(path)
	}
}
