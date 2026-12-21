#!/usr/bin/env python3
import json
from pathlib import Path
import sys

args = sys.argv[1:]
login = Path(__file__).with_name("signed-in")
if args == ["auth", "login", "--claudeai"]:
    login.touch()
elif args == ["auth", "status", "--json"]:
    print(json.dumps(dict(loggedIn=login.exists(), authMethod="claude.ai", apiProvider="firstParty")))
    sys.exit(0 if login.exists() else 1)
else:
    assert login.exists() and "-p" in args
    assert "--restricted" in args and "--strict-mcp-config" in args
    assert args[args.index("--tools")+1] == ""
    assert "--no-session-persistence" in args and "--disable-slash-commands" in args
    assert not Path("sample.txt").exists()
    assert "read_file" in Path(args[args.index("--system-prompt-file")+1]).read_text()
    history = json.load(sys.stdin)
    if history[-1]["role"] == "tool":
        assert "sample result" in history[-1]["content"]
        out = dict(tool="", arguments="", text="Claude fixture complete.")
    else:
        out = dict(tool="read_file", arguments='{"path":"sample.txt"}', text="")
    print(json.dumps(dict(type="result", structured_output=out)))
