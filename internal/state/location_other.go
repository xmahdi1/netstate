//go:build !linux

package state

import "os"

func lockDirectory(string, bool) (*os.File, error) { return nil, ErrUnsupportedPlatform }

func lockWorkspaceWriter(*os.File) (*os.File, error) { return nil, ErrUnsupportedPlatform }

func checkDatabaseFiles(*os.File) (bool, error) { return false, ErrUnsupportedPlatform }

func publishDatabase(*os.File, string) error { return ErrUnsupportedPlatform }
