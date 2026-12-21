package terminal

import "testing"

func TestCommandDiagnostic(t *testing.T) {
	for _, tc := range []struct{ command, output, want string }{
		{"sed -n 2p f; echo done", "const error_code = 1\nerror.OutOfMemory\nsed: 1: bad command\ndone", "bad command"},
		{"git status; echo ok; cat file; sed -n 2p f", "count: 3\nsed: bad command\ndone", "bad command"},
		{"make", "cc -c main.c\nsrc/main.c:3: error: bad type\nmake: *** [build] Error 2", "bad type"},
		{"sh test.sh", "running 4 tests\n FAIL  quits on click\nError: Test timed out.", "FAIL  quits on click"},
		{"python3 x.py", "Traceback (most recent call last):\n  File x.py\njson.decoder.JSONDecodeError: Expecting value", "Expecting value"},
		{"nope", "checking\n/bin/sh: line 1: nope: command not found\ndone", "line 1: nope: command not found"},
		{"sh check.sh", "ran 5 tests\n2 tests failed\ndone in 3s", "2 tests failed"},
		{"go test", "--- FAIL: TestAdd\n add_test.go:7: got -1, want 5\nFAIL\nFAIL\tadd", "got -1, want 5"},
		{"check", "error_code = 1\nErrorSet.read\ndone", "done"},
		{"check", "Missing files:\na.zig\nUnused files :\nb.zig\nc.zig", "Unused files"},
		{"check", "Downloading:\n100%\n", "100%"},
		{"check", "Checking files:\na.zig ok\nb.zig ok\n2 files need formatting.\n", "2 files need formatting."},
		{"check", "spec:\n  containers:\n  - name: app", "- name: app"},
		{"check", "Matches (2):\na\nb", "b"},
		{"check", "\x1b[31mMissing files:\x1b[m\na\nb", "Missing files"},
		{"check", "\x1b]8;;file:///private\x07Build failed\x1b]8;;\x1b\\\x1b(B\x1b[m", "Build failed"},
		{"check", "Problems found\x1b]8;;file:///private", "Problems found"},
		{"check", "\x1b)0Build failed\x1b(", "Build failed"},
	} {
		if got := commandDiagnostic(tc.command, tc.output); got != tc.want {
			t.Errorf("%q got %q, want %q", tc.output, got, tc.want)
		}
	}
}

func TestCommandMessage(t *testing.T) {
	for input, want := range map[string]string{
		"ls: missing-file: No such file or directory":                        "No such file or directory",
		"error[E0308]: mismatched types":                                     "mismatched types",
		"src/main.ts:14:15 - error TS2554: Expected 1 arguments, but got 3.": "Expected 1 arguments, but got 3.",
		"./main.go:5:2: undefined: foo":                                      "undefined: foo",
		"KeyError: 'missing_key'":                                            "KeyError: 'missing_key'",
		"RuntimeError: connection error: timeout":                            "connection error: timeout",
		"warning: x; error: y":                                               "x; error: y",
		"error: 文件不存在: 找不到":                                                  "文件不存在: 找不到",
		"error:":                                                             "error:",
	} {
		if got := commandMessage(input); got != want {
			t.Errorf("%q got %q, want %q", input, got, want)
		}
	}
}
