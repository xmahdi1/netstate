package state

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

func readSnapshotKeyFile(path string) ([32]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return [32]byte{}, ErrSnapshotKey
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG ||
		stat.Mode&0077 != 0 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || stat.Size != 32 {
		return [32]byte{}, ErrSnapshotKey
	}
	var key [32]byte
	if _, err := io.ReadFull(file, key[:]); err != nil {
		clear(key[:])
		return [32]byte{}, ErrSnapshotKey
	}
	return key, nil
}
