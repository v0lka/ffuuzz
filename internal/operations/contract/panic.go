package contract

import (
	"fmt"
	"runtime"
	"strings"
)

// ReportPanic records code locations without panic values, arguments or local paths.
// Diagnostic callbacks must never prevent the caller from finalizing accepted work.
func ReportPanic(report func(error), component string) {
	if report == nil {
		return
	}
	defer func() { _ = recover() }()
	var pcs [24]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var stack strings.Builder
	for {
		frame, more := frames.Next()
		fmt.Fprintf(&stack, "%s:%d;", frame.Function, frame.Line)
		if !more {
			break
		}
	}
	report(fmt.Errorf("recovered panic in %s; stack=%s", component, stack.String()))
}
