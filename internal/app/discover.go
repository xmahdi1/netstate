package app

type DiscoverRequest struct {
	Manifest   string
	Target     string
	Enrollment string
	StateDir   string
	KeyFile    string
}
