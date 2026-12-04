package intent

type InputError struct {
	File string
	Path string
	Err  error
}

func (err *InputError) Error() string {
	if err.File == "" {
		return err.Err.Error()
	}
	return err.File + ": " + err.Err.Error()
}

func (err *InputError) Unwrap() error {
	return err.Err
}
