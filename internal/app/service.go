// Package app contains the services called by NetState entry points.
package app

import "context"

// Service implements application operations independently of CLI output.
type Service struct {
	version string
}

func New(version string) Service {
	return Service{version: version}
}

func (s Service) Version(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.version, nil
}
