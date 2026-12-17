package pyruntime

import "errors"

// Error codes of a failed run, stable for traces and error branches. They
// are the same codes the sidecar client uses.
const (
	CodeUnavailable = "python_unavailable"
	CodeTimeout     = "python_timeout"
	CodeError       = "python_error"
)

// Error is a failed Python run.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string     { return e.Message }
func (e *Error) ErrorCode() string { return e.Code }

// Errors of the management calls.
var (
	ErrNotReady      = errors.New("Python is not installed yet") //nolint:staticcheck // Python is a proper noun
	ErrAlreadyReady  = errors.New("Python is already installed") //nolint:staticcheck // Python is a proper noun
	ErrInstalling    = errors.New("Python is being installed")   //nolint:staticcheck // Python is a proper noun
	ErrDisabled      = errors.New("the built-in Python is off: the Python step runs on a sidecar")
	ErrUnsupported   = errors.New("there is no Python build for this operating system and processor")
	ErrNotFound      = errors.New("no such package")
	ErrTooManyJobs   = errors.New("too many package jobs are waiting")
	ErrRunsInProcess = errors.New("Python runs are in progress, try again in a moment") //nolint:staticcheck // Python is a proper noun
)
