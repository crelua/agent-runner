package runner

import (
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

var diagnosticMarkers = [...]string{
	"diagnostic-argument-value",
	"diagnostic-stdin-value",
	"diagnostic-env-value",
	"diagnostic-child-output",
}

func (f fixture) invocationWithMarkers(t *testing.T) jobdef.Invocation {
	t.Helper()
	t.Setenv("RUNNER_TEST_DIAGNOSTIC", "diagnostic-env-value")
	return f.prepare(t, map[string]any{
		"executable":     f.exe,
		"baseDir":        f.baseDir,
		"args":           []string{"runner-test-child", "observe-diagnostics", "{{argument}}"},
		"stdinTemplate":  "{{input}}",
		"parameters":     map[string]any{"argument": []string{"diagnostic-argument-value"}, "input": nil},
		"envAllow":       []string{"RUNNER_TEST_DIAGNOSTIC"},
		"timeoutSeconds": 10,
	}, map[string]string{"argument": "diagnostic-argument-value", "input": "diagnostic-stdin-value"}, "")
}

func requireNoMarkers(t *testing.T, cause string) {
	t.Helper()
	for _, marker := range diagnosticMarkers {
		if strings.Contains(cause, marker) {
			t.Errorf("cause contains test marker %q: %q", marker, cause)
		}
	}
}
