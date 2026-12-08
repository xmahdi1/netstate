package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func lockDirectory(path string, create bool) (*os.File, error) {
	if create {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return nil, ErrUnsafeLocation
	}
	if err != nil {
		return nil, err
	}
	directory := os.NewFile(uintptr(fd), path)
	if err := checkAndLockDirectory(fd); err != nil {
		directory.Close()
		return nil, err
	}
	return directory, nil
}

func checkAndLockDirectory(fd int) error {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if stat.Mode&0777 != 0700 || stat.Uid != uint32(os.Geteuid()) {
		return ErrUnsafeLocation
	}
	err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return ErrBusy
	}
	return err
}

func lockWorkspaceWriter(directory *os.File) (*os.File, error) {
	const name = ".writer.lock"
	fd, err := unix.Openat(int(directory.Fd()), name,
		unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0600)
	if errors.Is(err, unix.ELOOP) {
		return nil, ErrUnsafeLocation
	}
	if err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&07777 != 0600 ||
		stat.Nlink != 1 || stat.Uid != uint32(os.Geteuid()) {
		unix.Close(fd)
		return nil, ErrUnsafeLocation
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(directory.Name(), name)), nil
}

// Inspect paths before SQLite can follow a link or open a special file.
func checkDatabaseFiles(directory *os.File) (bool, error) {
	databaseExists := false
	for _, name := range []string{databaseName, databaseName + "-journal", databaseName + "-wal", databaseName + "-shm"} {
		var stat unix.Stat_t
		err := unix.Fstatat(int(directory.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return false, err
		}
		if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&07777 != 0600 ||
			stat.Nlink != 1 || stat.Uid != uint32(os.Geteuid()) {
			return false, fmt.Errorf("%s: %w", name, ErrUnsafeLocation)
		}
		if name == databaseName {
			if stat.Size == 0 {
				return false, ErrCorrupt
			}
			databaseExists = true
		} else if !databaseExists {
			return false, ErrCorrupt
		}
	}
	return databaseExists, nil
}

func publishDatabase(directory *os.File, source string) error {
	fd := int(directory.Fd())
	if err := unix.Renameat2(fd, filepath.Base(source), fd, databaseName, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	return directory.Sync()
}
