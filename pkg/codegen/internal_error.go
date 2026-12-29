package codegen

import "runtime"

// InternalCompilerError identifies a failed code-generator invariant, rather
// than a user syntax error. No partial compilation is returned with this error.
type InternalCompilerError struct {
	Detail string
	Stack  []byte
}

func (e *InternalCompilerError) Error() string { return "internal compiler error: " + e.Detail }

// recoverCompilerFailure catches only our explicit invariant failures. Runtime
// panics and unrelated defects are not silently reclassified or swallowed.
func recoverCompilerFailure(result **GenerateResult, err *error) {
	if value := recover(); value != nil {
		failure, ok := value.(*InternalCompilerError)
		if !ok {
			panic(value)
		}
		failure.Stack = compilerFailureStack()
		*result = nil
		*err = failure
	}
}

func compilerFailureStack() []byte {
	// Start with room for the generator's nested frames to avoid repeated
	// formatting in the common case. Keep growing until the trace fits.
	buf := make([]byte, 4096)
	for {
		n := runtime.Stack(buf, false)
		if n < len(buf) {
			return buf[:n]
		}
		buf = make([]byte, 2*len(buf))
	}
}
