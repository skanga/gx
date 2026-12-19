package model

// CommandResult is the shell process metadata sent to ACP when a job ends.
type CommandResult struct {
	Kind             string  `json:"kind"`
	Command          string  `json:"command"`
	Cwd              string  `json:"cwd"`
	ExitCode         *int    `json:"exit_code"`
	Signal           *int    `json:"signal"`
	TimedOut         bool    `json:"timed_out"`
	Indeterminate    bool    `json:"termination_indeterminate,omitempty"`
	OutputIncomplete bool    `json:"output_incomplete,omitempty"`
	DurationMS       int64   `json:"duration_ms"`
	StdoutBytes      int64   `json:"stdout_bytes"`
	StderrBytes      int64   `json:"stderr_bytes"`
	Truncated        bool    `json:"truncated"`
	OutputFile       *string `json:"output_file"`
	StdoutFile       *string `json:"stdout_file"`
	StderrFile       *string `json:"stderr_file"`
}
