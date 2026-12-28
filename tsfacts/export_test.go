package tsfacts

import "time"

// RunnerOverrideForTest configures test overrides for exporter execution.
type RunnerOverrideForTest struct {
	NodeBinary  string
	ScriptBytes []byte
	Timeout     time.Duration
	Env         []string
	OnSpawn     func()
}

// SetRunnerOverrideForTest installs a test runner override and returns a
// restore function.
func SetRunnerOverrideForTest(ov *RunnerOverrideForTest) func() {
	overrideMu.Lock()
	prev := currentOverride
	if ov == nil {
		currentOverride = nil
	} else {
		currentOverride = &runnerOverride{
			nodeBinary:  ov.NodeBinary,
			scriptBytes: ov.ScriptBytes,
			timeout:     ov.Timeout,
			env:         ov.Env,
			onSpawn:     ov.OnSpawn,
		}
	}
	overrideMu.Unlock()
	return func() {
		overrideMu.Lock()
		currentOverride = prev
		overrideMu.Unlock()
	}
}
