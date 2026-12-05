//go:build !linux

package app

import (
	"context"

	"github.com/xmahdi1/netstate/internal/state"
)

func (s Service) Discover(context.Context, DiscoverRequest) (SnapshotView, error) {
	return SnapshotView{}, state.ErrUnsupportedPlatform
}
