//go:build !linux

package state

func readSnapshotKeyFile(string) ([32]byte, error) {
	return [32]byte{}, ErrUnsupportedPlatform
}
