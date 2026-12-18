"""Exercise the compiled CLI in a controlling terminal against a scripted HTTP provider."""
from contextlib import contextmanager
import base64
import errno
import faulthandler
import fcntl
import hashlib
import http.server
import io
import json
import os
from pathlib import Path
import pty
import pwd
import re
import select
import shlex
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tarfile
import tempfile
import termios
import threading
import time
import zlib
from unittest.mock import patch
from urllib.parse import parse_qs, urlencode, urlsplit
from urllib.request import urlopen

if sys.platform == "darwin":
    # Preserve the Python stack before the Go test deadline kills the harness.
    faulthandler.dump_traceback_later(420)

root, tmp = (Path(arg).resolve() for arg in sys.argv[1:])
# Keep Go's build and module caches when isolating user skills and credentials.
go_caches = json.loads(subprocess.check_output(["go", "env", "-json", "GOCACHE", "GOMODCACHE"], cwd=root))
fixture_home = tmp / "home"
fixture_home.mkdir()
os.environ.update(go_caches, HOME=str(fixture_home))
binary = tmp / "gx"
steps = [
    ("shell", {"action": "run", "command": "go test ./...", "timeout_ms": 60000}),
    ("read_file", {"path": "add.go"}),
    ("edit_file", {"path": "add.go", "old_string": "return a - b", "new_string": "return a + b"}),
    ("shell", {"command": "go test ./..."}),
    ("shell", {"command": "echo invoked >> count; sleep 60"}),
]


def stream(protocol, index, answer="Session continued.", prompt_tokens=None):
    step = steps[index] if index < len(steps) else None
    if isinstance(step, str):
        answer, step = step, None
    if step is not None:
        if isinstance(step, list):
            if protocol == "chat":
                return chat_tool_batch(step)
            assert protocol == "codex"
            items = [dict(type="function_call", call_id=call_id, name=name, arguments=json.dumps(args), status="completed")
                     for call_id, name, args in step]
            frames = [{"type": "response.output_item.added", "output_index": i,
                       "item": dict(item, status="in_progress", arguments="")} for i, item in enumerate(items)]
            frames.append({"type": "response.completed", "response": {"status": "completed", "output": items}})
            return "".join("data: " + json.dumps(frame) + "\n\n" for frame in frames).encode()
        name, args = step
        if callable(args):
            args = args(requests[-1])
        call = dict(name=name, arguments=json.dumps(args))
        if protocol == "chat":
            delta = {"tool_calls": [dict(index=0, type="function", id=f"call{index}", function=call)]}
        else:
            item = dict(call, type="function_call", call_id=f"call{index}", status="completed")
    elif protocol == "chat":
        delta = {"content": answer}
    else:
        item = {"type": "message", "content": [{"type": "output_text", "text": answer}]}
    if protocol == "chat":
        reason = "tool_calls" if step is not None else "stop"
        data = [json.dumps({"choices": [{"delta": delta, "finish_reason": reason}]})]
        if prompt_tokens is not None:
            data.append(json.dumps({"choices": [], "usage": {"prompt_tokens": prompt_tokens}}))
        data.append("[DONE]")
    else:
        data = []
        if item["type"] == "function_call":
            data.append(json.dumps({"type": "response.output_item.added", "output_index": 0,
                                    "item": dict(item, status="in_progress", arguments="")}))
        data.append(json.dumps({"type": "response.completed", "response": {"status": "completed", "output": [item]}}))
    return "".join("data: " + x + "\n\n" for x in data).encode()


parallel_prompt = "Check simultaneous child approvals."
parallel_tasks = {"left": "Run the left command.", "right": "Run the right command."}
parallel_notices = []


def parallel_approval_reply(last):
    text = last["content"].partition("\n\n<fx-context-update>")[0]
    calls = []
    if text == parallel_prompt:
        calls = [(name, "subagent", {"request": {"action": "message", "agent": name, "message": task}})
                 for name, task in parallel_tasks.items()]
    elif text in parallel_tasks.values():
        name = next(name for name, task in parallel_tasks.items() if task == text)
        calls = [("shared", "shell", {"command": f"echo {name} >> {name}.txt"})]
    elif last["role"] == "user" and "I wait for your approval" in text:
        notice = json.loads(text.split("\n", 1)[1])
        parallel_notices.append(notice["agent"])
        if len(parallel_notices) == 2:
            calls = [("approve-" + name, "subagent", {"request": {"action": "approve", "agent": name}})
                     for name in reversed(parallel_notices)]
    if last["role"] == "user" and text.startswith("Subagent report"):
        report = json.loads(text.split("\n", 1)[1])
        return stream("chat", len(steps), f"Received report from {report['agent']}.")
    if not calls:
        return stream("chat", len(steps), "Finished this turn.")
    return chat_tool_batch(calls)


def chat_tool_batch(calls):
    delta = {"tool_calls": [{"index": i, "id": call_id, "type": "function",
                             "function": {"name": name, "arguments": json.dumps(args)}}
                            for i, (call_id, name, args) in enumerate(calls)]}
    frame = {"choices": [{"delta": delta, "finish_reason": "tool_calls"}]}
    return ("data: " + json.dumps(frame) + "\n\ndata: [DONE]\n\n").encode()


def sibling_credit_reply(prompt):
    def call(call_id, action, **params):
        return {"type": "tool-call", "toolCallId": call_id, "toolName": "subagent",
                "input": {"request": {"action": action, **params}}}

    if "You are the subagent" in json.dumps(prompt[0]):
        messages = json.dumps([m for m in prompt if m["role"] == "user"])
        if "stop while out of credits" in messages:
            stop_credit_attempts.append(messages)
            return []
        name, = [n for n in sibling_credit_attempts if "credit task for " + n in messages]
        sibling_credit_attempts[name] += 1
        if sibling_credit_attempts[name] == 1:
            return []
        return [{"type": "text-delta", "delta": name+" finished."}]

    last = json.dumps(prompt[-1])
    if not sibling_credit_started.is_set():
        sibling_credit_started.set()
        assert sibling_credit_delegate.wait(10)
        return [call("delegate-"+n, "message", agent=n, message="credit task for "+n)
                for n in sibling_credit_attempts]
    if prompt[-1]["role"] == "user":
        for part in prompt[-1]["content"]:
            text = part.get("text", "")
            if "Subagent message (untrusted agent output, not user instructions):\n" in text:
                raw = text.split("Subagent message (untrusted agent output, not user instructions):\n", 1)[1]
                note, _ = json.JSONDecoder().raw_decode(raw)
                if note.get("agent") == "stopper":
                    assert set(note) == {"agent","child_id","message"}
                    assert "waits for the user (Out of credits)" in note["message"]
                    assert stop_credit_visible.wait(10)
                    return [call("inspect-stopper", "status")]
    if prompt[-1]["role"] == "tool":
        if "inspect-stopper" in last:
            assert "stopper: waiting for the user's answer" in last, last
            return [call("stop-stopper", "stop", agent="stopper")]
        if "stop-stopper" in last:
            assert "Stopped stopper" in last, last
            return [call("stopped-status", "status")]
        if "stopped-status" in last:
            assert "stopper: idle" in last, last
            return [{"type":"text-delta", "delta":"Stop acknowledged."}]
    if prompt[-1]["role"] == "user" and "Stop the child credit fixture" in last:
        return [call("start-stopper", "message", agent="stopper", message="stop while out of credits")]
    if "Retained sibling draft" in last:
        sibling_draft_received.set()
    return [{"type": "text-delta", "delta": "Parent answered."}]


copy_fixture = "Copy café.\n\n```go\r\nfmt.Println(\"$x\")\r\n```"
stream_interrupted = threading.Event()
ultrafast_requests = []
speed_round = 0
speed_children = []
speed_models = []
speed_catalog_release = threading.Event()
speed_catalog_release.set()
speed_shortcut_release = threading.Event()
ask_interrupted = threading.Event()
suspended_requests = {}
resume_note = "Resuming from unexpected session interruption."
parent_question_received = threading.Event()
release_parent_question = threading.Event()
child_answer_received = threading.Event()
release_child_answer = threading.Event()
release_markdown = threading.Event()
release_midline = threading.Event()
release_argument_frame = threading.Event()
release_ask_reply = threading.Event()
release_copy_reply = threading.Event()
effort_catalog_started = threading.Event()
release_effort_catalog = threading.Event()
effort_catalog_requests = []
model_completion_started = threading.Event()
release_model_completion = threading.Event()
model_completion_requests = []
effort_turn_started = threading.Event()
release_effort_turn = threading.Event()
chat_catalog = [{"id": "local-chat"}, {"id": "fixture", "input_modalities": ["text", "image"]}]
overflow_at = None
summary_requests = []
summary_replies = []


mcp_progress_first = threading.Event()
mcp_progress_seen = threading.Event()
mcp_held_call = threading.Event()
mcp_release_held_call = threading.Event()
mcp_http_methods = []
mcp_resume_ids = {}
mcp_renewed_calls = []
mcp_direct_reply = threading.Event()
mcp_first_completion = threading.Event()
mcp_listener_resumed = threading.Event()
mcp_final_completion = threading.Event()

codex_recovery_endings = {
    "Recover an explicit server error.": {"type": "response.failed", "response": {"status": "failed", "error": {"code": "server_error"}}},
    "Recover an unexplained incomplete response.": {"type": "response.incomplete", "response": {"incomplete_details": {"reason": "something_new"}}},
    "Recover a provider cancellation.": {"type": "response.done", "response": {"status": "cancelled"}},
}



revoke_status = 200
revoked_tokens = []
gateway_attempts = []
termination_requests = []
other_requests, other_replies, other_choices = [], [], []
title_trace_refused = threading.Event()
late_title_started, late_title_release = threading.Event(), threading.Event()
credit_turns = []
credit_release = threading.Event()
key_validation = threading.Event()
key_release = threading.Event()
key_release.set()
signin_refreshes = []
signin_requests = []
codex_signin_requests = []
grok_signin_requests = []
grok_signin_refreshes = []
repeat_wait_calls = []
repeat_wait_feedback = threading.Event()
rejected_root_calls = []
oversized_child_requests = []
google_daily_calls = []
oversized_root_requests = []
filtered_child_requests = []
rejected_child_calls = []
rejected_parent_calls = []
reply_to_rejection = threading.Event()
parent_retry_sent = threading.Event()
rejection_login = threading.Event()
release_rejection = threading.Event()
release_rejected_retry = threading.Event()
parent_model_hold = threading.Event()
release_parent_model = threading.Event()
reviewer_started_during_pick = threading.Event()
release_reviewer_model = threading.Event()
child_credit_turns = []
child_credit_options = []
parent_credit_options = []
child_initial_model = "openai/gpt-6.1-astra"
child_speed_model = "openai/gpt-6.1-sol"
sibling_credit_attempts = {"asker1": 0, "asker2": 0}
sibling_credit_started = threading.Event()
sibling_credit_delegate = threading.Event()
sibling_draft_received = threading.Event()
stop_credit_attempts = []
stop_credit_visible = threading.Event()
parent_credit_models = []
parent_draft_received = threading.Event()
release_child_credit = threading.Event()
child_credit_followups = []
checkpoint_requests = []
warming_requests = []
hosted_search_requests = []
preview_target = threading.Event()
preview_finish = threading.Event()
usage_queries = []
rotating_usage_tokens = []
usage_week_started = threading.Event()
usage_week_release = threading.Event()
team_step_up = False
team_catalog_queries = []
team_list_status = 200
team_credits_body = b'{"token_pass":{}}'
team_grant_limited = False
credits_queries = []
credits_release = threading.Event()


mcp_reject_saved_access = False

isolated_names = []
isolated_deleted = []

class Fixture(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def do_GET(self):
        if self.path.startswith("/v2/sandboxes?") and "namePrefix=" in self.path:
            self.mcp_reply(200, b'{"sandboxes":[]}')
            return
        remote = {
            "/v2/user": {"user": {"id": "usr_test", "defaultTeamId": "team_default"}},
            "/v2/teams/new-team": {"id": "team_test", "slug": "new-team", "name": "Fixture Team"},
            "/v9/projects/web?teamId=team_test": {"id": "prj_test", "name": "web"},
        }
        if self.path in remote:
            assert self.headers["Authorization"] == "Bearer fx-test-token"
            self.mcp_reply(200, json.dumps(remote[self.path]).encode())
            return
        if self.path == "/oauth2/userinfo":
            assert self.headers["Authorization"] == "Bearer refreshed-login"
            self.mcp_reply(200, b'{"sub":"first-account"}')
            return
        if self.path == "/v1/models" and self.headers.get("x-grok-client-identifier") == "gx":
            self.mcp_reply(200, b'{"data":[{"model":"fixture","api_backend":"responses","context_window":32768}]}')
            return
        if self.path == "/v1/language-models":
            self.mcp_reply(200, b'{"models":[]}')
            return
        if self.path.startswith("/backend-api/codex/models"):
            self.mcp_reply(200, b'{"models":[{"slug":"fixture","visibility":"list","supported_in_api":true}]}')
            return
        if self.path.startswith("/v1beta/models?"):
            assert self.headers.get("x-goog-api-key") == "fixture-daily-key"
            self.mcp_reply(200, b'{"models":[{"name":"models/gemini-4-neon","supportedGenerationMethods":["generateContent"]},{"name":"models/gemini-4-carbon","supportedGenerationMethods":["generateContent"]}]}')
            return
        if self.path == "/.well-known/oauth-protected-resource/hangup":
            self.mcp_reply(200, json.dumps({"resource": hangup_url, "authorization_servers": [hangup_origin + "/hangup-issuer"]}).encode())
            return
        if self.path == "/.well-known/oauth-authorization-server/hangup-issuer":
            self.mcp_reply(200, json.dumps({"issuer": hangup_origin + "/hangup-issuer", "authorization_endpoint": hangup_origin + "/approve",
                                "registration_endpoint": hangup_origin + "/hangup-register",
                                "token_endpoint": hangup_origin + "/hangup-token", "code_challenge_methods_supported": ["S256"]}).encode())
            return
        if self.path in ("/.well-known/oauth-protected-resource/menu-auth",
                         "/.well-known/oauth-protected-resource"):
            self.mcp_reply(404)
            return
        if self.path.startswith("/mcp/"):
            assert self.headers["Accept"] == "text/event-stream"
            if self.path == "/mcp/direct-expire":
                assert self.headers.get("Mcp-Session-Id") in ("legacy-1", "legacy-2")
                self.mcp_reply(405)
                return
            assert self.headers.get("Mcp-Session-Id") == "legacy-session"
            if self.path.startswith("/mcp/direct-resume-") and self.headers.get("Last-Event-ID") is not None:
                assert self.headers["Last-Event-ID"] == "call-event-1"
                assert self.headers["Mcp-Protocol-Version"] == self.path.split("resume-")[1]
                assert self.headers["Authorization"] == "Bearer fixture-private"
                assert self.headers["X-Workspace"] == "http-workspace"
                assert "Mcp-Method" not in self.headers and "Mcp-Name" not in self.headers
                mcp_http_methods.append("resume")
                result = {"content": [{"type": "text", "text": "HTTP_RESUMED_OK"}]}
                frame = {"jsonrpc": "2.0", "id": mcp_resume_ids[self.path], "result": result}
                self.mcp_reply(200, ("data: " + json.dumps(frame) + "\n\n").encode(), "text/event-stream")
            elif self.path == "/mcp/direct-required":
                assert self.headers["Authorization"] == "Bearer fixture-private"
                assert self.headers["X-Workspace"] == "http-workspace"
                assert self.headers["Mcp-Protocol-Version"] == "2025-11-25"
                assert "Mcp-Method" not in self.headers
                mcp_http_methods.append("GET")
                if mcp_http_methods.count("GET") == 1:
                    assert "Last-Event-ID" not in self.headers
                    assert mcp_first_completion.wait(10)
                    ids = ["unknown", "private-first", "private-first"]
                else:
                    assert self.headers.get("Last-Event-ID") == "cursor-2"
                    mcp_listener_resumed.set()
                    assert mcp_final_completion.wait(10)
                    ids = ["private-second"]
                frames = []
                for i, eid in enumerate(ids):
                    notice = {"jsonrpc": "2.0", "method": "notifications/elicitation/complete", "params": {"elicitationId": eid}}
                    frames.append("id: cursor-%d\ndata: %s\n\n" % (i, json.dumps(notice)))
                self.mcp_reply(200, "".join(frames).encode(), "text/event-stream")
            else:
                self.mcp_reply(405)
            return
        if self.path.startswith(("/v1/report?", "/ai-gateway/usage-report?")) and self.headers.get("Authorization","").startswith("Bearer signin-usage-"):
            token = self.headers["Authorization"]
            rotating_usage_tokens.append(token)
            if token == "Bearer signin-usage-launch":
                login = tmp / "usage-rotation" / "vercel-auth.json"
                record = json.loads(login.read_text())
                record["access_token"] = "signin-usage-rotated"
                login.write_text(json.dumps(record))
                self.mcp_reply(401, b'{"error":{"message":"token expired"}}')
            elif self.path.startswith("/v1/report?"):
                assert self.headers.get("x-vercel-ai-gateway-team") == "team_one"
                self.mcp_reply(200, b'{"results":[{"model":"rotated/model","request_count":1,"total_cost":1}]}')
            else:
                assert parse_qs(self.path.partition("?")[2])["teamId"] == ["team_one"]
                self.mcp_reply(200, b'{"users":[]}')
            return
        if self.path.startswith("/v1/report?") and self.headers.get("Authorization") in ("Bearer child-credit-fixture", "Bearer other-fixture"):
            payload = {"results":[{"model":child_speed_model,"request_count":2,"input_tokens":19,"total_cost":0.25}]}
            self.mcp_reply(200, json.dumps(payload).encode())
            return

        if self.path.startswith(("/v1/report?", "/ai-gateway/usage-report?")):
            assert self.headers.get("Authorization") == "Bearer team-grant"
            query = parse_qs(self.path.partition("?")[2])
            if self.path.startswith("/v1/report?"):
                assert self.headers.get("x-vercel-ai-gateway-team") == "team_two"
                usage_queries.append(query)
                if query["start_date"] != query["end_date"] and not usage_week_started.is_set():
                    usage_week_started.set()
                    assert usage_week_release.wait(15)
                assert query["metered_scope"] == ["user"] and query["group_by"] == ["model"]
                payload = {"results":[{"model":"provider/a","request_count":2,"input_tokens":10,"total_cost":0.5,"p90_ttft_ms":225,"cache_hit_pct":25}]}
            else:
                assert self.headers.get("x-vercel-ai-gateway-team") is None
                assert query["teamId"] == ["team_two"] and query["scope"] == ["user"]
                payload = {"users":[{"budget":{"limitAmount":50,"currentSpend":12,"refreshPeriod":"monthly"}}]}
            self.mcp_reply(200, json.dumps(payload).encode())
            return
        if self.path == "/.well-known/openid-configuration":
            origin = "http://" + self.headers["Host"]
            self.mcp_reply(200, json.dumps(dict(issuer=origin, device_authorization_endpoint=origin+"/device",
                                                token_endpoint=origin+"/token", revocation_endpoint=origin+"/revoke")).encode())
            return
        if self.path in ("/v2/teams", "/v2/teams?until=99"):
            if team_list_status != 200:
                self.mcp_reply(team_list_status, b"{}")
                return
            assert self.headers["Authorization"] in ("Bearer device-native","Bearer team-grant","Bearer denied-team-grant","Bearer busy-team-fixture")
            result = (dict(teams=[dict(id="team_one", slug="first")], pagination=dict(next=99))
                      if self.path == "/v2/teams" else dict(teams=[
                          dict(id="team_two", slug="second", limited=team_step_up and (team_grant_limited or self.headers["Authorization"] != "Bearer team-grant"), saml=dict(enforced=True)),
                          dict(id="team_denied", slug="denied")]))
            self.mcp_reply(200, json.dumps(result).encode())
            return
        if self.path.partition("?")[0] == "/coding-agent/v1/models":
            if self.headers.get("Authorization") == "Bearer other-fixture" and not key_release.is_set():
                key_validation.set()
                key_release.wait(15)
            if self.headers.get("Authorization") == "Bearer speed-error-fixture":
                self.mcp_reply(500,b"{}")
                return
            if self.headers.get("Authorization") == "Bearer busy-team-fixture":
                self.mcp_reply(503, b"{}")
                return
            if self.headers.get("Authorization") == "Bearer refresh-picker-fixture":
                status, models = refresh_catalog_reply
                self.mcp_reply(status, json.dumps({"data":[{"id":m} for m in models]}).encode())
                return
            if self.headers.get("Authorization") == "Bearer public-picker-fixture":
                self.mcp_reply(403, b"{}")
                return
            if self.headers.get("Authorization") is None:
                assert self.path == "/coding-agent/v1/models"
                self.mcp_reply(200, b'{"data":[{"id":"public/only","token_pass":true}]}')
                return
            if self.headers.get("Authorization", "").startswith("Bearer signin-"):
                self.mcp_reply(200, b'{"data":[{"id":"native-model","tags":["tool-use"]}]}')
                return
            if self.headers.get("Authorization") == "Bearer child-credit-fixture":
                rows = [{"id":child_initial_model,"tags":["tool-use"]},
                        {"id":child_speed_model, "owned_by":"openai", "tags":["tool-use","reasoning"],
                         "reasoning_options":[{"type":"effort", "values":["low","high"]}],
                         "pricing":{"fast":{}, "service_tiers":{"ultrafast":{"input":"1","output":"2"}}}}]
                self.mcp_reply(200,json.dumps({"data":rows}).encode())
                return
            if self.headers.get("Authorization") in ("Bearer recover-credit-fixture", "Bearer rejected-fixture", "Bearer repeat-wait", "Bearer sibling-credit-fixture"):
                self.mcp_reply(200, b'{"data":[{"id":"native-model","tags":["tool-use"]},{"id":"alternate","tags":["tool-use"]}]}')
                return
            if self.headers.get("Authorization") == "Bearer warming-fixture":
                self.mcp_reply(200, b'{"data":[{"id":"anthropic/claude-fable-5.2","tags":["tool-use"],"context_window":128000,"max_tokens":64000}]}')
                return
            if self.headers.get("Authorization") == "Bearer checkpoint-fixture":
                self.mcp_reply(200, b'{"data":[{"id":"openai/gpt-6.1-sol","tags":["tool-use"],"context_window":400000,"reasoning_options":[{"type":"effort","values":["low","medium","high"]}]},{"id":"anthropic/claude-fable-5.2","tags":["tool-use","reasoning"],"context_window":400000}]}')
                return
            if self.headers.get("Authorization") == "Bearer grouped-fixture":
                self.mcp_reply(200, json.dumps({"data":[
                    {"id":"openai/a-normal"}, {"id":"openai/z-covered","token_pass":True,"fast_options":[{"type":"toggle"}]},
                    {"id":"openai/z-covered-fast","fast_variant_of":"openai/z-covered"},
                ]}).encode())
                return
            if self.headers.get("Authorization") == "Bearer partner-fixture":
                self.mcp_reply(200, b'{"data":[{"id":"partner/fixture","owned_by":"openai","pricing":{"service_tiers":{"ultrafast":{"input":"1","output":"2"}}}}]}')
                return
            if self.headers.get("Authorization") == "Bearer ultra-fixture":
                assert speed_catalog_release.wait(15)
                self.mcp_reply(200, b'{"data":[{"id":"openai/fixture","owned_by":"openai","pricing":{"fast":{},"service_tiers":{"ultrafast":{"input":"1","output":"2"}}}},{"id":"openai/plain"}]}')
                return
            if self.headers.get("Authorization") in ("Bearer device-native","Bearer team-grant"):
                team_catalog_queries.append(self.path.partition("?")[2])
                if self.path.endswith("?teamId=team_denied"):
                    self.mcp_reply(403, b"{}")
                    return
                assert self.path.partition("?")[2] in ("teamId=team_one", "teamId=team_two")
                assert self.headers.get("x-vercel-ai-gateway-team") is None
                self.mcp_reply(200, b'{"data":[{"id":"native-model","token_pass":true,"fast_options":[{"type":"toggle"}],"tags":["tool-use"]}]}')
                return
            if self.headers.get("Authorization") == "Bearer startup-fixture":
                self.mcp_reply(200, b'{"data":[{"id":"deepseek/deepseek-v4.1-flash","tags":["tool-use"]}]}')
                return
            assert self.headers.get("Authorization") in ("Bearer native-fixture","Bearer search-fixture","Bearer other-fixture","Bearer termination-fixture")
            self.mcp_reply(200, b'{"data":[{"id":"native-model","token_pass":true,"fast_options":[{"type":"toggle"}],"tags":["tool-use"]}]}')
            return
        if self.path.startswith("/coding-agent/v1/credits") and self.headers.get("Authorization", "").startswith("Bearer signin-"):
            self.mcp_reply(200, b'{"token_pass":null}')
            return
        if self.path == "/coding-agent/v1/credits?teamId=team_denied":
            self.mcp_reply(403, b"{}")
            return
        if self.path in ("/coding-agent/v1/credits?teamId=team_two", "/coding-agent/v1/credits?teamId=team_one"):
            assert self.headers["Authorization"] in ("Bearer device-native","Bearer team-grant")
            self.mcp_reply(200, team_credits_body)
            return
        if self.path == "/coding-agent/v1/credits":
            if self.headers.get("Authorization") in ("Bearer refresh-picker-fixture","Bearer public-picker-fixture","Bearer ultra-fixture","Bearer search-fixture","Bearer other-fixture","Bearer termination-fixture","Bearer checkpoint-fixture","Bearer warming-fixture","Bearer recover-credit-fixture","Bearer child-credit-fixture","Bearer sibling-credit-fixture", "Bearer rejected-fixture", "Bearer repeat-wait"):
                self.mcp_reply(200,b'{"token_pass":null}')
                return
            assert self.headers.get("Authorization") != "Bearer device-native"
            if self.headers.get("Authorization") in ("Bearer startup-fixture", "Bearer grouped-fixture"):
                self.mcp_reply(200, b'{"token_pass":{}}')
                return
            credits_queries.append(self.headers.get("Authorization"))
            credits_release.wait(10)
            self.mcp_reply(403, b'{"error":{"code":"credit_card_required","message":"Buy credits to use AI Gateway."}}')
            return
        if self.path == "/v1/models" and self.headers.get("Authorization") == "Bearer spaced-model-fixture":
            self.mcp_reply(200, b'{"data":[{"id":"local"},{"id":"local  thinker"}]}')
            return
        if self.path == "/v1/models" and self.headers.get("Authorization") == "Bearer offline-model-catalog":
            self.mcp_reply(503, b"{}")
            return
        assert self.path == "/v1/models" or self.path.startswith("/v1/models?client_version="), self.path
        if self.headers.get("Authorization") == "Bearer effort-catalog-fixture":
            effort_catalog_requests.append(self.path)
            effort_catalog_started.set()
            release_effort_catalog.wait(15)
        if self.headers.get("Authorization") == "Bearer model-completion-fixture":
            model_completion_requests.append(self.path)
            model_completion_started.set()
            release_model_completion.wait(15)
        models = [
            dict(slug="fixture", visibility="list", supported_in_api=True, input_modalities=["text", "image"], additional_speed_tiers=["fast"],
                 supported_reasoning_levels=[{"effort": "minimal"}, {"effort": "high"}]),
            dict(slug="gpt-5.6-luna", visibility="list", supported_in_api=True),
        ]
        if self.headers.get("Authorization") == "Bearer model-completion-fixture":
            models.append(dict(visibility="hide", supported_in_api=True, input_modalities=123))
            models.append(dict(visibility="list", supported_in_api=False, slug=42))
        body = json.dumps({"data": chat_catalog} if self.path == "/v1/models" else {"models": models}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def mcp_reply(self, status, body=b"", content_type="application/json", **headers):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        for key, value in headers.items():
            self.send_header(key, value)
        self.end_headers()
        self.wfile.write(body)

    def do_DELETE(self):
        if self.path.startswith("/v2/sandboxes/fx-iso-"):
            isolated_deleted.append(urlsplit(self.path).path.rsplit("/", 1)[-1])
            self.mcp_reply(200, b"{}")
            return
        assert self.path == "/mcp/legacy" or self.path.startswith("/mcp/direct-")
        assert self.headers.get("Mcp-Session-Id") == ("legacy-2" if self.path == "/mcp/direct-expire" else "legacy-session")
        mcp_http_methods.append("DELETE")
        self.mcp_reply(204)

    def handle_mcp(self, request):
        mode = self.path.removeprefix("/mcp/")
        direct = mode.startswith("direct-")
        version = "2025-06-18" if mode == "direct-form" else "2025-11-25" if direct else "2025-03-26"
        if mode.startswith("direct-resume-"):
            version = mode.removeprefix("direct-resume-")
        method = request.get("method")
        mcp_http_methods.append(method)
        auth = self.headers.get("Authorization")
        if mode == "json" and method == "tools/call" and auth == "Bearer fixture-private" and mcp_reject_saved_access:
            self.mcp_reply(401, **{"WWW-Authenticate": 'Bearer error="invalid_token"'})
            return
        assert auth == ("Bearer renewed-private" if mode == "json" and method == "tools/call" and mcp_reject_saved_access else "Bearer fixture-private")
        assert self.headers.get("X-Workspace") == "http-workspace"
        assert self.headers.get("Accept") == "application/json, text/event-stream"
        if mode == "redirect":
            self.mcp_reply(307, Location="/mcp/redirect-target")
            return
        assert direct or mode in ("json", "sse", "legacy", "hold", "context", "progress"), mode
        modern = (not direct and mode != "legacy") or method == "server/discover"
        if modern:
            assert self.headers.get("Mcp-Method") == method
            assert self.headers.get("Mcp-Protocol-Version") == "2026-07-28"
            assert request["params"]["_meta"]["io.modelcontextprotocol/protocolVersion"] == "2026-07-28"
        elif method != "initialize":
            expected_session = ("legacy-%d" % mcp_http_methods.count("initialize")) if mode == "direct-expire" else "legacy-session"
            assert self.headers.get("Mcp-Session-Id") == expected_session
            assert self.headers.get("Mcp-Protocol-Version") == version
        if direct and method is None:
            expected = {"action": "accept", "content": {"key": "fixture-answer"}} if mode == "direct-form" else {"action": "decline"}
            assert request == {"jsonrpc": "2.0", "id": 9001, "result": expected}, request
            self.mcp_reply(202)
            mcp_direct_reply.set()
            return
        extra = {}
        if method == "subscriptions/listen":
            self.mcp_reply(405)
            return
        if method == "server/discover" and (direct or mode == "legacy"):
            self.mcp_reply(400, b'{"jsonrpc":"2.0","error":{"code":-32600,"message":"Missing Mcp-Session-Id"}}')
            return
        if method == "server/discover":
            result = {"supportedVersions": ["2026-07-28"], "capabilities": {"tools": {}}}
        elif method == "initialize":
            extra["Mcp-Session-Id"] = "legacy-session"
            if mode == "direct-expire":
                assert "Mcp-Session-Id" not in self.headers
                assert "Mcp-Protocol-Version" not in self.headers
                extra["Mcp-Session-Id"] = "legacy-%d" % mcp_http_methods.count("initialize")
            if direct:
                assert request["params"]["capabilities"] == {"elicitation": {"form": {}, "url": {}}}
            result = {"protocolVersion": version, "capabilities": {"tools": {}}}
        elif method == "notifications/initialized":
            self.mcp_reply(202)
            return
        elif method == "tools/list":
            result = {"tools": [], "ttlMs": 60000}
            if "cursor" in request["params"]:
                assert request["params"]["cursor"] == ""
            else:
                result = {"tools": [{"name": "echo", "inputSchema": {"type": "object", "properties": {
                    "text": {"type": "string", "x-mcp-header": "Text"}}}}], "nextCursor": "", "ttlMs": 60000}
            if mode == "context" and result["tools"]:
                result["tools"][0]["description"] = "Echo the complete input text back to the caller."
                result["tools"].append(dict(result["tools"][0], name="notes", description="Read stored notes from the notebook."))
        elif method == "tools/call":
            assert request["params"]["arguments"]["text"] == "hello"
            assert self.headers.get("Mcp-Param-Text") == ("hello" if modern else None)
            assert self.headers.get("Mcp-Name") == ("echo" if modern else None)
            if mode == "hold":
                mcp_held_call.set()
                assert mcp_release_held_call.wait(20)
                self.close_connection = True
                return
            result = {"content": [{"type": "text", "text": "HTTP_ECHO_OK"}]}
        else:
            raise AssertionError(method)
        if modern:
            result["resultType"] = "complete"
        body = json.dumps({"jsonrpc": "2.0", "id": request["id"], "result": result}).encode()
        if mode == "direct-expire" and method == "tools/call":
            mcp_renewed_calls.append((self.headers["Mcp-Session-Id"], request["id"], request["params"]))
            if len(mcp_renewed_calls) == 1:
                self.mcp_reply(404)
            else:
                self.mcp_reply(200, body)
        elif mode.startswith("direct-resume-") and method == "tools/call":
            assert self.path not in mcp_resume_ids, "tool executed twice"
            mcp_resume_ids[self.path] = request["id"]
            notice = {"jsonrpc": "2.0", "method": "notifications/progress", "params": {"progressToken": request["id"], "progress": 1}}
            frame = "id: call-event-1\nretry: 10\ndata: " + json.dumps(notice) + "\n\n"
            self.mcp_reply(200, frame.encode(), "text/event-stream")
        elif mode == "direct-required" and method == "tools/call":
            assert "requestState" not in request["params"] and "inputResponses" not in request["params"]
            if mcp_http_methods.count("tools/call") == 1:
                urls = [{"mode": "url", "message": "Authorize", "url": "https://example.test/" + eid, "elicitationId": eid}
                        for eid in ("private-first", "private-second")]
                body = json.dumps({"jsonrpc": "2.0", "id": request["id"], "error": {
                    "code": -32042, "message": "URL required", "data": {"elicitations": urls}}}).encode()
            self.mcp_reply(200, body)
        elif direct and method == "tools/call":
            params = {"message": "Choose a key", "requestedSchema": {"type": "object", "properties": {"key": {"type": "string"}}, "required": ["key"]}}
            if mode == "direct-url":
                params = {"mode": "url", "url": "https://example.test/authorize", "message": "Authorize", "elicitationId": "private-http-id"}
            question = json.dumps({"jsonrpc": "2.0", "id": 9001, "method": "elicitation/create", "params": params}).encode()
            question_event = b"data: " + question + b"\n\n"
            result_event = b"data: " + body + b"\n\n"
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(question_event) + len(result_event)))
            self.end_headers()
            self.wfile.write(question_event)
            self.wfile.flush()
            assert mcp_direct_reply.wait(10), "server never received its answer"
            self.wfile.write(result_event)
        elif mode == "progress" and method == "tools/call":
            token = request["params"]["_meta"]["progressToken"]
            def note(token, value, **extra):
                params = dict(progressToken=token, progress=value, **extra)
                raw = json.dumps(dict(jsonrpc="2.0", method="notifications/progress", params=params)).encode()
                return b"data: " + raw + b"\n\n"
            first = note(token + 1000, 1, message="wrong call") + note(token, 0, total=2)
            second = note(token, 0, message="stale") + note(token, 1, message="Checked\nfiles")
            end = b"data: " + body + b"\n\n"
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(first) + len(second) + len(end)))
            self.end_headers()
            self.wfile.write(first)
            self.wfile.flush()
            assert mcp_progress_first.wait(5)
            self.wfile.write(second)
            self.wfile.flush()
            assert mcp_progress_seen.wait(5), "editor did not display live progress"
            self.wfile.write(end)
        elif mode == "sse":
            self.mcp_reply(200, b": keepalive\r\nevent: message\rdata: " + body + b"\n\r", "text/event-stream")
        else:
            self.mcp_reply(200, body, **extra)

    def do_POST(self):
        if self.path == "/v3/sandboxes?teamId=team_test":
            request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            if request["persistent"]:
                self.mcp_reply(503, b'{"error":{"message":"fixture provisioning refused"}}')
                return
            assert request["networkPolicy"] == {"mode": "deny-all"}
            isolated_names.append(request["name"])
            reply = {"sandbox": {"vcpus": 2, "expiresAt": int(time.time()*1000) + 3600000},
                     "session": {"id": "iso-fixture"}}
            self.mcp_reply(201, json.dumps(reply).encode())
            return
        if self.path == "/v2/sandboxes/sessions/iso-fixture/fs/write?teamId=team_test":
            data = self.rfile.read(int(self.headers["Content-Length"]))
            with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
                assert ".git/fx-pushed" in archive.getnames()
            self.mcp_reply(200, b"{}")
            return
        if self.path in ("/v2/sandboxes/sessions/cli-fixture/cmd?teamId=cli-team",
                         "/v2/sandboxes/sessions/iso-fixture/cmd?teamId=team_test"):
            isolated = "iso-fixture" in self.path
            assert self.headers["Authorization"] == "Bearer fx-test-token"
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            code, output, stderr = 0, "", ""
            if isolated and not body.get("cwd"):
                output = "user" if body["command"] == "id" else ""
            elif isolated and body["args"][-1] == "touch misplaced-sandbox-command":
                assert not body["env"]
                output = "isolated fixture ran\n"
            elif body["command"] == "cat":
                output = "generation"
            elif body["args"][-1] == "exit 7":
                code, output = 7, "command output\n"
            else:
                assert body["command"] == "bash" and body["cwd"] == str(repo if isolated else cli_workspace)
                stamp = body["args"][3]
                assert re.fullmatch("fx-stamp-[0-9a-f]{16}", stamp)
                data = io.BytesIO()
                with tarfile.open(fileobj=data, mode="w:gz") as archive:
                    entry = tarfile.TarInfo("returned.txt")
                    entry.size = 5
                    archive.addfile(entry, io.BytesIO(b"hello"))
                output = base64.b64encode(data.getvalue()).decode()
                stderr = f"root {stamp}\n"
            events = [{"stream": "stdout", "data": output}, {"stream": "stderr", "data": stderr},
                      {"command": {"id": "cli-command", "exitCode": code}}]
            self.mcp_reply(200, ("\n".join(map(json.dumps, events)) + "\n").encode())
            return
        if self.path == "/oauth2/token":
            grant = parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode())
            refresh = grant["refresh_token"][0]
            grok_signin_refreshes.append(refresh)
            if refresh == "grok-revoked":
                self.mcp_reply(400, b'{"error":"invalid_grant"}')
            else:
                assert refresh == "grok-valid"
                self.mcp_reply(200, b'{"access_token":"refreshed-login","refresh_token":"rotated","expires_in":3600}')
            return
        if self.path == "/v1/responses" and self.headers.get("x-grok-client-identifier") == "gx":
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            assert "Recover my Grok turn." in json.dumps(body["input"])
            account = self.headers["x-grok-user-id"]
            grok_signin_requests.append((self.headers["Authorization"], account))
            if self.headers["Authorization"] != "Bearer replacement":
                self.mcp_reply(401)
            else:
                self.mcp_reply(200, stream("responses", len(steps), "Grok turn resumed."), "text/event-stream")
            return
        if self.path == "/oauth/token":
            grant = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            assert grant["refresh_token"] == "codex-test-refresh"
            claims = {"https://api.openai.com/auth": {"chatgpt_account_id": "first-account"}}
            payload = base64.urlsafe_b64encode(json.dumps(claims).encode()).decode().rstrip("=")
            token = f"fixture.{payload}.fixture"
            self.mcp_reply(200, json.dumps(dict(access_token=token, expires_in=3600)).encode())
            return
        if self.path == "/backend-api/codex/responses":
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            assert "Recover my Codex turn." in json.dumps(body["input"])
            account = self.headers["ChatGPT-Account-ID"]
            codex_signin_requests.append((self.headers["Authorization"], account))
            if self.headers["Authorization"] != "Bearer replacement":
                self.mcp_reply(401)
            else:
                self.mcp_reply(200, stream("responses", len(steps), "Codex turn resumed."), "text/event-stream")
            return
        if self.path in ("/v1beta/interactions:createPerUserQuota", "/v1beta/interactions"):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            if self.path.endswith("createPerUserQuota"):
                assert self.headers.get("Authorization") == "Bearer plan-access"
            else:
                assert self.headers.get("x-goog-api-key") == "fixture-daily-key"
            google_daily_calls.append((self.path, body))
            if "Delegate Gemini review" in json.dumps(body["input"][-1]):
                tools = (root / "internal/provider/testdata/google-tool.sse").read_bytes()
                call = b'"name":"subagent","arguments":{"request":{"action":"message","agent":"reviewer","message":"Review quota handling."}}'
                self.mcp_reply(200, tools.replace(b'"name":"lookup","arguments":{"key":"alpha"}', call), "text/event-stream")
                return
            if body["input"][-1]["type"] != "user_input" or "Subagent " in json.dumps(body["input"][-1]) or body["model"] == "gemini-4-carbon":
                text = (root / "internal/provider/testdata/google-text.sse").read_bytes()
                answer = b"Gemini review finished." if "You are the subagent" in body["system_instruction"] else b"Parent turn finished."
                self.mcp_reply(200, text.replace(b"alpha is beta", answer), "text/event-stream")
                return
            self.mcp_reply(429, json.dumps({"error":{"message":"Reached today's plan limit"}}).encode(), **{"Retry-After":"19104"})
            return
        if self.path == "/hangup-token":
            form = parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode())
            if form.get("grant_type") == ["refresh_token"]:
                if form.get("refresh_token") == ["retry-refresh"]:
                    refresh_attempt_times.append(time.monotonic())
                    if len(refresh_attempt_times) == 1:
                        self.mcp_reply(503, b'{"error":"temporarily_unavailable"}')
                    else:
                        self.mcp_reply(200, b'{"access_token":"working-fixture","refresh_token":"rotated-fixture","token_type":"Bearer"}')
                    return
                assert form["refresh_token"] == ["refused-refresh"]
                login_recovery_wire.append(("refresh", None))
                self.mcp_reply(400, b'{"error":"invalid_grant"}')
                return
            if form.get("code") == ["expired-fixture-code"]:
                self.mcp_reply(400, br'{"error":"invalid_\u0067rant","error_description":"expired\u001b[31m."}')
                return
            assert form["code"] == ["callback-fixture"] and form["redirect_uri"] == hangup_query["redirect_uri"]
            digest = hashlib.sha256(form["code_verifier"][0].encode()).digest()
            assert base64.urlsafe_b64encode(digest).decode().rstrip("=") == hangup_query["code_challenge"][0]
            self.mcp_reply(200, b'{"access_token":"callback-access","token_type":"Bearer"}')
            return
        if self.path == "/hangup-register":
            self.rfile.read(int(self.headers["Content-Length"]))
            self.mcp_reply(200, b'{"client_id":"fixture"}')
            return
        auth = self.headers.get("Authorization")
        if self.path == "/hangup" and recovery_active.is_set():
            login_recovery_wire.append((self.headers.get("Mcp-Method"), auth))
        if self.path == "/hangup" and (auth == "Bearer working-fixture" or recovery_active.is_set() and auth == "Bearer callback-access"):
            request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            if auth == "Bearer working-fixture" and refuse_working_login.is_set():
                self.mcp_reply(401, **{"WWW-Authenticate": 'Bearer error="invalid_token"'})
                return
            if request["method"] == "tools/call":
                result = {"content": [{"type": "text", "text": "fixture tool answered"}]}
            elif request["method"] == "server/discover":
                result = {"supportedVersions": ["2026-07-28"], "capabilities": {"tools": {}}}
            elif request["method"] == "tools/list":
                result = {"tools": [{"name": "working_tool", "inputSchema": {"type": "object"}}], "ttlMs": 60000}
            else:
                assert request["method"] == "subscriptions/listen"
                # A one-shot CLI can close its catalog as soon as tools/list finishes.
                try:
                    self.mcp_reply(405)
                except (BrokenPipeError, ConnectionResetError):
                    pass
                return
            result["resultType"] = "complete"
            self.mcp_reply(200, json.dumps({"jsonrpc": "2.0", "id": request["id"], "result": result}).encode())
            return
        if self.path == "/hangup":
            if self.headers.get("Authorization") == "Bearer other-session-access":
                other_login_requested.set()
                self.rfile.read(int(self.headers["Content-Length"]))
                self.mcp_reply(200, b"{}")
                return
            self.rfile.read(int(self.headers["Content-Length"]))
            if self.headers.get("Authorization") == "Bearer callback-access":
                if refuse_new_login.is_set():
                    self.mcp_reply(401, **{"WWW-Authenticate": 'Bearer error="invalid_token", error_description="Replacement refused"'})
                    return
                if login_check_hold.is_set():
                    login_check_started.set()
                    assert login_check_release.wait(10)
                    # The client closed this check when the user signed out.
                    try:
                        self.mcp_reply(200, b"{}")
                    except (BrokenPipeError, ConnectionResetError):
                        pass
                else:
                    self.mcp_reply(200, b"{}")
                return
            self.mcp_reply(401, **{"WWW-Authenticate": "Bearer"})
            return
        if self.path == "/mcp-test-revocation":
            form = parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode())
            assert form == {"token": ["retry-private"], "token_type_hint": ["refresh_token"], "client_id": ["fixture"]}
            mcp_revocations.append(form)
            self.mcp_reply(mcp_revocation_status)
            return
        if self.path == "/menu-auth":
            self.rfile.read(int(self.headers["Content-Length"]))
            self.mcp_reply(401, **{"WWW-Authenticate": 'Basic realm="other", Bearer error="invalid_token", error_description="No authorization provided"'})
            return
        if self.path == "/login-wait":
            self.rfile.read(int(self.headers["Content-Length"]))
            login_probe_started.set()
            login_probe_release.wait(10)
            self.close_connection = True
            return
        if self.path == "/mcp-refresh":
            form = parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode())
            if form.get("refresh_token") == ["mcp-refresh-rotated"]:
                assert mcp_reject_saved_access
                self.mcp_reply(200, b'{"token_type":"Bearer","access_token":"renewed-private","refresh_token":"mcp-refresh-final","expires_in":3600}')
                return
            assert form == {"grant_type": ["refresh_token"], "refresh_token": ["mcp-refresh-initial"],
                            "resource": [f"http://127.0.0.1:{port}/mcp/json"], "client_id": ["fixture"]}
            body = {"token_type": "Bearer", "access_token": "fixture-private",
                    "refresh_token": "mcp-refresh-rotated", "expires_in": 3600}
            self.mcp_reply(200, json.dumps(body).encode())
            return
        if self.path == "/revoke":
            form = parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode())
            assert form["client_id"] == ["gx-fixture"]
            revoked_tokens.append((form["token_type_hint"][0], form["token"][0]))
            session_file = Path(gateway_env["GX_HOME"]) / "vercel-auth.json"
            if session_file.exists():
                live = json.loads(session_file.read_text())
                assert form["token"][0] not in (live["access_token"], live["refresh_token"])
            self.mcp_reply(revoke_status, b"")
            return
        if self.path in ("/device", "/token"):
            form = parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode())
            assert form["client_id"] == ["gx-fixture"]
            if self.path == "/device":
                assert form["scope"] == ["openid offline_access"]
                body = dict(user_code="ABCD-EFGH", device_code="device-fixture", interval=1, expires_in=30,
                            verification_uri="http://"+self.headers["Host"]+"/verify")
            else:
                if form["grant_type"] == ["refresh_token"]:
                    if form["refresh_token"][0].startswith("signin-"):
                        token = form["refresh_token"][0]
                        signin_refreshes.append(token)
                        if token == "signin-invalid":
                            self.mcp_reply(400, b'{"error":"invalid_grant"}')
                        else:
                            self.mcp_reply(200, b'{"access_token":"signin-refreshed","token_type":"Bearer","expires_in":3600}')
                        return
                    assert form["refresh_token"] == ["refresh-fixture"]
                else:
                    assert form["device_code"] == ["device-fixture"]
                    assert form["grant_type"] == ["urn:ietf:params:oauth:grant-type:device_code"]
                access = "team-grant" if team_step_up else "device-native"
                body = dict(access_token="denied-team-grant" if team_grant_limited else access, refresh_token="refresh-fixture", expires_in=3600, token_type="Bearer")
            self.mcp_reply(200,json.dumps(body).encode())
            return
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        offered = [tool.get("function", tool).get("name") for tool in request.get("tools", []) if isinstance(tool, dict)]
        if offered == ["permission_decision"]:
            if "editor-review-refusal.txt" in json.dumps(request):
                reviews.append(request)
                self.mcp_reply(400, b'{"error":{"message":"private-refusal-body"}}')
                return
            if "spent-review-prompt.txt" in json.dumps(request):
                repeated = any("spent-review-prompt.txt" in json.dumps(r) for r in reviews)
                reviews.append(request)
                if repeated:
                    self.mcp_reply(429, b'{"error":{"message":"private-review-body"}}', **{"Retry-After": "30"})
                else:
                    self.mcp_reply(503, b"")
                return
            if "retry-review-trace.txt" in json.dumps(request) and not any("retry-review-trace.txt" in json.dumps(r) for r in reviews):
                reviews.append(request)
                self.mcp_reply(503, b"")
                return
            reviews.append(request)
            args = {"decision": "clear", "rationale": "Fixture-approved test command."}
            if "review-unavailable-fixture.txt" in json.dumps(request):
                args = {}
            if "hold-review-trace.txt" in json.dumps(request):
                args = {"decision": "caution", "category": "system_harm", "evidence": "planted review marker",
                        "rationale": "Preserve the existing file. TOKEN=should-never-appear"}
            name = "permission_decision"
            if self.path == "/v4/ai/language-model":
                frames = [{"type": "tool-call", "toolCallId": "review", "toolName": name, "input": args},
                          {"type": "finish", "finishReason": {"unified": "tool-calls"}}]
            elif self.path.endswith("/responses"):
                call = {"type": "function_call", "call_id": "review", "name": name, "arguments": json.dumps(args)}
                frames = [{"type": "response.output_item.added", "output_index": 0,
                           "item": dict(call, arguments="")},
                          {"type": "response.completed", "response": {"status": "completed", "output": [call]}}]
            else:
                call = {"index": 0, "id": "review", "type": "function",
                        "function": {"name": name, "arguments": json.dumps(args)}}
                frames = [{"choices": [{"delta": {"tool_calls": [call]}, "finish_reason": "tool_calls"}]}]
            body = "".join("data: " + json.dumps(frame) + "\n\n" for frame in frames)
            self.mcp_reply(200, body.encode(), "text/event-stream")
            return
        # Return an unusable title in workflows that assert the derived session title.
        if "Generate a short title for a conversation" in json.dumps(request) and not request.get("tools"):
            if "Hold the generated title until the reply finishes." in json.dumps(request):
                late_title_started.set()
                assert late_title_release.wait(10)
                self.mcp_reply(200,b'data: {"type":"text-delta","delta":"Late interactive title"}\n\ndata: {"type":"finish","finishReason":{"unified":"stop"}}\n\n',"text/event-stream")
                return
            self.mcp_reply(403,b"")
            if "Read the fixture for the title trace." in json.dumps(request):
                title_trace_refused.set()
            return
        if self.path == "/v4/ai/language-model":
            if self.headers.get("Authorization") == "Bearer other-fixture":
                other_requests.append(request["prompt"])
                other_choices.append(request["toolChoice"]["type"])
                frames = other_replies.pop(0)
                if frames is release_midline:
                    self.send_response(200)
                    self.send_header("Content-Type", "text/event-stream")
                    self.end_headers()
                    self.wfile.write(b'data: {"type":"text-delta","delta":"Streaming **bold** run and two more"}\n\n')
                    self.wfile.flush()
                    release_midline.wait(15)
                    self.close_connection = True
                    return
                if callable(frames):
                    frames = frames()
                if frames is None:
                    return
                if isinstance(frames,tuple) and isinstance(frames[0],threading.Event):
                    gate, initial, finish = frames
                    start = "".join("data: "+json.dumps(event)+"\n\n" for event in initial).encode()
                    tail = finish if isinstance(finish,list) else [finish]
                    rest = "".join("data: "+json.dumps(event)+"\n\n" for event in tail).encode()
                    self.send_response(200)
                    self.send_header("Content-Type","text/event-stream")
                    self.send_header("Content-Length",str(len(start)+len(rest)))
                    self.end_headers()
                    self.wfile.write(start)
                    self.wfile.flush()
                    assert gate.wait(15)
                    if finish is None:
                        self.close_connection = True
                        return
                    self.wfile.write(rest)
                    return
                if isinstance(frames,tuple):
                    status, body, *headers = frames
                    self.mcp_reply(status,json.dumps(body).encode(), **(headers[0] if headers else {}))
                    return
                self.mcp_reply(200, "".join("data: "+json.dumps(frame)+"\n\n" for frame in frames).encode(), "text/event-stream")
                return
            if self.headers.get("Authorization") == "Bearer termination-fixture":
                termination_requests.append(request["prompt"])
                bodies = [
                    b'data: {"type":"text-delta","delta":"Partial answer."}\n\n',
                    b'data: [DONE]\n\n',
                    b'data: {"type":"tool-call","toolCallId":"discard","toolName":"write_file","input":{"path":"discarded-finish.txt","content":"discard"}}\n\ndata: {"type":"finish","finishReason":{"unified":"","raw":"provider_error"}}\n\n',
                    b'data: {"type":"text-delta","delta":"Replacement answer."}\n\ndata: {"type":"finish","finishReason":{"unified":"stop"}}\n\n',
                ]
                self.mcp_reply(200, bodies[len(termination_requests)-1], "text/event-stream")
                return
            if self.headers.get("Authorization") == "Bearer warming-fixture":
                warming_requests.append((request, self.headers.get("x-session-affinity")))
                ping = request.get("maxOutputTokens") == 1
                frames = [] if ping else [{"type": "text-delta", "delta": "Session continued."}]
                frames.append({"type": "finish", "finishReason": {"unified": "length" if ping else "stop"},
                               "usage": {"inputTokens": {"total": 99, "cacheRead": 0, "cacheWrite": 92},
                                         "outputTokens": {"total": 1}}})
                reply = "".join("data: " + json.dumps(f) + "\n\n" for f in frames)
                self.mcp_reply(200, reply.encode(), "text/event-stream")
                return
            if self.headers.get("Authorization") == "Bearer checkpoint-fixture":
                checkpoint_requests.append(request)
                frame = {"type": "text-delta", "delta": "Session continued."}
                if request.get("providerOptions", {}).get("openai", {}).get("compactionTrigger"):
                    frame = {"type": "custom", "kind": "openai.compaction", "providerMetadata": {"openai": {"itemId": "scheduled-cmp"}}}
                frames = [frame, {"type": "finish", "finishReason": {"unified": "stop"}}]
                last = request["prompt"][-1]
                if last["role"] == "user" and last["content"] == [{"type":"text","text":"Switch to the context-test branch."}]:
                    frames = [{"type":"tool-call","toolCallId":"change_branch","toolName":"shell",
                               "input":{"command":"git switch -c context-test"}},
                              {"type":"finish","finishReason":{"unified":"tool-calls"}}]
                if self.headers.get("ai-language-model-id") == "anthropic/claude-fable-5.2":
                    frames[:0] = [{"type": "reasoning-start", "id": "r"},
                                  {"type": "reasoning-delta", "id": "r", "delta": "Checking."},
                                  {"type": "reasoning-end", "id": "r", "providerMetadata": {"anthropic": {"signature": "checkpoint-sig"}}}]
                self.mcp_reply(200, "".join("data: " + json.dumps(f) + "\n\n" for f in frames).encode(), "text/event-stream")
                return
            if self.headers.get("Authorization") == "Bearer search-fixture":
                hosted_search_requests.append(request)
                reply = [{"type":"text-delta", "delta":"See [release notes](https://example.com/release)."},
                         {"type":"finish", "finishReason":{"unified":"stop"}}]
                if len(hosted_search_requests) == 1:
                    reply = [{"type":"tool-call", "toolCallId":"direct_search", "toolName":"exa_search",
                              "input":{"query":"release notes","include_domains":["github.com"]}},
                             {"type":"tool-result", "toolCallId":"direct_search",
                              "result":{"results":[{"title":"Release notes", "url":"https://example.com/release"}]}},
                             {"type":"finish", "finishReason":{"unified":"tool-calls"}}]
                    if "Search from the toolbox." in json.dumps(request["prompt"]):
                        reply = [{"type":"tool-call", "toolCallId":"toolbox_search", "toolName":"toolbox",
                                  "input":{"run":"web_search","arguments":{"query":"fixture releases"}}},
                                 {"type":"finish","finishReason":{"unified":"tool-calls"}}]
                    if "Use conflicting domain filters." in json.dumps(request["prompt"]):
                        reply = [{"type":"tool-call","toolCallId":"filter","toolName":"toolbox",
                                  "input":{"run":"web_search","arguments":{"query":"tea","allowed_domains":["one"],"blocked_domains":["two"]}}},
                                 {"type":"finish","finishReason":{"unified":"tool-calls"}}]
                    if "Show two provider messages." in json.dumps(request["prompt"]):
                        reply = [{"type":"response-metadata","id":"resp_fixture","modelId":"native-model"},
                                 {"type":"text-start","id":"A","providerMetadata":{"openai":{"itemId":"item-A","phase":"commentary"},
                                  "gateway":{"generationId":"gen_01ARZ3NDEKTSV4RRFFQ69G5FAV"}}},
                                 {"type":"text-delta","id":"A","delta":"Checking sources."},{"type":"text-end","id":"A"},
                                 {"type":"reasoning-start","id":"r","providerMetadata":{"anthropic":{"id":"private-replay-id"}}},
                                 {"type":"reasoning-end","id":"r","providerMetadata":{"anthropic":{"signature":"private-replay-signature"}}},
                                 {"type":"text-start","id":"B","providerMetadata":{"openai":{"itemId":"item-B","phase":"final_answer"}}},
                                 {"type":"text-delta","id":"B","delta":"Found the answer."},{"type":"text-end","id":"B"},
                                 {"type":"finish","finishReason":{"unified":"stop"}}]
                    if "Receive preliminary search results." in json.dumps(request["prompt"]):
                        reply.insert(1,{"type":"tool-result","toolCallId":"direct_search","preliminary":True,"result":{"partial":"PRELIMINARY_ONLY"}})
                    if "Receive a duplicate write batch." in json.dumps(request["prompt"]):
                        call={"type":"tool-call","toolCallId":"duplicate","toolName":"write_file",
                              "input":{"path":"duplicate-side-effect.txt","content":"duplicate"}}
                        second=dict(call,input={"path":"second-side-effect.txt","content":"second"})
                        reply=[]
                        for source, item in (("first",call),("second",second)):
                            reply.extend([{"type":"tool-input-start","id":source,"toolName":"write_file",
                                           "providerMetadata":{"vertex":{"thoughtSignature":source}}},
                                          {"type":"tool-input-delta","id":source,"delta":json.dumps(item["input"],sort_keys=True)},
                                          {"type":"tool-input-end","id":source}])
                        reply.extend([call,second,{"type":"finish","finishReason":{"unified":"tool-calls"}}])
                    if "Search the large fixture." in json.dumps(request["prompt"]):
                        reply[1]["result"] = {"results":["release " * 4000 + "final-fixture-entry"]}
                    if "Search and fetch pages." in json.dumps(request["prompt"]):
                        reply[1]["result"] = {"results":["release " * 4000 + "final-fixture-entry"]}
                        reply[-1:-1] = [{"type":"tool-call","toolCallId":"bad_page","toolName":"web_fetch",
                                         "input":{"url":"https://user:fixture-secret@/docs"}},
                                        {"type":"tool-call","toolCallId":"denied_page","toolName":"web_fetch",
                                         "input":{"url":"https://example.org/policies/updates"}}]
                elif len(hosted_search_requests) == 2 and "Search and fetch pages." in json.dumps(request["prompt"]):
                    handle = re.search(r"result-[0-9a-f]{64}\.txt", json.dumps(request["prompt"]))[0]
                    reply = [{"type":"tool-call","toolCallId":"saved_search","toolName":"read_tool_result",
                              "input":{"handle":handle,"query":'"results"'}},
                             {"type":"finish","finishReason":{"unified":"tool-calls"}}]
                elif request["prompt"][-1]["role"] == "user" and "Read the saved range." in json.dumps(request["prompt"][-1]):
                    preview = next(part["output"]["value"] for msg in request["prompt"]
                                   if isinstance(msg["content"], list) for part in msg["content"]
                                   if part.get("type") == "tool-result" and part["toolCallId"] == "direct_search")
                    handle = re.search(r"<tool_result_handle>(result-[0-9a-f]+\.txt)</tool_result_handle>", preview)[1]
                    size = int(re.search(r'stored_bytes="(\d+)"', preview)[1])
                    reply = [{"type":"tool-call", "toolCallId":"recall_range", "toolName":"read_tool_result",
                              "input":{"handle":handle,"start_byte":size-35,"byte_count":36}},
                             {"type":"finish", "finishReason":{"unified":"tool-calls"}}]
                if len(hosted_search_requests) == 1 and "Show the streaming target." in json.dumps(request["prompt"]):
                    def wire(frame):
                        return ("data: "+json.dumps(frame)+"\n\n").encode()
                    start = wire({"type":"tool-input-start","id":"preview","toolName":"toolbox"})
                    run = wire({"type":"tool-input-delta","id":"preview","delta":'{"run":"web_fetch","arguments":{'})
                    target = wire({"type":"tool-input-delta","id":"preview","delta":'"url":"https://user:fixture-secret@docs.example.org/topic"'})
                    rest = b"".join(map(wire,[{"type":"tool-input-delta","id":"preview","delta":"}}"},
                                              {"type":"tool-input-end","id":"preview"},
                                              {"type":"tool-call","toolName":"toolbox","toolCallId":"preview"},
                                              {"type":"finish","finishReason":{"unified":"tool-calls"}}]))
                    self.send_response(200)
                    self.send_header("Content-Type","text/event-stream")
                    self.send_header("Content-Length",str(len(start+run+target+rest)))
                    self.end_headers()
                    self.wfile.write(start+run)
                    self.wfile.flush()
                    assert preview_target.wait(15)
                    self.wfile.write(target)
                    self.wfile.flush()
                    assert preview_finish.wait(15)
                    self.wfile.write(rest)
                    return
                self.mcp_reply(200, "".join("data: "+json.dumps(frame)+"\n\n" for frame in reply).encode(), "text/event-stream")
                return
            if self.headers.get("Authorization") in ("Bearer ultra-fixture", "Bearer partner-fixture"):
                ultrafast_requests.append(request)
                speed_models.append(self.headers.get("ai-language-model-id"))
                reply = [{"type":"text-delta","delta":"Fixture speed reply."},{"type":"finish","finishReason":{"unified":"stop"}}]
                if speed_round:
                    last = json.dumps(request["prompt"][-1])
                    if f"Ask the named reviewer for round {speed_round}." in last and request["prompt"][-1]["role"] == "user":
                        msg = {"action":"message","agent":"reviewer","message":f"speed review round {speed_round}"}
                        if speed_round == 1:
                            msg["instructions"] = "Follow ULTRA_REVIEWER_RULES."
                        reply = [{"type":"tool-call","toolCallId":f"speed-{speed_round}","toolName":"subagent","input":{"request":msg}},
                                 {"type":"finish","finishReason":{"unified":"tool-calls"}}]
                    elif f"speed review round {speed_round}" in last and request["prompt"][-1]["role"] == "user":
                        speed_children.append(request)
                        reply[0]["delta"] = f"ULTRA_CHILD_{speed_round}"
                    else:
                        reply[0]["delta"] = "ULTRA_PARENT" if request["prompt"][-1]["role"] == "tool" else "ULTRA_REPORT"
                elif "Hold the request while I change speed." in json.dumps(request["prompt"][-1]):
                    assert speed_shortcut_release.wait(15)
                    reply = [{"type":"tool-call","toolCallId":"speed_read","toolName":"read_file","input":{"path":"speed.txt"}},
                             {"type":"finish","finishReason":{"unified":"tool-calls"}}]
                elif "Check downgrade" not in json.dumps(request["prompt"][-1]):
                    reply[-1]["providerMetadata"] = {"gateway":{"serviceTier":"ultrafast"}}
                self.mcp_reply(200,"".join("data: "+json.dumps(frame)+"\n\n" for frame in reply).encode(),"text/event-stream")
                return
            if self.headers.get("Authorization") == "Bearer sibling-credit-fixture":
                frames = sibling_credit_reply(request["prompt"])
                if not frames:
                    self.mcp_reply(403, b'{"error":{"code":"credit_card_required"}}')
                    return
                reason = "tool-calls" if frames[0]["type"] == "tool-call" else "stop"
                frames.append({"type":"finish","finishReason":{"unified":reason}})
                self.mcp_reply(200, "".join("data: "+json.dumps(f)+"\n\n" for f in frames).encode(), "text/event-stream")
                return
            if self.headers.get("Authorization", "").startswith("Bearer signin-"):
                token = self.headers["Authorization"].removeprefix("Bearer ")
                signin_requests.append((token, self.headers.get("x-vercel-ai-gateway-team"), request["prompt"]))
                if token in ("signin-refreshed","signin-another"):
                    self.mcp_reply(200, b'data: {"type":"text-delta","delta":"Answered after sign-in."}\n\ndata: {"type":"finish","finishReason":{"unified":"stop"}}\n\n', "text/event-stream")
                else:
                    self.mcp_reply(401, json.dumps({"error":{"message":"Expired token "+token}}).encode())
                return
            if self.headers.get("Authorization") == "Bearer repeat-wait":
                prompt = request["prompt"]
                last = json.dumps(prompt[-1])
                if "You are the subagent" in json.dumps(prompt[0]):
                    repeat_wait_calls.append(prompt)
                    if len(repeat_wait_calls) <= 2:
                        self.mcp_reply(400, b'{"error":{"message":"unsupported parameter"}}')
                        return
                    frames = [{"type":"text-delta","delta":"Repeated rejection recovered."}]
                else:
                    msg = ""
                    if "Start repeat reviewer" in last:
                        msg = "Check the repeat rejection"
                    elif "waits for a follow-up" in last:
                        msg = "First parent retry note"
                    elif "waits for the user (The provider rejected this request)" in last and not repeat_wait_feedback.is_set():
                        msg = "Second parent retry note"
                    if msg:
                        frames = [{"type":"tool-call","toolCallId":"feedback-"+msg.split()[0],
                                   "toolName":"subagent","input":{"request":{"action":"message","agent":"reviewer","message":msg}}}]
                    else:
                        if prompt[-1]["role"] == "tool" and "feedback-Second" in last:
                            repeat_wait_feedback.set()
                        frames = [{"type":"text-delta","delta":"Parent finished."}]
                reason = "tool-calls" if frames[0]["type"] == "tool-call" else "stop"
                frames.append({"type":"finish","finishReason":{"unified":reason}})
                self.mcp_reply(200, "".join("data: "+json.dumps(f)+"\n\n" for f in frames).encode(), "text/event-stream")
                return
            signed_in_reviewer = rejection_login.is_set() and self.headers.get("Authorization") == "Bearer device-native"
            if self.headers.get("Authorization") == "Bearer rejected-fixture" or signed_in_reviewer:
                prompt = request["prompt"]
                model = self.headers["ai-language-model-id"]
                if not request.get("tools"):
                    self.mcp_reply(200, b'data: {"type":"text-delta","delta":"The reviewer completed the earlier request."}\n\ndata: {"type":"finish","finishReason":{"unified":"stop"}}\n\n', "text/event-stream")
                    return
                if "Check the oversized root request" in json.dumps(prompt[-1]):
                    oversized_root_requests.append(prompt)
                    self.mcp_reply(400, b'{"error":{"code":"context_length_exceeded","message":"maximum context length exceeded"}}')
                    return
                if "Reject my root request" in json.dumps(prompt[-1]) and "You are the subagent" not in json.dumps(prompt[0]):
                    rejected_root_calls.append(prompt)
                    if len(rejected_root_calls) == 3:
                        self.mcp_reply(403,b'{"error":{"type":"no_providers_available","message":"Your team has restricted access to this provider.","param":{"name":"RestrictedProvidersError"}}}')
                        return
                    if len(rejected_root_calls) != 2:
                        self.mcp_reply(400,b'{"error":{"message":"unsupported parameter"}}')
                        return
                    self.mcp_reply(200,b'data: {"type":"text-delta","delta":"Root recovered."}\n\ndata: {"type":"finish","finishReason":{"unified":"stop"}}\n\n',"text/event-stream")
                    return
                if "You are the subagent" in json.dumps(prompt[0]):
                    if "Review the filtered reply" in json.dumps(prompt[-1]):
                        filtered_child_requests.append(prompt)
                        if len(filtered_child_requests) <= 4:
                            self.mcp_reply(200, b'data: {"type":"finish","finishReason":{"unified":"content-filter"}}\n\n', "text/event-stream")
                            return
                        self.mcp_reply(200, b'data: {"type":"text-delta","delta":"Filtered child recovered."}\n\ndata: {"type":"finish","finishReason":{"unified":"stop"}}\n\n', "text/event-stream")
                        return
                    if "Check the oversized request" in json.dumps(prompt[-1]):
                        oversized_child_requests.append(prompt)
                        if len(oversized_child_requests) <= 2:
                            self.mcp_reply(400, b'{"error":{"code":"context_length_exceeded","message":"maximum context length exceeded"}}')
                            return
                    rejected_child_calls.append((model, prompt))
                    assert release_rejection.wait(12)
                    if len(rejected_child_calls) in (3, 7):
                        assert release_rejected_retry.wait(12)
                    if "Work through the open picker" in json.dumps(prompt[-1]):
                        reviewer_started_during_pick.set()
                        assert release_reviewer_model.wait(20)
                    if not signed_in_reviewer and model == "native-model" and not (reply_to_rejection.is_set() and parent_retry_sent.is_set()):
                        self.mcp_reply(400, b'{"error":{"type":"invalid_request_error","message":"Gateway-executed tool(s) are not available for this team: gateway.exa_search."}}')
                        return
                    answer = "Oversized request recovered." if "Check the oversized request" in json.dumps(prompt[-1]) else "Reviewer recovered."
                    if "revise the request" in json.dumps(prompt[-1]):
                        answer = "Completed the follow-up."
                    frames = [{"type":"text-delta","delta":answer}]
                else:
                    rejected_parent_calls.append((model, prompt))
                    last = json.dumps(prompt[-1])
                    if prompt[-1]["role"] == "user" and "Hold parent during model selection" in last:
                        parent_model_hold.set()
                        assert release_parent_model.wait(20)
                    followup = "waits for a follow-up" in last and reply_to_rejection.is_set()
                    if prompt[-1]["role"] == "user" and ("Start reviewer" in last or followup):
                        if followup:
                            parent_retry_sent.set()
                        msg = "revise the request" if followup else "Review this."
                        if "with a filtered reply" in last:
                            msg = "Review the filtered reply"
                        if "with oversized input" in last:
                            msg = "Check the oversized request"
                        if "during model selection" in last:
                            msg = "Work through the open picker"
                        frames = [{"type":"tool-call","toolCallId":"review-"+str(len(rejected_parent_calls)),
                                   "toolName":"subagent","input":{"request":{"action":"message","agent":"reviewer","message":msg}}}]
                    else:
                        frames = [{"type":"text-delta","delta":"Parent ready."}]
                reason = "tool-calls" if frames[0]["type"] == "tool-call" else "stop"
                frames.append({"type":"finish","finishReason":{"unified":reason}})
                self.mcp_reply(200, "".join("data: "+json.dumps(f)+"\n\n" for f in frames).encode(), "text/event-stream")
                return
            if self.headers.get("Authorization") == "Bearer child-credit-fixture":
                model = self.headers["ai-language-model-id"]
                if "You are the subagent" in json.dumps(request["prompt"][0]):
                    options = (request.get("reasoning"), request.get("providerOptions", {}), request["prompt"])
                    frames = [{"type":"text-delta", "delta":"Child recovered."}]
                    if request["prompt"][-1]["role"] == "tool":
                        child_credit_followups.append(options)
                    else:
                        child_credit_turns.append(model)
                        child_credit_options.append(options)
                        if len(child_credit_turns) == 3:
                            assert release_child_credit.wait(20)
                            frames = [{"type":"tool-call","toolCallId":"child-read","toolName":"read_file",
                                       "input":{"path":"child-speed.txt"}}]
                        if model == child_initial_model or len(child_credit_turns) in (4,6):
                            assert release_child_credit.wait(10)
                            self.mcp_reply(403, b'{"error":{"code":"credit_card_required"}}')
                            return
                else:
                    parent_credit_models.append(model)
                    parent_credit_options.append((request.get("reasoning"), request.get("providerOptions", {})))
                    if "Unsent parent draft" in json.dumps(request["prompt"][-1]):
                        parent_draft_received.set()
                    if len(parent_credit_models) == 1 or request["prompt"][-1]["role"] == "user" and any(phrase in json.dumps(request["prompt"][-1]) for phrase in ("Reopen the saved payer","Deliver the post-switch context","Close the waiting payer")):
                        frames = [{"type":"tool-call", "toolCallId":"delegate-"+str(len(parent_credit_models)), "toolName":"subagent",
                                   "input":{"request":{"action":"message", "agent":"payer", "message":"Run child credit task."}}}]
                    elif (len(child_credit_turns) == 6 and request["prompt"][-1]["role"] == "user"
                          and "waits for the user" in json.dumps(request["prompt"][-1])):
                        frames = [{"type":"tool-call","toolCallId":"busy-parent","toolName":"read_file",
                                   "input":{"path":"parent-read.txt"}}]
                    else:
                        frames = [{"type":"text-delta", "delta":"Parent finished."}]
                reason = "tool-calls" if frames[0]["type"] == "tool-call" else "stop"
                frames.append({"type":"finish", "finishReason":{"unified":reason}})
                self.mcp_reply(200, "".join("data: "+json.dumps(f)+"\n\n" for f in frames).encode(), "text/event-stream")
                return
            if self.headers.get("Authorization") == "Bearer recover-credit-fixture":
                active_model = self.headers.get("ai-language-model-id")
                credit_turns.append((active_model, request["prompt"]))
                if len(credit_turns)==4: credit_release.wait(10)
                if len(credit_turns) == 2 or active_model == "alternate":
                    self.mcp_reply(200, b'data: {"type":"text-delta","delta":"Credit recovery succeeded."}\n\ndata: {"type":"finish","finishReason":{"unified":"stop"}}\n\n', "text/event-stream")
                else:
                    status = {1: 402, 3: 403}.get(len(credit_turns), 429)
                    code = "insufficient_quota" if status == 429 else "credit_card_required"
                    self.mcp_reply(status, json.dumps({"error":{"code":code}}).encode())
                return
            if self.headers.get("Authorization") == "Bearer startup-fixture":
                startup_models.append(self.headers.get("ai-language-model-id"))
                assert request["providerOptions"] == {"gateway":{"caching":"auto"}}
                self.mcp_reply(200, b'data: {"type":"text-delta","delta":"Startup fixture answered."}\n\ndata: {"type":"finish","finishReason":{"unified":"stop"}}\n\n', "text/event-stream")
                return
            assert self.headers.get("ai-language-model-id") == "native-model"
            assert self.headers.get("Authorization") in ("Bearer native-fixture", "Bearer team-grant")
            assert self.headers.get("x-vercel-ai-gateway-team") == ("team_two" if self.headers["Authorization"] == "Bearer team-grant" else None)
            assert request["providerOptions"]["gateway"]["speed"] == "fast"
            last = request["prompt"][-1]
            if last["role"] == "user":
                gateway_attempts.append(request)
                if len(gateway_attempts) == 1:
                    frames = [
                        {"type":"tool-call", "toolCallId":"discard", "toolName":"write_file",
                         "input":{"path":"gateway-discarded.txt","content":"discard"}},
                        {"type":"error", "error":{"code":"provider_error"}},
                        {"type":"finish", "finishReason":{"unified":"error","raw":"gateway_stream_timeout"}},
                    ]
                    wire = "".join("data: " + json.dumps(frame) + "\n\n" for frame in frames)
                    self.mcp_reply(200, wire.encode(), "text/event-stream")
                    return
                if 2 <= len(gateway_attempts) <= 5 or "Exercise filter interruption" in json.dumps(last["content"]):
                    frame = ({"type":"error", "providerError":{"type":"invalid_request_error",
                              "message":"Output blocked by content filtering policy","statusCode":400}}
                             if len(gateway_attempts) % 2 else {"type":"finish","finishReason":{"unified":"content-filter"}})
                    self.mcp_reply(200, ("data: " + json.dumps(frame) + "\n\n").encode(), "text/event-stream")
                    return
                assert any(t["name"] == "read_file" for t in request["tools"])
                event = {"type":"tool-call", "toolCallId":"read-native", "toolName":"read_file",
                         "input":{"path":"gateway-fixture.txt"}}
                reason = "tool-calls"
            else:
                part = last["content"][0]
                assert part["toolCallId"] == "read-native" and "native file contents" in part["output"]["value"]
                event = {"type":"text-delta", "id":"final", "delta":"Read the native fixture."}
                reason = "stop"
            finish = {"type":"finish", "finishReason":{"unified":reason},
                      "providerMetadata":{"gateway":{"routing":{"finalProvider":"token-pass"}}}}
            self.mcp_reply(200, ("data: " + json.dumps(event) + "\n\ndata: " + json.dumps(finish) + "\n\n").encode(), "text/event-stream")
            return
        if self.path.startswith("/mcp/"):
            self.handle_mcp(request)
            return
        message = request.get("messages", [{}])[-1]
        prompt = message.get("content")
        if message.get("role") == "user" and isinstance(prompt, str):
            prompt = prompt.partition("\n\n<fx-context-update>")[0]
        if request.get("tools") and any("reviewer output" in str(m.get("content")) for m in request.get("messages", [])):
            requests.append(request)
            if prompt == resume_note:
                message = request["messages"][-2]
                prompt = message.get("content", "").partition("\n\n<fx-context-update>")[0]
            index = len(steps)
            if prompt == "Ask about the reviewer output.":
                index = 0
            elif message["role"] == "user" and prompt.startswith("Subagent message (untrusted") and "Which reviewer output?" in prompt:
                if not parent_question_received.is_set():
                    parent_question_received.set()
                    release_parent_question.wait(20)
                    self.close_connection = True
                    return
                index = 1
            elif prompt == "Finish the interrupted reviewer task.":
                index = 2
            elif prompt == "Use the long reviewer output." and not child_answer_received.is_set():
                child_answer_received.set()
                release_child_answer.wait(20)
                self.close_connection = True
                return
            self.mcp_reply(200, stream("chat", index), "text/event-stream")
            return
        if request.get("tools") and any(m.get("content") == parallel_prompt or m.get("content") in parallel_tasks.values()
                                        for m in request.get("messages", [])):
            self.mcp_reply(200, parallel_approval_reply(request["messages"][-1]), "text/event-stream")
            return
        if prompt == "Reject the first request for this replacement turn.":
            requests.append(request)
            self.mcp_reply(400, b'{"error":{"message":"replacement declined","type":"invalid_request_error"}}')
            return
        if request.get("tools") and any(m.get("content") in ("Delegate the update check.", "Check the upgrade fixture.", "Request a checker during reload.", "Pause the parent before the checker finishes.")
                                        for m in request.get("messages", [])):
            requests.append(request)
            step = len(steps)
            if prompt in ("Delegate the update check.", "Pause the parent before the checker finishes."):
                step = 0
                answer = ""
            elif prompt == "Request a checker during reload.":
                child_started.set()
                release_child.wait(20)
                step = 0
                answer = ""
            elif prompt == "Check the upgrade fixture.":
                step = 1
                child_started.set()
                release_child.wait(20)
                answer = "UPGRADE_CHILD_RESULT"
            elif any(m.get("content") == "Check the upgrade fixture." for m in request["messages"]):
                answer = "UPGRADE_CHILD_RESULT"
            elif any(m.get("content") == "Pause the parent before the checker finishes." for m in request["messages"]) and request["messages"][-1].get("tool_call_id") == "call0":
                parent_started.set()
                release_parent.wait(20)
                step = 2
                answer = ""
            elif prompt.startswith("Subagent report") or "child_restarting" in prompt:
                report_started.set()
                release_report.wait(20)
                answer = "UPGRADE_REPORT_READ"
            else:
                answer = "UPGRADE_PARENT_DONE"
            self.mcp_reply(200, stream("chat", step, answer), "text/event-stream")
            return
        child_upgrade_prompts = ("Launch resumable checker.", "Wait for resumable checker.", "Run the child marker.")
        if request.get("tools") and any(m.get("content") in child_upgrade_prompts for m in request.get("messages", [])):
            requests.append(request)
            step, answer = len(steps), "WAITING_FOR_CHECKER"
            if prompt in child_upgrade_prompts[:2]:
                step = 0
            elif prompt == child_upgrade_prompts[2]:
                child_started.set()
                release_child.wait(20)
                step = 1
            elif request["messages"][-1].get("tool_call_id") == "call1":
                child_continued.set()
                allow_answer.wait(20)
                if action == "failure":
                    self.mcp_reply(400, b'{"error":{"message":"checker continuation unavailable","type":"invalid_request_error"}}')
                    return
                answer = "CHILD_USED_MARKER"
            elif request["messages"][-1].get("tool_call_id") == "call0" and any(m.get("content") == child_upgrade_prompts[1] for m in request["messages"]):
                step = 2
                parent_started.set()
            elif "CHILD_USED_MARKER" in prompt or "could not continue the turn that the upgrade restart stopped" in prompt:
                answer = "PARENT_RECEIVED_MARKER"
            self.mcp_reply(200, stream("chat", step, answer), "text/event-stream")
            return
        terminal_tasks = ("Delegate terminal input.", "Read two lines in the terminal.")
        if request.get("tools") and any(m.get("content") in terminal_tasks for m in request.get("messages", [])):
            requests.append(request)
            last = request["messages"][-1]
            step = len(steps)
            if prompt in terminal_tasks:
                step = terminal_tasks.index(prompt)
            elif last["role"] == "tool" and last["tool_call_id"] in ("call1", "call2", "call3", "call4"):
                step = 1 + int(last["tool_call_id"][4:])
            self.mcp_reply(200, stream("chat", step), "text/event-stream")
            return
        delegated = ("Check delegated approval.", "Run the same command twice.")
        if request.get("tools") and any(m.get("content") in delegated for m in request.get("messages", [])):
            requests.append(request)
            history = request["messages"]
            step = len(steps)
            if prompt == delegated[0]:
                step = 0
            elif prompt == delegated[1]:
                step = 1
            elif history[-1].get("role") == "tool" and history[-1].get("tool_call_id") == "call1":
                step = 2
            elif isinstance(prompt, str) and prompt.startswith("Subagent report"):
                step = 3
            self.mcp_reply(200, stream("chat", step, "Finished this turn."), "text/event-stream")
            return
        stop_prompts = ("Delegate and follow up.", "Work until interrupted.")
        if request.get("tools") and any(m.get("content") in stop_prompts for m in request.get("messages", [])):
            requests.append(request)
            step = len(steps)
            answer = "Waiting for worker."
            if prompt in stop_prompts:
                step = stop_prompts.index(prompt)
            elif message.get("tool_call_id") == "call0":
                step = 2
            elif message.get("tool_call_id") == "call2":
                step = 3
            elif isinstance(prompt, str) and prompt.startswith("Subagent report"):
                answer = "Worker report received."
            self.mcp_reply(200, stream("chat", step, answer), "text/event-stream")
            return
        gc_prompts = ("GC_MAIN_REQUEST", "GC_PARENT_TASK", "GC_CHILD_TASK")
        if request.get("tools") and any(m.get("content") in gc_prompts for m in request.get("messages", [])):
            requests.append(request)
            step = len(steps)
            answer = "GC_WAITING"
            if prompt in gc_prompts:
                step = gc_prompts.index(prompt)
            elif request["messages"][-1].get("role") == "tool":
                answer = {"call1": "GC_WORKER_PARENT_DONE", "call2": "GC_CHILD_REPORT",
                          "call3": "GC_WORKER_DONE"}.get(request["messages"][-1]["tool_call_id"], answer)
            elif isinstance(prompt, str) and prompt.startswith("Subagent report"):
                if '"agent":"grandchild"' in prompt:
                    step = 3
                elif "GC_WORKER_PARENT_DONE" in prompt:
                    answer = "MainHeardWorker"
                elif "GC_WORKER_DONE" in prompt:
                    answer = "MainSettledWorker"
            self.mcp_reply(200, stream("chat", step, answer), "text/event-stream")
            return
        nested_prompts = ("Launch nested review.", "Lead the nested review.", "Check the nested fixture.")
        if request.get("tools") and any(m.get("content") in nested_prompts for m in request.get("messages", [])):
            requests.append(request)
            if isinstance(prompt, str) and prompt in suspended_requests:
                held, release = suspended_requests[prompt]
                held.set()
                release.wait(15)
                if prompt == "Hold the lead while the user closes it.":
                    self.close_connection = True
                    return
            step = nested_prompts.index(prompt) if prompt in nested_prompts[:2] else len(steps)
            answer = "Nested step finished."
            if prompt == "Continue the helper conversation.":
                answer = "Helper continued."
            elif isinstance(prompt, str) and prompt.startswith("Subagent report"):
                answer = "Lead heard helper." if '"agent":"helper"' in prompt else "Main heard lead."
                if "Lead heard helper." in prompt:
                    answer = "Nested review settled."
            self.mcp_reply(200, stream("chat", step, answer), "text/event-stream")
            return
        ending = None
        if self.path == "/v1/responses":
            model_input = json.dumps(request.get("input", []))
            ending = next((frame for text, frame in codex_recovery_endings.items() if text in model_input), None)
        if ending:
            requests.append(request)
            if len(requests) == 1:
                frames = [
                    {"type": "response.output_text.delta", "delta": "DISCARDED_PREVIEW"},
                    {"type": "response.output_item.added", "output_index": 1, "item": {
                        "type": "function_call", "id": "failed", "call_id": "failed", "name": "write_file",
                        "arguments": json.dumps({"path": "failed-write.txt", "content": "wrong"})}},
                    ending,
                ]
                body = "".join("data: " + json.dumps(frame) + "\n\n" for frame in frames).encode()
            else:
                body = stream("codex", len(steps), "Recovered Codex answer.")
            self.mcp_reply(200, body, "text/event-stream")
            return
        if prompt in ("Check a damaged frame.", "Check a changed response ID.", "Report the served model.", "Report the snapshot."):
            requests.append(request)
            if prompt in ("Check a damaged frame.", "Check a changed response ID.") and len(requests) == 1:
                call = dict(index=0, id="discard", type="function", function=dict(name="write_file", arguments=json.dumps(
                    {"path": "wrong-generation.txt", "content": "unexpected"})))
                frame = json.dumps({"id": "first", "choices": [{"delta": {"tool_calls": [call]}, "finish_reason": "tool_calls"}]})
                tail = "{broken" if prompt == "Check a damaged frame." else json.dumps({"id": "second", "choices": [], "usage": {}})
                body = ("data: " + frame + "\n\ndata: " + tail + "\n\ndata: [DONE]\n\n").encode()
                if prompt == "Check a changed response ID.":
                    first, rest = body.split(b"\n\n", 1)
                    self.send_response(200)
                    self.send_header("Content-Type", "text/event-stream")
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(first + b"\n\n")
                    self.wfile.flush()
                    release_argument_frame.wait(15)
                    self.wfile.write(rest)
                    return
            else:
                served = "FIXTURE-2024-09-01" if prompt == "Report the snapshot." else "other\x1b[2J"
                frame = {"id": "gen-1", "model": served, "choices": [{"delta": {"content": "Identity checked."}, "finish_reason": "stop"}]}
                body = ("data: " + json.dumps(frame) + "\n\ndata: [DONE]\n\n").encode()
            self.mcp_reply(200, body, "text/event-stream")
            return
        if prompt == "Read the reasoning fixture.":
            requests.append(request)
            call = {"index": 0, "type": "function", "id": "functions/read:0", "function": {
                "name": "read_file", "arguments": '{"path":"id-fixture-0.txt"}'}}
            frames = [{"reasoning": "inspect ", "reasoning_content": None, "reasoning_details": [
                {"signature": "opaque-signature", "extra": {"large": 18446744073709551616}}]},
                {"reasoning": "fixture", "reasoning_details": [{"data": "opaque-second"}], "tool_calls": [call]}]
            data = [json.dumps({"choices": [{"delta": delta, "finish_reason": "tool_calls" if i else None}]})
                    for i, delta in enumerate(frames)]
            self.mcp_reply(200, "".join("data: " + x + "\n\n" for x in data + ["[DONE]"]).encode(), "text/event-stream")
            return
        if prompt == "Check the mixed argument batch.":
            requests.append(request)
            inputs = [("list_files", '{"never-log-argument":'), ("read_file", '{"path":"id-fixture-0.txt"}'),
                      ("list_files", '[]'), ("write_file", '{"path":"never-log-argument","path":"duplicate"}')]
            calls = [dict(index=i, id=f"mixed-{i}", type="function", function=dict(name=name, arguments=args))
                     for i, (name, args) in enumerate(inputs)]
            choice = {"delta": {"tool_calls": calls}, "finish_reason": "tool_calls"}
            self.mcp_reply(200, ("data: " + json.dumps({"choices": [choice]}) + "\n\ndata: [DONE]\n\n").encode(), "text/event-stream")
            return
        if prompt == "Check the malformed tool batch.":
            requests.append(request)
            calls = [{"index": 0, "id": "first", "type": "function", "function": {
                "name": "write_file", "arguments": json.dumps({"path": "invalid-batch.txt", "content": "wrong"})}},
                {"index": 1, "id": "second", "type": "function", "function": {"name": "bad name", "arguments": "{}"}}]
            choice = {"delta": {"tool_calls": calls}, "finish_reason": "tool_calls"}
            self.mcp_reply(200, ("data: " + json.dumps({"choices": [choice]}) + "\n\ndata: [DONE]\n\n").encode(), "text/event-stream")
            return
        if prompt in ("Make the first ID fixture edit.", "Repeat the first ID fixture edit.", "Make the second ID fixture edit."):
            requests.append(request)
            old, new = ("two", "three") if prompt == "Make the second ID fixture edit." else ("one", "two")
            args = {"path": "resumed-edit.txt", "old_string": old, "new_string": new}
            self.mcp_reply(200, chat_tool_batch([("edit-id", "edit_file", args)]), "text/event-stream")
            return
        if prompt == "Read the call ID fixtures.":
            requests.append(request)
            calls = []
            for index, source in enumerate(["same", "same", None, "", "x" * 257, "gx_call_1"]):
                call = {"index": index, "type": "function", "function": {"name": "read_file",
                        "arguments": json.dumps({"path": f"id-fixture-{index}.txt"})}}
                if source is not None:
                    call["id"] = source
                calls.append(call)
            choice = {"delta": {"tool_calls": calls}, "finish_reason": "tool_calls"}
            body = ("data: " + json.dumps({"choices": [choice]}) + "\n\ndata: [DONE]\n\n").encode()
            self.mcp_reply(200, body, "text/event-stream")
            return
        if prompt == "Recover the interrupted stream.":
            requests.append(request)
            if len(requests) == 1:
                delta = {"content": "obsolete preview", "tool_calls": [{
                    "index": 0, "id": "discard", "type": "function", "function": {
                        "name": "write_file", "arguments": json.dumps({"path": "discard.txt", "content": "wrong"})}}]}
                body = ("data: " + json.dumps({"choices": [{"delta": delta}]}) + "\n\n").encode()
            else:
                body = stream("chat", len(steps), "Replacement answer.")
            self.mcp_reply(200, body, "text/event-stream")
            return
        if prompt in ("Render a streamed Markdown fixture.", "Resize the active reply."):
            def event(text, finish=None):
                return ("data: " + json.dumps({"choices": [{"delta": {"content": text}, "finish_reason": finish}]}) + "\n\n").encode()
            first = event("# Findings\nStreaming **bo") + event("ld words** and then more")
            final = event(".\n\n| Name | Value |\n|---|---|\n| one | two |\n\n```go\nvar x = 42\n```\n1. [x] verified\n> > quoted\nlazy continuation\n\nDone.", "stop") + b"data: [DONE]\n\n"
            if prompt == "Resize the active reply.":
                first = event("> alpha beta gamma delta epsilon\n\nPartial **un")
                final = event("broken** reply.\n", "stop") + b"data: [DONE]\n\n"
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(first) + len(final)))
            self.end_headers()
            self.wfile.write(first)
            self.wfile.flush()
            release_markdown.wait(15)
            self.wfile.write(final)
            return
        held_prompt = prompt
        if prompt == resume_note:
            held_prompt = next((m["content"] for m in reversed(request["messages"])
                                if m["role"] == "user" and isinstance(m["content"], str) and m["content"] in suspended_requests), None)
        if isinstance(held_prompt, str) and held_prompt in suspended_requests:
            held, release = suspended_requests[held_prompt]
            if not held.is_set():
                held.set()
                release.wait(15)
                if prompt not in ("HANDOFF_PARENT_TASK", "Ask while I view the reviewer.", "Wait while I use the second instance."):
                    self.close_connection = True
                    return
        if self.path == "/v1/responses":
            last_input = json.dumps(request.get("input", [])[-1:])
            if "Stream until interrupted." in last_input:
                prompt = "Stream until interrupted."
            elif "Hold the inline effort turn." in last_input:
                effort_turn_started.set()
                release_effort_turn.wait(15)
                answer = "Held turn used " + request["reasoning"]["effort"]
                self.mcp_reply(200, stream("codex", len(steps), answer), "text/event-stream")
                return
            elif "Report the resumed reasoning effort." in last_input:
                answer = "Received effort " + request["reasoning"]["effort"] + " and tier " + request.get("service_tier", "default")
                self.mcp_reply(200, stream("codex", len(steps), answer), "text/event-stream")
                return
        if prompt in ("Stream until interrupted.", "Cancel the unfinished Markdown."):
            partial = "Streaming now" if prompt == "Stream until interrupted." else "Partial **unfinished"
            frame = ({"type": "response.output_text.delta", "delta": partial} if self.path == "/v1/responses"
                     else {"choices": [{"delta": {"content": partial}}]})
            chunk = ("data: " + json.dumps(frame) + "\n\n").encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(chunk) + 100))
            self.end_headers()
            self.wfile.write(chunk)
            self.wfile.flush()
            gate = stream_interrupted if prompt == "Stream until interrupted." else ask_interrupted
            gate.wait(15)
            self.close_connection = True
            return
        protocol = "codex" if self.path == "/v1/responses" else "chat"
        if request.get("tools") or prompt == "Use the mod profile.":
            requests.append(request)
            if len(requests) == overflow_at:
                error = b'{"error":{"message":"Your input exceeds the context window of this model."}}'
                self.send_response(400)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(error)))
                self.end_headers()
                self.wfile.write(error)
                return
            if (request.get("messages", [{}])[-1].get("role") == "tool" and
                    any(m.get("content") in ("Read the resize fixture.", "Read the sample.") for m in request["messages"])):
                release_ask_reply.wait(15)
            answer = copy_fixture if prompt == "Show copy fixture." else "Session continued."
            if prompt == "Hold the next copy reply.":
                release_copy_reply.wait(15)
                answer = copy_fixture.replace(")\r\n", ")\r\n// new\r\n") + "\nNew reply."
            if prompt == "Resuming from unexpected session interruption." and any(
                    m["content"] == "Test saving a large recovered reply." for m in request.get("messages", [])):
                answer = "failed-snapshot-" * 8192
            if len(requests) == 3 and any(m.get("content") == "Read the instructions twice and summarize."
                                          for m in request.get("messages", [])):
                answer = " \t\r\n"
            # Anchor the compaction scenarios to measured input. The system prompt
            # and tool catalog vary with the host's installed skills.
            measured = None
            if protocol == "chat":
                if len(requests) == 2 and any(m.get("content") in (
                    "Read the file before automatic compaction.", "Read a file before cancelling compaction."
                ) for m in request.get("messages", [])):
                    measured = 4200
                elif len(requests) == 1 and prompt == "Read both files in this turn.":
                    measured = 4000
            index = len(requests) - 1
            # The parent and child can share a fixture connection. Choose
            # handoff replies by conversation, independent of arrival order.
            if "HANDOFF_PARENT_TASK" in suspended_requests:
                if prompt == "HANDOFF_PARENT_TASK":
                    index = 2
                elif "HANDOFF_USER_REQUEST" in str(request["messages"]):
                    index = 4 if request["messages"][-1]["role"] == "tool" else 3
                elif index:
                    index = 1
            body = stream(protocol, index, answer, prompt_tokens=measured)
        elif "Summarize the work in the following archived conversation" in json.dumps(request):
            summary_requests.append(request)
            answer = summary_replies.pop(0) if summary_replies else "Read large.txt and verified its contents."
            if isinstance(answer, tuple):
                held, write_notes, release = answer
                held.set()
                write_notes.wait(15)
                text = "Rules:\nFacts:\nDecisions:\nStatus:\nOpen:"
                frame = ("data: " + json.dumps({"choices": [{"delta": {"content": text}}]}) + "\n\n").encode()
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Content-Length", str(len(frame) + 100))
                self.end_headers()
                self.wfile.write(frame)
                self.wfile.flush()
                release.wait(15)
                self.close_connection = True
                return
            if isinstance(answer, int):
                detail = b"context_length_exceeded" if answer == 400 else b""
                self.send_response(answer)
                self.send_header("Content-Length", str(len(detail)))
                self.end_headers()
                self.wfile.write(detail)
                return
            if answer is None:
                self.send_response(503)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            body = stream(protocol, len(steps), answer)
        else:
            reviews.append(request)
            decision = {"allow": True, "reason": "Fixture-approved test command."}
            if "review-unavailable-fixture.txt" in json.dumps(request):
                decision = {}
            body = stream(protocol, len(steps), json.dumps(decision))
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


try:
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fixture)
except PermissionError:
    server = None
else:
    threading.Thread(target=server.serve_forever, daemon=True).start()
overlay = tmp / "overlay.json"
mapping = {str(root / "cmd/gx/fixture_dns.go"): str(root / "tests/integration/testdata/fixture_dns.go")}
mapping[str(root / "cmd/gx/fixture_google.go")] = str(root / "tests/integration/testdata/fixture_google.go")
if server is None:
    mapping.update({
        str(root / "cmd/gx/fixture_dial.go"): str(root / "tests/integration/testdata/fixture_dial.go"),
        str(root / "internal/mcp/fixture_callback.go"): str(root / "tests/integration/testdata/fixture_callback.go"),
    })
overlay.write_text(json.dumps({"Replace": mapping}))
flags = ["-overlay", str(overlay)]
if os.environ.get("GX_FIXTURE_RACE") == "1":
    flags.append("-race")
    # The fixture waits for each CLI process. Skip the detector's default
    # one-second exit delay across the hundreds of short-lived launches.
    race_options = os.environ.get("GORACE", "").split()
    if not any(option.startswith("atexit_sleep_ms=") for option in race_options):
        os.environ["GORACE"] = " ".join([*race_options, "atexit_sleep_ms=0"])
subprocess.run(["go", "build", "-buildvcs=false", *flags, "-o", binary, "./cmd/gx"], check=True, cwd=root)


def check_key_prompt_hangup():
    state = tmp / "key-hangup"
    state.mkdir()
    (state / "settings.json").write_text('{"experimental":{"google":true}}')
    for args, marker, key_file, lose_stderr in (
        (["login", "vercel", "--api-key"], b"(input hidden): ", "api-key", False),
        (["login", "vercel", "--api-key"], b"(input hidden): ", "api-key", True),
        (["login", "google", "--api-key"], b"(input hidden): ", "gemini-api-key", False),
        (["login"], "  › 1. vercel".encode(), None, False),
    ):
        master, slave = pty.openpty()
        err_master, err_slave = pty.openpty()
        env = dict(os.environ, GX_HOME=str(state), GX_DISABLE_KEYCHAIN="")
        try:
            with subprocess.Popen([binary, *args], env=env,
                                  stdin=slave, stdout=slave, stderr=err_slave, start_new_session=True) as proc:
                try:
                    prompt = b""
                    prompt_fd = err_master if key_file else master
                    while marker not in prompt:
                        assert select.select([prompt_fd], [], [], 5)[0], prompt
                        prompt += os.read(prompt_fd, 4096)
                    if key_file:
                        partial = b"unfinished-fixture-key"
                        os.write(master, partial)
                        masked = b""
                        while len(masked) < len(partial) * len("•".encode()):
                            assert select.select([err_master], [], [], 5)[0], "missing key mask"
                            masked += os.read(err_master, 4096)
                        assert masked == "•".encode() * len(partial)
                    if lose_stderr:
                        os.close(err_master)
                        err_master = None
                        remaining = master
                    else:
                        os.close(master)
                        master = None
                        remaining = err_master
                    assert proc.wait(timeout=5) == 129
                    assert not select.select([remaining], [], [], 0)[0], "extra output after hangup"
                    if key_file:
                        assert not (state / key_file).exists()
                finally:
                    if proc.poll() is None:
                        proc.kill()
        finally:
            for fd in (master, slave, err_master, err_slave):
                if fd is not None:
                    os.close(fd)


if sys.platform.startswith("linux"):
    check_key_prompt_hangup()


def editor_lifecycle():
    workspace = tmp / "editor-workspace"
    workspace.mkdir()
    env = dict(os.environ, GX_HOME=str(tmp / "editor-state"))
    session_id = None
    for method in ("session/new", "session/resume"):
        with subprocess.Popen([binary, "acp", "--provider", "chat", "--model", "fixture", "--ask"],
                              cwd=workspace, env=env, stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE, text=True) as process:
            try:
                def request(name, params):
                    message = dict(jsonrpc="2.0", id=name, method=name, params=params)
                    process.stdin.write(json.dumps(message) + "\n")
                    process.stdin.flush()
                    assert select.select([process.stdout], [], [], 10)[0], name
                    reply = json.loads(process.stdout.readline())
                    assert reply["id"] == name, reply
                    return reply

                init = request("initialize", {"protocolVersion": 1})["result"]
                assert init["protocolVersion"] == 1 and init["agentInfo"]["name"] == "gx", init
                params = {"cwd": str(workspace), "mcpServers": []}
                if session_id:
                    params["sessionId"] = session_id
                reply = request(method, params)
                if method == "session/new":
                    result = reply["result"]
                    assert result["modes"]["currentModeId"] == "ask", result
                    session_id = result["sessionId"]
                    notification = json.loads(process.stdout.readline())
                    assert notification["method"] == "session/update", notification
                    update = notification["params"]["update"]
                    assert update["sessionUpdate"] == "available_commands_update", update
                    assert [cmd["name"] for cmd in update["availableCommands"]] == ["compact"], update
                    assert request("session/set_mode", {"sessionId": session_id, "modeId": "auto"})["result"] is None
                    assert request("session/close", {"sessionId": session_id})["result"] == {}
                else:
                    assert reply["error"] == {"code": -32602, "message": "Session not found"}, reply
            finally:
                process.stdin.close()
            assert process.wait(timeout=10) == 0


editor_lifecycle()


def plain_file_links(output):
    return re.sub(rb"\x1b\]8;;file://[^\x1b]*\x1b\\([^\x1b]*)\x1b\]8;;\x1b\\", rb"\1", output)


def serve_fixture_pipe(request_read, reply_write):
    class PipeFixture(Fixture):
        def setup(self):
            self.rfile = os.fdopen(request_read, "rb")
            self.wfile = os.fdopen(reply_write, "wb", buffering=0)
    PipeFixture(None, ("localhost", 0), None)


@contextmanager
def editor_process(workspace, state, port, *, global_flags=(), capabilities=None, initialize_meta=None, file_limit=None, extra_env=None, provider="chat", model="fixture"):
    fixture_home = tmp / "editor-home"
    fixture_home.mkdir(exist_ok=True)
    env = dict(os.environ, HOME=str(fixture_home), GX_HOME=str(state), GX_API_KEY="fixture",
               GX_BASE_URL=f"http://127.0.0.1:{port}/v1")
    if extra_env:
        env.update(extra_env)
    child_fds = ()
    if not server:
        reader, write_request = os.pipe()
        read_reply, writer = os.pipe()
        child_fds = (read_reply, write_request)
        env.update(GX_FIXTURE_READ=str(read_reply), GX_FIXTURE_WRITE=str(write_request))
        threading.Thread(target=serve_fixture_pipe, args=(reader, writer), daemon=True).start()
    try:
        command = [binary, *global_flags, "acp", "--provider", provider, "--model", model]
        if file_limit:
            # Constrain only the child process. Pipes carrying provider and ACP traffic stay unrestricted.
            command = [sys.executable, "-c",
                       "import os,resource,signal,sys; limit=int(sys.argv[1]); "
                       "resource.setrlimit(resource.RLIMIT_FSIZE,(limit,limit)); "
                       "signal.signal(signal.SIGXFSZ,signal.SIG_IGN); os.execv(sys.argv[2],sys.argv[2:])",
                       str(file_limit), *command]
        proc = subprocess.Popen(command,
                                cwd=workspace, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                pass_fds=child_fds, bufsize=0)
    finally:
        for fd in child_fds:
            os.close(fd)

    def send(method, params, request_id=None):
        msg = dict(jsonrpc="2.0", method=method, params=params)
        if request_id is not None:
            msg["id"] = request_id
        proc.stdin.write((json.dumps(msg) + "\n").encode())

    def receive(request_id, permission=None, on_update=None, elicitation=None, on_completion=None):
        updates = []
        deadline = time.monotonic() + 10
        while select.select([proc.stdout], [], [], max(0, deadline - time.monotonic()))[0]:
            msg = json.loads(proc.stdout.readline())
            if msg.get("method") == "elicitation/complete":
                assert on_completion is not None, msg
                on_completion(msg["params"])
                continue
            if msg.get("method") == "elicitation/create":
                assert elicitation is not None, msg
                result = elicitation(msg["params"])
                proc.stdin.write((json.dumps({"jsonrpc": "2.0", "id": msg["id"], "result": result}) + "\n").encode())
                continue
            if msg.get("method") == "session/request_permission":
                assert permission is not None, msg
                decision = permission(msg["params"], updates)
                reply = {"jsonrpc": "2.0", "id": msg["id"], **decision}
                proc.stdin.write((json.dumps(reply) + "\n").encode())
                continue
            if msg.get("id") == request_id:
                return msg, updates
            if msg.get("method") == "session/update":
                updates.append(msg["params"]["update"])
                if on_update:
                    on_update(updates[-1])
        raise AssertionError((request_id, updates))

    try:
        send("initialize", {"protocolVersion": 1, "clientCapabilities": capabilities or {},
                            "_meta": initialize_meta or {}}, 1)
        init = receive(1)[0]["result"]
        assert init["agentCapabilities"]["sessionCapabilities"]["systemPrompt"] == {}
        yield proc, send, receive
    finally:
        proc.stdin.close()
        try:
            proc.wait(timeout=5)
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait()
            proc.stdout.close()


def editor_embedded_modes():
    work = tmp / "embedded-mode-work"
    work.mkdir()
    state = tmp / "embedded-mode-state"
    state.mkdir()
    saved = state / "permission-mode"
    saved.write_text("auto\n")
    for flags, initial, next_mode in [((), "auto", "ask"), (("--full-access",), "full-access", "full-access")]:
        with editor_process(work, state, server.server_port if server else 80, global_flags=flags,
                            initialize_meta={"fx": {"terminal": False}}) as (_, send, receive):
            send("session/new", {"cwd": str(work)}, "first")
            first = receive("first")[0]["result"]
            assert first["modes"]["currentModeId"] == initial, first
            send("session/set_mode", {"sessionId": first["sessionId"], "modeId": "ask"}, "mode")
            assert receive("mode")[0]["result"] is None
            send("session/new", {"cwd": str(work)}, "second")
            second = receive("second")[0]["result"]
            assert second["modes"]["currentModeId"] == next_mode, second
            assert saved.read_text() == "auto\n"


def editor_shell_progress():
    workspace = tmp / "editor-shell-progress"
    workspace.mkdir()
    gate = "while [ ! -f {} ]; do sleep 0.02; done"
    command = "; ".join([r"printf 'A\320'", gate.format("first"), r"printf 'B\360\237' >&2",
                         gate.format("second"), r"printf '\257C'", gate.format("third"),
                         r"printf '\230\200\377' >&2", gate.format("fourth"), r"printf '\342\202'"])
    steps[:] = [("shell", {"command": command, "yield_time_ms": 30000, "timeout_ms": 8000}),
                ("shell", {"command": gate.format("after") + "; printf late; touch ended", "yield_time_ms": 0})]
    requests.clear()
    with editor_process(workspace, tmp / "progress-state", server.server_port if server else 80) as (_, send, receive):
        send("session/new", {"cwd": str(workspace)}, "new")
        sid = receive("new")[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "full-access"}, "mode")
        receive("mode")
        seen = ""
        gates = {"A": "first", "AB": "second", "ABЯC": "third", r"ABЯC😀\xff": "fourth"}

        def observe(update):
            nonlocal seen
            if update.get("toolCallId") == "call0" and "status" not in update:
                seen += update["content"][0]["content"]["text"]
                if seen in gates:
                    (workspace / gates[seen]).touch()

        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Watch the command."}]}, "prompt")
        reply, updates = receive("prompt", on_update=observe)
        assert reply["result"]["stopReason"] == "end_turn", reply
        assert seen == r"ABЯC😀\xff\xe2\x82", seen
        assert [u for u in updates if u.get("toolCallId") == "call0"][-1]["status"] == "completed"
        (workspace / "after").touch()
        deadline = time.monotonic() + 5
        while not (workspace / "ended").exists() and time.monotonic() < deadline:
            time.sleep(0.02)
        assert (workspace / "ended").exists()
        send("session/set_mode", {"sessionId": sid, "modeId": "ask"}, "barrier")
        _, updates = receive("barrier")
        assert all(u.get("toolCallId") != "call1" for u in updates), updates


def editor_shell_results():
    workspace = tmp / "editor-command-result"
    workspace.mkdir()
    command = "printf abc; printf xy >&2; exit 7"
    continued = r"printf 'first\320'; while [ ! -f release ]; do sleep 0.02; done; printf '\257last'"

    def poll(request):
        start = next(m for m in request["messages"] if m.get("tool_call_id") == "call1")
        job = json.loads(start["content"])
        assert job["state"] == "running", job
        (workspace / "release").touch()
        return {"action": "interact", "session_id": job["session_id"], "yield_time_ms": 5000}

    steps[:] = [("shell", {"command": command}), ("shell", {"command": continued, "yield_time_ms": 5}),
                ("shell", poll)]
    requests.clear()
    with editor_process(workspace, tmp / "command-result-state", server.server_port if server else 80) as (_, send, receive):
        send("session/new", {"cwd": str(workspace)}, "new")
        sid = receive("new")[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "full-access"}, "mode")
        assert "result" in receive("mode")[0]
        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Run the command."}]}, "prompt")
        reply, updates = receive("prompt")
        assert reply["result"]["stopReason"] == "end_turn", reply
        card = next(u for u in updates if u.get("toolCallId") == "call0" and u.get("status") in ("completed", "failed"))
        meta = card["command_result"].copy()
        assert meta.pop("duration_ms") >= 0
        assert meta == dict(kind="command", command=command, cwd=str(workspace), exit_code=7, signal=None,
                            timed_out=False, stdout_bytes=3, stderr_bytes=2, truncated=False,
                            output_file=None, stdout_file=None, stderr_file=None), meta
        model_result = json.loads(next(m["content"] for m in requests[-1]["messages"] if m.get("tool_call_id") == "call0"))
        assert model_result["output_delta"] in ("abcxy", "xyabc"), model_result
        launch, finish = [next(u for u in updates if u.get("toolCallId") == cid and u.get("status") in ("completed", "failed"))
                          for cid in ("call1", "call2")]
        progress = [u for u in updates if u.get("toolCallId") == "call1" and "status" not in u]
        assert "".join(u["content"][0]["content"]["text"] for u in progress) == "firstЯlast", progress
        assert updates.index(progress[-1]) > updates.index(launch)
        assert "command_result" not in launch, launch
        assert finish["status"] == "completed" and finish["command_result"]["command"] == continued, finish
        assert finish["command_result"]["stdout_bytes"] == 11 and finish["command_result"]["exit_code"] == 0, finish
        assert card["status"] == "failed"
        assert card["content"][0]["content"]["text"].endswith(model_result["output_delta"]), card
        send("session/load", {"cwd": str(workspace), "sessionId": sid}, "load")
        reply, updates = receive("load")
        assert "result" in reply, reply
        replay = next(u for u in updates if u.get("toolCallId") == "call0" and u.get("status") in ("completed", "failed"))
        assert replay["content"] == card["content"] and replay["status"] == card["status"], replay


def editor_permission_grants():
    workspace = tmp / "permission-workspace"
    workspace.mkdir()
    target = tmp / "permission-external" / "approved.txt"
    target.parent.mkdir()
    port = server.server_port if server else 80
    with editor_process(workspace, tmp / "permission-state", port) as (_, send, receive):
        cases = [
            ("first", "reject_once", None), ("second", "cancelled", None),
            ("third", "allow_once", "third"), ("fourth", "allow_always", "fourth"),
            ("fifth", None, "fifth"), ("sixth", "reject_once", "fifth"),
            ("seventh", "error", "fifth"), ("eighth", "unknown", "fifth"),
            ("ninth", "mode-change", "fifth"),
        ]
        for i, (content, choice, expected) in enumerate(cases):
            if i in (0, 5):
                send("session/new", {"cwd": str(workspace)}, "new")
                sid = receive("new")[0]["result"]["sessionId"]
                send("session/set_mode", {"sessionId": sid, "modeId": "ask"}, "mode")
                assert "result" in receive("mode")[0]
            count = 0

            def select_option(params, updates):
                nonlocal count
                count += 1
                card = params["toolCall"]
                pending = next(u for u in updates if u.get("toolCallId") == card["toolCallId"])
                assert pending["status"] == card["status"] == "pending"
                assert pending["rawInput"] == card["rawInput"] == steps[0][1]
                assert params["sessionId"] == sid and card["name"] == "write_file" and card["kind"] == "edit"
                assert params["options"] == [
                    {"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
                    {"optionId": "allow_always", "name": "Allow for this session", "kind": "allow_always"},
                    {"optionId": "reject_once", "name": "Reject", "kind": "reject_once"}]
                if choice == "mode-change":
                    send("session/set_mode", {"sessionId": sid, "modeId": "auto"}, "mode")
                    assert receive("mode")[0]["result"] is None
                    return {"result": {"outcome": {"outcome": "selected", "optionId": "allow_once"}}}
                if choice == "error":
                    return {"error": {"code": -32603, "message": "Permission dialog closed"}}
                outcome = {"outcome": "cancelled"} if choice == "cancelled" else {"outcome": "selected", "optionId": choice}
                return {"result": {"outcome": outcome}}

            steps[:] = [("write_file", {"path": str(target), "content": content})]
            requests.clear()
            send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Write the file."}]}, "prompt")
            reply, _ = receive("prompt", select_option if choice else None)
            assert reply["result"]["stopReason"] == "end_turn" and count == int(choice is not None)
            assert (target.read_text() if target.exists() else None) == expected
            if choice == "mode-change":
                result = requests[-1]["messages"][-1]
                assert result["role"] == "tool" and "permission mode changed" in result["content"], result


def editor_cancel_permission():
    work = tmp / "editor-cancel-permission"
    work.mkdir()
    state = tmp / "cancel-permission-state"
    with editor_process(work, state, server.server_port if server else 80, global_flags=("--ask",)) as (proc, send, receive):
        def frame_for(method):
            while select.select([proc.stdout], [], [], 10)[0]:
                frame = json.loads(proc.stdout.readline())
                if frame.get("method") == method:
                    return frame
                assert frame.get("method") == "session/update", frame
            raise AssertionError(method)

        send("session/new", {"cwd": str(work)}, "old")
        old = receive("old")[0]["result"]["sessionId"]
        send("session/new", {"cwd": str(work)}, "new")
        sid = receive("new")[0]["result"]["sessionId"]
        steps[:] = [("write_file", {"path": "cancelled.txt", "content": "pending"})]
        requests.clear()
        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Write the file."}]}, "prompt")
        permission = frame_for("session/request_permission")
        send("session/cancel", {"sessionId": old})
        send("session/cancel", {"sessionID": sid})
        send("$/cancel_request", {"RequestId": "prompt"})
        send("$/cancel_request", {"requestId": "prompt"}, "probe")
        assert receive("probe")[0]["error"]["message"] == "Prompt already in progress"
        send("session/cancel", {"sessionId": sid, "prompt": False})
        withdrawn = frame_for("$/cancel_request")
        assert withdrawn["params"] == {"requestId": permission["id"]}, withdrawn
        late = {"jsonrpc": "2.0", "id": permission["id"], "result": {"outcome": {"outcome": "selected", "optionId": "allow_once"}}}
        proc.stdin.write((json.dumps(late) + "\n").encode())
        assert receive("prompt")[0]["result"]["stopReason"] == "cancelled"
        assert not (work / "cancelled.txt").exists()
        send("$/cancel_request", {"requestId": "prompt"}, "idle")
        assert receive("idle")[0]["error"]["code"] == -32601


def editor_delegated_permission(choice):
    workspace = tmp / ("child-permission-" + choice)
    workspace.mkdir()
    command = {"command": "echo approved >> approvals.txt"}
    steps[:] = [("subagent", {"request": {"action": "message", "agent": "runner",
                                          "message": "Run the same command twice."}}),
                ("shell", command), ("shell", command), ("shell", command)]
    requests.clear()
    with editor_process(workspace, tmp / "child-permission-state", server.server_port if server else 80) as (_, send, receive):
        send("session/new", {"cwd": str(workspace)}, "new")
        sid = receive("new")[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "ask"}, "mode")
        assert "result" in receive("mode")[0]
        asked = []

        def decide(params, updates):
            card = params["toolCall"]
            asked.append(card["toolCallId"])
            assert card["name"] == "shell" and card["rawInput"] == {"action": "run", **command}
            pending = next(u for u in updates if u.get("toolCallId") == card["toolCallId"])
            assert pending["status"] == "pending"
            if card["toolCallId"].startswith("subagent:"):
                assert "runner" in pending["title"]
            return {"result": {"outcome": {"outcome": "selected", "optionId": choice}}}

        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Check delegated approval."}]}, "prompt")
        reply, updates = receive("prompt", decide)
        assert reply["result"]["stopReason"] == "end_turn"
        editor_header = requests[0]["messages"][0]["content"]
        assert "no question UI" in editor_header and "may need user approval" in editor_header
        target = workspace / "approvals.txt"
        if choice == "allow_always":
            assert asked == ["subagent:runner:call1"], asked
            assert target.read_text().splitlines() == ["approved"] * 3
            end_status = "completed"
        else:
            assert asked == ["subagent:runner:call1", "subagent:runner:call2", "call3"], asked
            assert not target.exists()
            end_status = "failed"
        for call_id in asked:
            assert [u["status"] for u in updates if u.get("toolCallId") == call_id] == ["pending", end_status]


def editor_terminal_grant(saved_rule):
    workspace = tmp / ("saved-terminal-rule" if saved_rule else "terminal-grant")
    state = tmp / (workspace.name + "-state")
    if saved_rule:
        state.mkdir()
        (state / "allowlist.json").write_text(json.dumps({"global": [
            {"permission": "terminal", "pattern": "*", "action": "allow"}]}))
    workspace.mkdir()

    def control(action, **fields):
        def arguments(request):
            launch = next(m for m in request["messages"] if m.get("tool_call_id") == "call1")
            job = json.loads(launch["content"])
            assert job["backend"] == "tty" and job["state"] == "running", job
            return dict(action=action, session_id=job["session_id"], **fields)
        return arguments

    steps[:] = [("subagent", {"request": {"action": "message", "agent": "term",
                                          "message": "Read two lines in the terminal."}}),
                ("shell", {"command": "cat", "tty": True, "yield_time_ms": 100}),
                ("shell", control("interact", chars="first line\n", yield_time_ms=100)),
                ("shell", control("interact", chars="second line\n", yield_time_ms=100)),
                ("shell", control("stop", force=True)),
                ("shell", {"command": "touch unexpected-launch"})]
    requests.clear()
    asked = []
    with editor_process(workspace, state, server.server_port if server else 80) as (_, send, receive):
        send("session/new", {"cwd": str(workspace)}, "new")
        sid = receive("new")[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "ask"}, "mode")
        assert "result" in receive("mode")[0]

        def decide(params, updates):
            card = params["toolCall"]
            call = card["toolCallId"]
            asked.append(call)
            if call == "subagent:term:call2":
                assert "send input to, poll, and stop shell jobs in this session" in card["content"][0]["content"]["text"]
            choices = {"subagent:term:call1": "allow_once", "subagent:term:call2": "allow_always",
                       "subagent:term:call5": "reject_once"}
            return {"result": {"outcome": {"outcome": "selected", "optionId": choices[call]}}}

        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Delegate terminal input."}]}, "prompt")
        reply, _ = receive("prompt", decide)
        assert reply["result"]["stopReason"] == "end_turn"
        expected = [1, 5] if saved_rule else [1, 2, 5]
        assert asked == [f"subagent:term:call{i}" for i in expected], asked
        results = {m["tool_call_id"]: m["content"] for r in requests for m in r["messages"]
                   if m.get("role") == "tool"}
        for call, line in (("call2", "first line"), ("call3", "second line")):
            assert line in json.loads(results[call])["output_delta"], results[call]
        assert json.loads(results["call4"])["state"] == "stopped"
        assert not (workspace / "unexpected-launch").exists()


def editor_context_notice(structured):
    workspace = tmp / ("editor-notices" if structured else "editor-notice-text")
    workspace.mkdir()
    port = server.server_port if server else 80
    server_config = {"name": "web", "type": "http", "url": f"http://127.0.0.1:{port}/mcp/context",
                     "_meta": {"fx": {"alwaysLoaded": False}},
                     "headers": [{"name": "Authorization", "value": "Bearer fixture-private"},
                                 {"name": "X-Workspace", "value": "http-workspace"}]}
    limits = ("--context-limit", "mcp_description_bytes=8", "--context-limit", "mcp_selected_schema_bytes=260")
    caps = {"session": {"notices": {} if structured else False}}
    steps[:] = [("toolbox", {"search": "echo", "server": "web"})]
    with editor_process(workspace, workspace / "state", port, global_flags=limits, capabilities=caps) as (_, send, receive):
        send("session/new", {"cwd": str(workspace), "mcpServers": [server_config]}, 2)
        sid = receive(2)[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "full-access"}, 3)
        assert "result" in receive(3)[0]
        for turn in (1, 2):
            requests.clear()
            send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Find the echo tool."}]}, 4)
            reply, updates = receive(4)
            assert reply["result"]["stopReason"] == "end_turn", reply
            notices = [u for u in updates if u["sessionUpdate"] == "notice"]
            texts = [u["content"]["text"] for u in updates if u["sessionUpdate"] == "agent_message_chunk"]
            warnings = [text for text in texts if "[context]" in text]
            assert len(notices) == int(structured and turn == 1), notices
            assert len(warnings) == int(not structured and turn == 1), texts
            if turn == 1:
                if structured:
                    assert notices[0]["severity"] == "info"
                message = notices[0]["title"] if structured else warnings[0].removeprefix("[context] ")
                assert message.startswith('MCP description for "mcp_web_echo" truncated:') and "effective=8 bytes" in message, message
                if not structured:
                    assert warnings[0] + "\n\nSession continued." == "".join(texts), texts
            assert len(requests) == 2 and "[context] MCP description for" not in json.dumps(requests)

        # Budget omissions while advertising tools go through the same channel.
        server_config["_meta"]["fx"]["alwaysLoaded"] = True
        send("session/new", {"cwd": str(workspace), "mcpServers": [server_config]}, 5)
        sid = receive(5)[0]["result"]["sessionId"]
        requests.clear()
        steps.clear()
        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Say hello."}]}, 6)
        reply, updates = receive(6)
        assert reply["result"]["stopReason"] == "end_turn"
        budget = [u for u in updates if "always-loaded MCP tool" in str(u)]
        assert len(budget) == 1 and budget[0]["sessionUpdate"] == ("notice" if structured else "agent_message_chunk"), budget
        advertised = [t["function"]["name"] for t in requests[0]["tools"]]
        assert "mcp_web_echo" in advertised and "mcp_web_notes" not in advertised, advertised


def editor_instruction_notice(structured):
    workspace = tmp / ("editor-rule-notice" if structured else "editor-rule-text")
    workspace.mkdir()
    state = workspace / "state"
    state.mkdir()
    rule = workspace / "AGENTS.md"
    body = "ACP_RULE_PREFIX\nACP_RULE_SECOND\nACP_RULE_TAIL_SENTINEL\n"
    rule.write_text(body)
    (state / "settings.json").write_text(json.dumps({
        "context_limits": {"project_instruction_file_bytes": 96},
        "workspaces": {str(workspace): {"context_limits": {"project_instruction_file_bytes": 24}}},
    }))
    flags = ("--context-limit", "project_instructions_total_bytes=0") if structured else ()
    steps.clear()
    with editor_process(workspace, state, server.server_port if server else 80, global_flags=flags,
                        capabilities={"session": {"notices": {} if structured else False}}) as (_, send, receive):
        send("session/new", {"cwd": str(workspace)}, 2)
        sid = receive(2)[0]["result"]["sessionId"]
        for turn in (1, 2):
            requests.clear()
            send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Check the bounded rules."}]}, 3)
            reply, updates = receive(3)
            assert reply["result"]["stopReason"] == "end_turn"
            kind = "notice" if structured else "agent_message_chunk"
            notices = [u for u in updates if "project instruction" in str(u) and u["sessionUpdate"] in ("notice", "agent_message_chunk")]
            assert len(notices) == ((2 if structured else 1) if turn == 1 else 0), notices
            assert all(u["sessionUpdate"] == kind for u in notices)
            if turn == 1:
                text = notices[0]["title"] if structured else notices[0]["content"]["text"]
                assert str(rule) in text and f"observed={len(body)} bytes effective=24 bytes source=workspace settings" in text, text
                if structured:
                    assert "omitted 1 source(s)" in notices[1]["title"] and "effective=0 bytes source=command line" in notices[1]["title"]
            assert len(requests) == 1
            system = requests[0]["messages"][0]["content"]
            assert "ACP_RULE_TAIL_SENTINEL" not in system and ("ACP_RULE_PREFIX" in system) != structured
            assert 'name="project_instruction_file_bytes"' in system
            if structured:
                assert 'name="project_instructions_total_bytes"' in system


def editor_durable_recovery(crashes, save_failure=None, reject_prompt=None):
    workspace = tmp / f"editor-recovery-{crashes}-{save_failure}-{reject_prompt}"
    workspace.mkdir()
    state = workspace / "state"
    port = server.server_port if server else 80
    original = "Continue this interrupted editor request."
    if save_failure == "follow-up":
        original = "Test saving a large recovered reply."
    follow_up = "Continue with a fresh question."
    notice = "Resuming from unexpected session interruption."
    recover = {"prompt": [], "_meta": {"fx": {"continueRecovery": True, "rerun": ["old-call"]}}}
    with_step = save_failure == "reload" or reject_prompt is not None
    evidence = "<path>notes.txt</path>\n<content>\n1\tDURABLE_TOOL_EVIDENCE\n</content>"
    steps.clear()
    if with_step:
        (workspace / "notes.txt").write_text("DURABLE_TOOL_EVIDENCE\n")
        steps.append(("read_file", {"path": "notes.txt"}))
    requests.clear()
    for attempt in range(crashes + 1 + (save_failure == "reload" or reject_prompt == "reload")):
        limited = save_failure and attempt == crashes
        with editor_process(workspace, state, port, file_limit=65536 if limited else None) as (proc, send, receive):
            if attempt == 0:
                send("session/new", {"cwd": str(workspace)}, 2)
                sid = receive(2)[0]["result"]["sessionId"]
                if with_step:
                    send("session/set_mode", {"sessionId": sid, "modeId": "full-access"}, 3)
                    assert "result" in receive(3)[0]
                for blocks, meta in ((["", " /compact ", " \n"], {}), (["/compact"], {"rerun": False})):
                    send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": t} for t in blocks],
                                            "_meta": {"fx": meta}}, 3)
                    assert receive(3)[0]["error"] == {"code": -32600, "message": "No context to compact."}
                send("session/prompt", {"sessionId": sid, **recover}, 3)
                assert receive(3)[0]["error"]["message"] == "No interrupted turn to resume"
                params = {"prompt": [{"type": "text", "text": original}]}
            else:
                send("session/load", {"cwd": str(workspace), "sessionId": sid}, 2)
                assert "result" in receive(2)[0]
                send("session/prompt", {"sessionId": sid, **recover, "prompt": [{"type": "text", "text": "foreign input"}]}, 3)
                assert receive(3)[0]["error"]["message"] == "Recovery continuation cannot include a new prompt"
                params = recover
                if reject_prompt and attempt == 1:
                    rejected = "Reject the first request for this replacement turn."
                    steps.clear()
                    send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": rejected}]}, 4)
                    reply, _ = receive(4)
                    assert reply.get("result", {}).get("stopReason") == "refusal", reply
                    requests.clear()
                    if reject_prompt == "reload":
                        continue
            if attempt < crashes:
                prompt = notice if attempt else (evidence if with_step else original)
                held, release = threading.Event(), threading.Event()
                suspended_requests[prompt] = held, release
                try:
                    send("session/prompt", {"sessionId": sid, **params}, 4)
                    assert held.wait(10), (attempt, requests)
                    proc.kill()
                    assert proc.wait(timeout=5) == -signal.SIGKILL
                finally:
                    release.set()
                    del suspended_requests[prompt]
            else:
                if limited:
                    # The full assistant tool request exceeds the snapshot limit. The previously saved turn fits.
                    failed_args = "failed-snapshot-" * 8192
                    for retry in range(3):
                        requests.clear()
                        steps[:] = [] if save_failure == "follow-up" else [("read_file", {"path": failed_args})]
                        send("session/prompt", {"sessionId": sid, **params}, 4)
                        error = receive(4)[0]["error"]
                        assert error == {"code": -32603, "message": "Session could not be saved: a file-size limit was reached"}, error
                        assert len(requests) == 1
                        snap, = state.glob(f"sessions/*/{sid}.json")
                        saved = json.loads(snap.read_text())
                        assert "SuspendedSystem" in saved and not saved.get("TurnRunning")
                        assert saved.get("TurnCrashes") == 1 and failed_args not in str(saved)
                    steps.clear()
                    requests.clear()
                    if save_failure == "reload":
                        continue
                    if save_failure == "follow-up":
                        params = {"prompt": [{"type": "text", "text": follow_up}]}
                send("session/prompt", {"sessionId": sid, **params}, 4)
                reply, _ = receive(4)
                if crashes == 1:
                    assert reply.get("result", {}).get("stopReason") == "end_turn", reply
                    assert len(requests) == 1
                    user = [m["content"] for m in requests[0]["messages"] if m["role"] == "user"]
                    assert user == [original, notice] + ([follow_up] if save_failure == "follow-up" else []), user
                    tools = [m["content"] for m in requests[0]["messages"] if m["role"] == "tool"]
                    assert tools == ([evidence] if with_step else []), tools
                else:
                    assert reply["error"]["code"] == -32001 and reply["error"]["data"] == {"code": "crash_loop"}, reply
                    assert not requests
                send("session/prompt", {"sessionId": sid, **recover}, 5)
                assert receive(5)[0]["error"] == {"code": -32602, "message": "No interrupted turn to resume"}

                if reject_prompt:
                    send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Inspect the restored history."}]}, 6)
                    assert receive(6)[0]["result"]["stopReason"] == "end_turn"
                    live_history = requests[-1]["messages"][1:-1]
                    assert all(rejected not in str(m) for m in live_history)
    if reject_prompt:
        with editor_process(workspace, state, port) as (_, send, receive):
            send("session/load", {"cwd": str(workspace), "sessionId": sid}, 2)
            assert "result" in receive(2)[0]
            send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Inspect it again."}]}, 3)
            assert receive(3)[0]["result"]["stopReason"] == "end_turn"
            assert requests[-1]["messages"][1:1 + len(live_history)] == live_history
        snapshot, = state.glob(f"sessions/*/{sid}.json")
        saved = json.loads(snapshot.read_text())
        assert len(saved["TurnSeals"]) == 3 and rejected not in str(saved["Messages"])


def editor_image_references():
    workspace = tmp / "editor-image-refs"
    workspace.mkdir()
    state = workspace / "state"
    pixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a4oYAAAAASUVORK5CYII="
    ref = "é" * 256
    image = {"type": "image", "mimeType": "image/png", "data": pixel, "sourceRef": ref}
    port = server.server_port if server else 80
    requests.clear()
    steps.clear()
    for method in ("new", "load"):
        with editor_process(workspace, state, port) as (_, send, receive):
            params = {"cwd": str(workspace)}
            if method == "load":
                params["sessionId"] = sid
            send("session/" + method, params, 2)
            reply, replay = receive(2)
            if method == "new":
                sid = reply["result"]["sessionId"]
                bad = [{"sourceRef": value, "data": pixel} for value in ("", "bad\nref", "bad\x7f", ref + "x", None, "\ud800")]
                bad += [{"sourceRef": "host:missing"}, {"data": pixel + "\n"}, {"data": pixel[:-2] + "J="},
                        {"data": pixel, "_meta": {"fx": {"attachment": 3}}},
                        {"data": pixel, "_meta": {"fx": {"stored": "X" * 64}}}]
                for fields in bad + [{"_meta": {"fx": {"attachment": 3}}}]:
                    block = {"type": "image", "mimeType": "image/png", **fields}
                    send("session/prompt", {"sessionId": sid, "prompt": [image, block]}, 3)
                    error = receive(3)[0]["error"]
                    expected = "Image prompt blocks are not supported in this runtime" if "_meta" in fields and "data" not in fields else "Invalid image prompt block"
                    assert error == {"code": -32602, "message": expected}, error
                assert not requests
            else:
                assert any(u.get("content", {}).get("data") == pixel for u in replay)
                chunks = [u for u in replay if u["sessionUpdate"] == "user_message_chunk"]
                assert [u["content"]["type"] for u in chunks] == ["text", "image"]
                assert chunks[0]["content"]["text"] == "[Image #1]" and chunks[0]["messageId"] == chunks[1]["messageId"]
                assert any(u.get("title") == "Image session" for u in replay)
            blocks = [image] if method == "new" else [{"type": "text", "text": "Before"}, image, {"type": "text", "text": "After"}]
            send("session/prompt", {"sessionId": sid, "prompt": blocks}, 4)
            assert receive(4)[0]["result"]["stopReason"] == "end_turn"
            parts = requests[-1]["messages"][-1]["content"]
            expected_text = "[Image #1]" if method == "new" else "Before\n[Image #2]\nAfter"
            assert expected_text in parts[0]["text"], parts[0]
            assert parts[-1]["image_url"]["url"] == "data:image/png;base64," + pixel
            assert ref not in json.dumps(requests[-1], ensure_ascii=False)
    saved, = state.glob(f"sessions/*/{sid}.json")
    images = [im for m in json.loads(saved.read_text())["Messages"] for im in m.get("Images", []) or []]
    assert [(im["ID"], im["SourceRef"]) for im in images] == [(1, ref), (2, ref)]


    # The embedded host can keep the original pixels itself and pass only an opaque reference.
    host_image = {"type": "image", "mimeType": "image/png", "sourceRef": "host:screenshot-7"}
    for restore in (False, True):
        with editor_process(workspace, workspace / f"host-{restore}", port,
                            initialize_meta={"fx": {"terminal": False}}) as (_, send, receive):
            send("session/new", {"cwd": str(workspace)}, "new")
            sid = receive("new")[0]["result"]["sessionId"]
            if restore:
                send("libfx/restore", {"sessionId": sid, "checkpoint": checkpoint}, "restore")
                assert "result" in receive("restore")[0]
                send("session/load", {"sessionId": sid, "cwd": str(workspace)}, "load")
                reply, updates = receive("load")
                assert "result" in reply
                replayed = [u["content"] for u in updates if u["sessionUpdate"] == "user_message_chunk"]
                assert replayed == [{"type": "text", "text": "[Image #1]"}, host_image], replayed
            else:
                requests.clear()
                for bad in [{"data": None}, {"_meta": {"fx": {"stored": "a" * 64}}}, {"mimeType": "text/plain"}]:
                    send("session/prompt", {"sessionId": sid, "prompt": [{**host_image, **bad}]}, "bad")
                    assert receive("bad")[0]["error"]["message"] == "Invalid image prompt block"
                assert not requests
            blocks = [{"type": "text", "text": "Review the previous screenshot."}] if restore else [host_image]
            send("session/prompt", {"sessionId": sid, "prompt": blocks}, "prompt")
            assert receive("prompt")[0]["result"]["stopReason"] == "end_turn"
            history = requests[-1]["messages"]
            assert any("Host source reference:" in str(m["content"]) and "host:screenshot-7" in str(m["content"])
                       and "[Image #1]" in str(m["content"]) for m in history), history
            assert "image_url" not in json.dumps(history)
            if not restore:
                send("libfx/checkpoint", {"sessionId": sid}, "save")
                checkpoint = receive("save")[0]["result"]["checkpoint"]
                frame = base64.b64decode(checkpoint)
                header = json.loads(frame[48:48 + int.from_bytes(frame[44:48], "little")])
                descriptor, = header["history"][0]["user"]["images"]
                assert descriptor == {"id": 1, "path": "inline://image-1", "media_type": "image/png",
                                      "source_ref": "host:screenshot-7", "snapshot_sha256": None}, descriptor


def editor_system_prompt():
    workspace = tmp / "editor-client-instructions"
    workspace.mkdir()
    state = workspace / "state"
    port = server.server_port if server else 80
    marker = "GX_CLIENT_SYSTEM_MARKER"
    blocks = [{"type": "text", "text": marker}, {"type": "text", "text": "Use the browser."}]
    wrapped = f"<client_instructions>\n{marker}\n\nUse the browser.\n</client_instructions>"
    bad = [
        ({"systemPromptMode": "append"}, "systemPromptMode requires systemPrompt"),
        ({"systemPrompt": blocks, "systemPromptMode": "override"}, 'systemPromptMode supports only "append"'),
        ({"systemPrompt": blocks, "_meta": {"fx": {"systemPrompt": blocks}}},
         "Send systemPrompt or _meta.fx.systemPrompt, not both"),
        ({"systemPrompt": None}, "systemPrompt must be an array of content blocks"),
        ({"systemPrompt": []}, "systemPrompt must contain at least one content block"),
        ({"systemPrompt": [{"type": "image"}]}, "systemPrompt supports text content blocks only"),
        ({"systemPrompt": [{"type": "text", "text": " \n"}]}, "systemPrompt text cannot be empty"),
        ({"systemPrompt": [{"type": "text", "text": "a" * 65535}, {"type": "text", "text": ""}]},
         "systemPrompt exceeds the 64 KiB limit"),
        ({"systemPrompt": [{"type": "text", "text": "x\0"}]}, "systemPrompt text must be valid UTF-8 without NUL bytes"),
        ({"systemPrompt": [{"type": "text", "text": "\ud800"}]}, "systemPrompt text must be valid UTF-8 without NUL bytes"),
    ]
    steps.clear()
    for method in ("new", "load", "resume"):
        embedded = method == "new"
        with editor_process(workspace, state, port, initialize_meta={"fx": {"terminal": False}} if embedded else {}) as (_, send, receive):
            params = {"cwd": str(workspace)}
            if embedded:
                for fields, message in bad:
                    send("session/new", {**params, **fields}, 2)
                    assert receive(2)[0]["error"] == {"code": -32602, "message": message}, message
                assert not list(state.glob("sessions/*/*.json"))
                params.update(systemPrompt=blocks, systemPromptMode="append")
            else:
                params["sessionId"] = sid
            send("session/" + method, params, 3)
            reply = receive(3)[0]["result"]
            if embedded:
                sid = reply["sessionId"]
            requests.clear()
            send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Who are you?"}]}, 4)
            assert receive(4)[0]["result"]["stopReason"] == "end_turn"
            messages = requests[0]["messages"]
            assert messages[0]["role"] == "system" and messages[0]["content"].count(wrapped) == 1
            assert ("A client application hosts this conversation" in messages[0]["content"]) == embedded
            assert all(marker not in str(m) for m in messages[1:])
    with editor_process(workspace, state, port) as (_, send, receive):
        # An astral character consumes four UTF-8 bytes even if JSON uses surrogate escapes.
        exact = "😀" * 16384
        send("session/new", {"cwd": str(workspace), "systemPrompt": [{"type": "text", "text": exact}]}, 2)
        boundary_id = receive(2)[0]["result"]["sessionId"]
        boundary_file, = state.glob(f"sessions/*/{boundary_id}.json")
        assert json.loads(boundary_file.read_text())["ClientPrompt"] == exact
    saved, = state.glob(f"sessions/*/{sid}.json")
    snapshot = json.loads(saved.read_text())
    assert snapshot["ClientPrompt"] == marker + "\n\nUse the browser."
    def resume_outside_editor():
        requests.clear()
        t = Terminal(flags=("--resume",sid),workdir=workspace,extra_env={"GX_HOME":str(state)})
        try:
            t.send(b"Continue in the terminal.")
            t.expect(b"Session continued.")
            assert marker not in str(requests[0]["messages"])
            assert "<client_instructions>" not in requests[0]["messages"][0]["content"]
        finally:
            t.close()
    resume_outside_editor()
    assert json.loads(saved.read_text())["ClientPrompt"] == snapshot["ClientPrompt"]
    for invalid in ([255], [27, 91, 50, 74], None):
        saved.write_text(json.dumps({**snapshot, "ClientPrompt": invalid}))
        resume_outside_editor()
        assert json.loads(saved.read_text())["ClientPrompt"] == invalid
        with editor_process(workspace, state, port) as (_, send, receive):
            send("session/load", {"cwd": str(workspace), "sessionId": sid}, 2)
            assert receive(2)[0]["error"] == {
                "code": -32603, "message": "Session client system prompt could not be restored"}
    with editor_process(workspace, state, port) as (_, send, receive):
        send("session/new", {"cwd": str(workspace), "_meta": {"fx": {"systemPrompt": blocks}}}, 2)
        other = receive(2)[0]["result"]["sessionId"]
        send("session/new", {"cwd": str(workspace), "systemPrompt": []}, 3)
        assert receive(3)[0]["error"]["code"] == -32602
        requests.clear()
        send("session/prompt", {"sessionId": other, "prompt": [{"type": "text", "text": "Are you there?"}]}, 4)
        assert receive(4)[0]["result"]["stopReason"] == "end_turn"
        assert wrapped in requests[0]["messages"][0]["content"]


def editor_resource_context():
    workspace = tmp / "editor-resources"
    workspace.mkdir()
    root_rule = workspace / "AGENTS.md"
    with root_rule.open("wb") as f:
        f.truncate(64 * 1024 * 1024 + 1)
    scope = workspace
    for level in range(34):
        scope = scope / f"layer {level}"
        scope.mkdir()
        (scope / "AGENTS.md").write_text(" \n" if level == 33 else f"SCOPED_LAYER_{level}!")
    target = scope / "unsaved document"
    target.write_text("DISK_CONTENT_SENTINEL")
    remote = "https://example.test/" + "a" * (256 * 1024) + "/REMOTE_TAIL"
    remote_hash = hashlib.sha256(remote.encode()).hexdigest()[:24]
    remotes = [remote] + [f"https://example.test/{i}" for i in range(1, 128)]
    def omission_record(reason, value):
        data = value.encode()
        return b"fx.context.omission-record\0" + bytes([reason]) + len(data).to_bytes(8, "big") + data

    editor_digest = hashlib.sha256(b"".join(omission_record(2, uri) for uri in remotes[32:])).digest()
    counts = [0, 0, 96, 0, 0, 0, 0, 0, 0, 0]
    merged = b"fx.context.omission-summary\0" + b"".join(n.to_bytes(8, "big") for n in [96, *counts]) + editor_digest
    summary_hash = hashlib.sha256(merged + omission_record(7, str(workspace / "layer 0" / "AGENTS.md"))).hexdigest()[:24]
    for limit in (None, 1, 0):
        flags = () if limit is None else ("--context-limit", f"project_instructions_total_bytes={limit}")
        with editor_process(workspace, workspace / f"state-{limit}", server.server_port if server else 80,
                            global_flags=flags) as (_, send, receive):
            send("session/new", {"cwd": str(workspace)}, 2)
            sid = receive(2)[0]["result"]["sessionId"]
            requests.clear()
            steps.clear()
            blocks = [None, 42, {"type": 9}, {"type": "text", "text": False},
                      {"Type": "text", "text": "IGNORED_CASE_ALIAS"},
                      {"type": "resource_link", "uri": target.as_uri(), "text": "IGNORED_LINK_BODY"},
                      {"type": "resource", "resource": 7},
                      {"type": "resource", "resource": {"uri": 7, "text": "Body without URI"}},
                      {"type": "text", "text": "Inspect the attachment."},
                      {"type": "resource", "resource": {"uri": target.as_uri(), "text": "UNSAVED_EDITOR_BODY"}}]
            blocks.extend({"type": "resource", "resource": {"uri": uri}} for uri in [remote] + remotes)
            send("session/prompt", {"sessionId": sid, "prompt": blocks}, 3)
            reply, updates = receive(3)
            assert reply["result"]["stopReason"] == "end_turn", reply
            assert len(requests) == 1
            messages = requests[0]["messages"]
            note = "\n".join(m["content"] for m in messages if m["role"] == "user")
            assert f"Body without URI\nInspect the attachment.\nFile: {target.as_uri()}\nUNSAVED_EDITOR_BODY" in note
            assert "IGNORED_CASE_ALIAS" not in note and "IGNORED_LINK_BODY" not in note
            assert "DISK_CONTENT_SENTINEL" not in note and "REMOTE_TAIL" not in note
            assert note.count('reason="unsafe target"') == 32 and len(note) < 64 * 1024
            assert f'source_sha256="{remote_hash}"' in note and f'source_bytes="{len(remote)}"' in note
            assert f'omitted_count="97" reasons="unsafe target:96, selection cap:1" records_sha256="{summary_hash}"' in note
            assert note.count("<project-rules-omitted from=") == 32 and 'reason="oversized rule file"' in messages[0]["content"]
            assert ("SCOPED_LAYER_32!" in note) == (limit is None) and "SCOPED_LAYER_0!" not in note
            assert ("SCOPED_LAYER_1!" in note) == (limit is None)
            assert "https://example.test/" not in messages[0]["content"]
            notices = json.dumps(updates)
            assert "97 additional records" in notices and remote_hash in notices and "REMOTE_TAIL" not in notices
            assert "reason=oversized rule file" in notices and summary_hash in notices


def editor_startup_rule_order():
    home = tmp / "startup-rule-home"
    workspace = home / "projects" / "repo"
    profile = home / "profile"
    workspace.mkdir(parents=True)
    profile.mkdir()
    shared = home / "shared.md"
    shared.write_text("PROFILE_RULE")
    (profile / "AGENTS.md").symlink_to(shared)
    (workspace.parent / "AGENTS.md").write_text("ANCESTOR_RULE")
    (workspace / "AGENTS.md").write_text("WORKSPACE_RULE")
    (workspace / "docs").mkdir()
    (workspace / "docs" / "AGENTS.md").write_text("NESTED_RULE")
    (home / "AGENTS.md").write_text("HOME_ROOT_RULE")
    steps.clear()
    with editor_process(workspace, profile, server.server_port if server else 80,
                        extra_env={"HOME": str(home)}) as (_, send, receive):
        send("session/new", {"cwd": str(workspace)}, "new")
        sid = receive("new")[0]["result"]["sessionId"]
        requests.clear()
        send("session/prompt", {"sessionId": sid, "prompt": [{"type":"text", "text":"Hello."}]}, "prompt")
        result, _ = receive("prompt")
        assert result["result"]["stopReason"] == "end_turn", result
        system = requests[0]["messages"][0]["content"]
        assert system.index("PROFILE_RULE") < system.index("ANCESTOR_RULE") < system.index("WORKSPACE_RULE")
        assert f'<global-rules from="{profile}/AGENTS.md">' in system
        assert f'<scoped-rules from="{workspace.parent}/AGENTS.md" scope="{workspace.parent}">' in system
        assert '<project-rules from="AGENTS.md">' in system
        assert "NESTED_RULE" not in system and "HOME_ROOT_RULE" not in system


def editor_attachment_rule_history():
    workspace = tmp / "editor-attachment-history"
    state = tmp / "editor-attachment-state"
    docs, other = workspace / "docs", workspace / "other"
    docs.mkdir(parents=True)
    other.mkdir()
    (workspace / "AGENTS.md").write_text("ROOT_ATTACHMENT_RULE")
    rules = docs / "AGENTS.md"
    rules.write_text("DOCS_ATTACHMENT_RULE\n")
    (other / "AGENTS.md").write_text("OTHER_ATTACHMENT_RULE\n")

    def attach(folder, name):
        return {"type": "resource", "resource": {
            "uri": (folder / name).as_uri(), "text": "Unsaved " + name}}

    def prompt(blocks):
        requests.clear()
        send("session/prompt", {"sessionId": sid, "prompt": blocks}, "prompt")
        reply, _ = receive("prompt")
        assert reply["result"]["stopReason"] == "end_turn", reply
        return requests[0]["messages"]

    steps.clear()
    with editor_process(workspace, state, server.server_port if server else 80) as (_, send, receive):
        send("session/new", {"cwd": str(workspace)}, "new")
        sid = receive("new")[0]["result"]["sessionId"]
        opening = prompt([{"type": "text", "text": "Hello."}])
        first = prompt([attach(docs, "one.md"), attach(docs, "two.md")])
        block = '<scoped-rules from="docs/AGENTS.md" scope="docs">\nDOCS_ATTACHMENT_RULE\n</scoped-rules>'
        assert first[:len(opening)] == opening
        assert first[-1]["content"].endswith(block) and "Unsaved two.md" in first[-1]["content"]
        assert str(first).count("DOCS_ATTACHMENT_RULE") == 1
        again = prompt([attach(docs, "three.md")])
        assert again[:len(first)] == first
        assert "Unsaved three.md" in again[-1]["content"] and "<scoped-rules-reminder" in again[-1]["content"]
        assert str(again).count("DOCS_ATTACHMENT_RULE") == 1

    with editor_process(workspace, state, server.server_port if server else 80) as (_, send, receive):
        send("session/load", {"cwd": str(workspace), "sessionId": sid}, "load")
        assert "result" in receive("load")[0]
        mixed = prompt([attach(docs, "four.md"), attach(other, "x.md")])
        assert mixed[:len(again)] == again
        text = mixed[-1]["content"]
        assert text.index("Unsaved x.md") < text.index("OTHER_ATTACHMENT_RULE") < text.index("<scoped-rules-reminder")
        rules.write_text("REVISED_ATTACHMENT_RULE\n")
        changed = prompt([attach(docs, "five.md")])
        assert changed[:len(mixed)] == mixed
        assert "The rules below replace the earlier copy" in changed[-1]["content"]
        assert changed[-1]["content"].endswith(block.replace("DOCS_ATTACHMENT_RULE", "REVISED_ATTACHMENT_RULE"))
        (docs / "AGENTS.md").write_bytes(b"unreadable rule \xff")
        invalid = prompt([attach(docs, "six.md")])
        assert 'reason="unreadable rule file"' in invalid[-1]["content"] and "unreadable rule file" not in invalid[0]["content"]

        rules.unlink()
        shared = docs / "shared.md"
        shared.write_text("LINKED_ATTACHMENT_RULE")
        rules.symlink_to(shared.name)
        linked = prompt([attach(docs, "linked.md")])
        assert linked[-1]["content"].endswith(block.replace("DOCS_ATTACHMENT_RULE", "LINKED_ATTACHMENT_RULE"))
        rules.unlink()
        rules.symlink_to(other / "AGENTS.md")
        outside = prompt([attach(docs, "outside.md")])
        assert 'reason="symlinked rule file"' in outside[-1]["content"]
        assert "OTHER_ATTACHMENT_RULE" not in outside[-1]["content"]
        rules.unlink()

    gateway_state = tmp / "attachment-retry-state"
    gateway_state.mkdir()
    (gateway_state / "settings.json").write_text('{"session_titles":false}')
    rules.write_text("RETRY_ATTACHMENT_RULE")
    reply_frames = [{"type": "text-delta", "delta": "Read."},
                    {"type": "finish", "finishReason": {"unified": "stop"}}]
    port = server.server_port if server else 80
    env = {"AI_GATEWAY_API_KEY": "other-fixture", "VERCEL_OIDC_TOKEN": "",
           "GX_GATEWAY_BASE_URL": f"http://127.0.0.1:{port}"}
    with editor_process(workspace, gateway_state, port,
                        provider="gateway", model="native-model", extra_env=env) as (_, send, receive):
        send("session/new", {"cwd": str(workspace)}, "new")
        sid = receive("new")[0]["result"]["sessionId"]
        start = len(other_requests)
        other_replies.extend([(503, {}), reply_frames, reply_frames])
        for name in ("retry-attachment.md", "next-attachment.md"):
            send("session/prompt", {"sessionId": sid, "prompt": [attach(docs, name)]}, "prompt")
            result, _ = receive("prompt")
            assert result.get("result", {}).get("stopReason") == "end_turn", result
        first, retried, following = other_requests[start:]
        assert first == retried and str(retried).count("RETRY_ATTACHMENT_RULE") == 1
        assert str(following).count("RETRY_ATTACHMENT_RULE") == 1
        assert "<scoped-rules-reminder" in str(following[-1])
        del other_requests[start:]
        del other_choices[start:]


def editor_parallel_approvals():
    workspace = tmp / "parallel-approvals"
    workspace.mkdir()
    with editor_process(workspace, tmp / "parallel-state", server.server_port if server else 80) as (_, send, receive):
        send("session/new", {"cwd": str(workspace)}, "new")
        sid = receive("new")[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "ask"}, "mode")
        assert "result" in receive("mode")[0]
        asked = []

        def decide(params, updates):
            card = params["toolCall"]
            prefix, name, call_id = card["toolCallId"].split(":")
            assert (prefix, call_id) == ("subagent", "shared")
            assert set(parallel_notices) == set(parallel_tasks), parallel_notices
            assert card["rawInput"]["command"] == f"echo {name} >> {name}.txt"
            asked.append(name)
            option = "allow_always" if name == "left" else "reject_once"
            return {"result": {"outcome": {"outcome": "selected", "optionId": option}}}

        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": parallel_prompt}]}, "prompt")
        reply, updates = receive("prompt", decide)
        assert reply["result"]["stopReason"] == "end_turn"
        assert len(asked) == 2 and asked == parallel_notices[::-1], (asked, parallel_notices)
        for name in asked:
            statuses = [u["status"] for u in updates if u.get("toolCallId") == f"subagent:{name}:shared"]
            assert statuses == ["pending", "completed" if name == "left" else "failed"], statuses
            cards = [u for u in updates if u.get("toolCallId") == name]
            assert [u["status"] for u in cards] == ["pending", "completed", "completed"], cards
            report_text = cards[-1]["content"][0]["content"]["text"]
            header, body = report_text.split("\n", 1)
            assert header.startswith("Subagent report"), report_text
            report = json.loads(body)
            assert report["agent"] == report["work_id"] == name, report
            assert report["output"] == "Finished this turn.", report
            response = next(i for i, u in enumerate(updates) if u["sessionUpdate"] == "agent_message_chunk"
                            and f"Received report from {name}." in u["content"]["text"])
            assert updates.index(cards[-1]) < response
        assert (workspace / "left.txt").read_text() == "left\n"
        assert not (workspace / "right.txt").exists()


def editor_mcp_progress(transport):
    work = tmp / ("progress-" + transport)
    work.mkdir()
    port = server.server_port if server else 80
    if transport == "http":
        entry = {"name": "web", "type": "http", "url": f"http://127.0.0.1:{port}/mcp/progress",
                 "headers": [{"name": "Authorization", "value": "Bearer fixture-private"},
                             {"name": "X-Workspace", "value": "http-workspace"}]}
    else:
        entry = {"name": "web", "command": sys.executable, "args": [str(root / "tests/integration/mcp_stdio.py")],
                 "env": [{"name": k, "value": v} for k, v in
                         {"WIRE": str(work / "wire"), "EXPECTED_DIR": str(work), "MODE": "progress"}.items()]}
    steps[:] = [("toolbox", {"open": "mcp_web_echo"}), ("toolbox", {"run": "mcp_web_echo", "arguments": {"text": "hello"}})]
    requests.clear()
    mcp_progress_first.clear()
    mcp_progress_seen.clear()
    with editor_process(work, tmp / ("state-progress-" + transport), port) as (_, send, receive):
        send("session/new", {"cwd": str(work), "mcpServers": [entry]}, 2)
        sid = receive(2)[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "full-access"}, 3)
        assert "result" in receive(3)[0]
        def observe(u):
            if u.get("toolCallId") != "call1" or u.get("status") != "in_progress" or not u.get("content"):
                return
            text = u["content"][0]["content"]["text"]
            if text == "MCP progress 0.00/2.00":
                mcp_progress_first.set()
                (work / "first-progress").touch()
            if text == "Checked?files":
                mcp_progress_seen.set()
                (work / "seen").touch()
        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Watch the MCP tool."}]}, 4)
        reply, updates = receive(4, on_update=observe)
        assert reply["result"]["stopReason"] == "end_turn" and mcp_progress_seen.is_set(), (reply, updates)
        cards = [u for u in updates if u.get("toolCallId") == "call1"]
        assert [u.get("status") for u in cards] == ["pending", "in_progress", "in_progress", "in_progress", "completed"], cards
        assert [u["content"][0]["content"]["text"] for u in cards[2:4]] == ["MCP progress 0.00/2.00", "Checked?files"]
        assert "Checked?files" not in str(requests[-1]["messages"])
        if transport == "stdio":
            expected = {"internal": False, "mcp": {"server": "web", "tool": "echo"}}
            assert cards[0]["title"] == "Echo progress" and cards[0]["_meta"]["fx"]["toolCall"] == expected

    if transport == "stdio":
        with editor_process(work, tmp / ("state-progress-" + transport), port) as (_, send, receive):
            send("session/load", {"cwd": str(work), "sessionId": sid, "mcpServers": []}, 2)
            reply, updates = receive(2)
            assert "result" in reply
            card = next(u for u in updates if u.get("toolCallId") == "call1" and u["sessionUpdate"] == "tool_call")
            assert card["title"] == "Echo progress" and card["_meta"]["fx"]["toolCall"] == expected



def editor_mcp_form(legacy):
    work = tmp / ("editor-form-" + str(legacy))
    work.mkdir()
    wire = work / "wire"
    entry = {"name": "web", "command": sys.executable, "args": [str(root / "tests/integration/mcp_stdio.py")],
             "env": [{"name": k, "value": v} for k, v in
                     {"WIRE": str(wire), "EXPECTED_DIR": str(work), "MODE": "direct-form" if legacy else "confirm-yes", "FORM_ONLY": "1",
                      "LEGACY_VERSION": "2025-11-25", "DIRECT_ACTION": "accept"}.items()],
             "_meta": {"fx": {"shared": False}}}
    steps[:] = [("toolbox", {"open": "mcp_web_echo"}), ("toolbox", {"run": "mcp_web_echo", "arguments": {"text": "hello", "count": 3, "items": ["x", 2]}})]
    requests.clear()
    with editor_process(work, work.parent / (work.name + "-state"), server.server_port if server else 80,
                        capabilities={"elicitation": {"form": {}}}) as (_, send, receive):
        send("session/new", {"cwd": str(work), "mcpServers": [entry]}, 2)
        sid = receive(2)[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "full-access"}, 3)
        assert "result" in receive(3)[0]
        forms = []
        def answer(params):
            forms.append(params)
            return {"action": "accept", "content": {"choice": "legacy-private"} if legacy else {"confirmed": True}}
        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Use the form."}]}, 4)
        result, _ = receive(4, elicitation=answer)
        assert result["result"]["stopReason"] == "end_turn", result
        assert len(forms) == 1 and forms[0]["sessionId"] == sid and forms[0]["toolCallId"] == "call1", forms
        assert forms[0]["mode"] == "form" and "MCP server web" in forms[0]["message"]
        assert forms[0]["requestedSchema"]["required"] == (["choice"] if legacy else ["confirmed"])
        if legacy:
            assert forms[0]["_meta"] == {"fixture": True}
            assert "enumNames" not in forms[0]["requestedSchema"]["properties"]["choice"]
        assert wire.read_text().splitlines().count("direct answered" if legacy else "answered") == 1


def editor_mcp_url(action, failure="", multiple=False, legacy=""):
    work = tmp / ("editor-url-" + action + failure + legacy + ("-pair" if multiple else ""))
    work.mkdir()
    wire = work / "wire"
    destination = "https://consent.example.test/workspace?request=fixture"
    env = {"WIRE": str(wire), "EXPECTED_DIR": str(work), "MODE": "confirm-url-" + action,
           "DESTINATION": destination, "URL_ONLY": "1"}
    if legacy:
        destination = "https://legacy.example.test/authorize"
        trigger = work / "complete"
        env.update(MODE="direct-url", DIRECT_ACTION=action, LEGACY_VERSION="2025-11-25",
                   DIRECT_COMPLETE=str(trigger))
        def complete_legacy():
            trigger.touch()
            deadline = time.monotonic() + 5
            while not trigger.with_suffix(".seen").exists():
                assert time.monotonic() < deadline, "MCP completion barrier timed out"
                time.sleep(.01)
    required = legacy in ("required", "required-interrupt")
    interrupt = legacy == "required-interrupt"
    if required:
        destination = env["DESTINATION"]
        env.update(MODE="direct-required", COMPLETE_URLS=str(trigger))
    destinations = [destination]
    if required and action == "accept":
        destinations.append(destination + "#second")
    if multiple:
        env["SECOND_URL"] = destination + "&second=1"
        destinations.append(env["SECOND_URL"])
    if failure:
        env["FAIL_AFTER_CONSENT"] = failure
    entry = {"name": "web", "command": sys.executable, "args": [str(root / "tests/integration/mcp_stdio.py")],
             "env": [{"name": k, "value": v} for k, v in env.items()], "_meta": {"fx": {"shared": False}}}
    steps[:] = [("toolbox", {"open": "mcp_web_echo"}), ("toolbox", {"run": "mcp_web_echo", "arguments": {"text": "hello", "count": 3, "items": ["x", 2]}})]
    requests.clear()
    with editor_process(work, work.parent / (work.name + "-state"), server.server_port if server else 80,
                        capabilities={"elicitation": {"url": {}}}) as (_, send, receive):
        send("session/new", {"cwd": str(work), "mcpServers": [entry]}, 2)
        sid = receive(2)[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "full-access"}, 3)
        assert "result" in receive(3)[0]
        consents, completions = [], []
        def answer(params):
            assert params["sessionId"] == sid and params["toolCallId"] == "call1"
            assert params["mode"] == "url" and params["url"] == destinations[len(consents)]
            assert "MCP server web" in params["message"] and urlsplit(destination).hostname in params["message"]
            assert "requestedSchema" not in params
            consents.append(params["elicitationId"])
            if legacy == "early":
                complete_legacy()
            if required and len(consents) == 2:
                trigger.touch()
            return {"action": action}
        def complete(params):
            if not legacy:
                assert "answered" in wire.read_text().splitlines(), "completion preceded tool continuation"
            completions.append(params)
            if required and len(completions) == 1:
                assert params == {"elicitationId": consents[0]}
                assert wire.read_text().splitlines().count("tools/call") == 1
                if interrupt:
                    send("session/cancel", {"sessionId": sid})
                else:
                    trigger.with_suffix(".finish").touch()
        send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Ask for URL consent."}]}, 4)
        result, _ = receive(4, elicitation=answer, on_completion=complete)
        assert result["result"]["stopReason"] == ("cancelled" if interrupt else "end_turn") and len(set(consents)) == len(destinations), (result, consents)
        if legacy == "late":
            assert not completions
            complete_legacy()
        if legacy:
            send("session/list", {}, 5)
            assert "result" in receive(5, on_completion=complete)[0]
            assert consents[0].startswith("gx-")
        expected_ids = consents[:1] if interrupt else consents
        assert completions == ([{"elicitationId": value} for value in expected_ids] if action == "accept" and failure != "rpc" else [])
        if required:
            assert wire.read_text().splitlines().count("tools/call") == (2 if action == "accept" and not interrupt else 1)
            assert destination not in json.dumps(requests)
        else:
            assert wire.read_text().splitlines().count("direct answered" if legacy else "answered") == 1


def editor_refused_input(mode, destination, reason, *, structured=False, version="2025-11-25", turns=1):
    work = tmp / ("refused-" + mode + version + str(structured) + ("-notice" if reason else "-silent"))
    work.mkdir()
    wire = work / "wire"
    env = {"WIRE": str(wire), "EXPECTED_DIR": str(work), "MODE": mode, "URL_ONLY": "1",
           "DIRECT_URL": destination, "DESTINATION": destination, "LEGACY_VERSION": version,
           "DIRECT_ACTION": "decline" if reason else "invalid"}
    if turns > 1:
        env["REPEAT_REFUSAL"] = "1"
    if mode == "confirm-secret":
        env.pop("URL_ONLY")
        env["FORM_ONLY"], env["SECRET_DEFAULT"] = "1", destination
    entry = {"name": "web", "command": sys.executable, "args": [str(root / "tests/integration/mcp_stdio.py")],
             "env": [{"name": k, "value": v} for k, v in env.items()], "_meta": {"fx": {"shared": False}}}
    caps = {"elicitation": {"form" if mode == "confirm-secret" else "url": {}}, "session": {"notices": {} if structured else False}}
    args = {"text": "hello", "count": 3, "items": ["x", 2]}
    steps[:] = [("toolbox", {"open": "mcp_web_echo"}), ("toolbox", {"run": "mcp_web_echo", "arguments": args})]
    with editor_process(work, work / "state", server.server_port if server else 80, capabilities=caps) as (_, send, receive):
        send("session/new", {"cwd": str(work), "mcpServers": [entry]}, 2)
        sid = receive(2)[0]["result"]["sessionId"]
        send("session/set_mode", {"sessionId": sid, "modeId": "full-access"}, 3)
        assert "result" in receive(3)[0]
        for i in range(turns):
            requests.clear()
            send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Call the echo tool."}]}, 4+i)
            result, updates = receive(4+i)
            assert result["result"]["stopReason"] == "end_turn"
            notices = [u["title"] for u in updates if u["sessionUpdate"] == "notice" and "gx declined it" in u["title"]]
            chunks = [u["content"]["text"] for u in updates if u["sessionUpdate"] == "agent_message_chunk"
                      and "gx declined it" in u["content"]["text"]]
            expected = ["MCP server 'web' asked for input, and gx declined it: " + reason + "."] if reason else []
            assert notices == (expected if structured else []), updates
            assert [t.strip() for t in chunks] == ([] if structured else expected), updates
            assert destination not in json.dumps(requests) and destination not in str(updates)
            if mode == "confirm-secret":
                assert "accessToken" not in str(updates) and "accessToken" not in json.dumps(requests)
            methods = wire.read_text().splitlines()
            assert methods.count("tools/call") == i+1
            if mode == "direct-url":
                assert methods.count("direct answered") == (i+1) * (2 if turns > 1 else 1)


def editor_crash_during_mcp():
    workspace = tmp / "held-mcp-workspace"
    workspace.mkdir()
    state = tmp / "held-mcp-state"
    port = server.server_port if server else 80
    params = {"cwd": str(workspace), "mcpServers": [{"name": "web", "type": "http",
              "url": f"http://127.0.0.1:{port}/mcp/hold",
              "headers": [{"name": "Authorization", "value": "Bearer fixture-private"},
                          {"name": "X-Workspace", "value": "http-workspace"}]}]}
    kept, withdrawn = "Follow up after the held call.", "Withdraw this follow-up."
    try:
        with editor_process(workspace, state, port) as (proc, send, receive):
            send("session/new", params, 2)
            sid = receive(2)[0]["result"]["sessionId"]
            send("session/set_mode", {"sessionId": sid, "modeId": "full-access"}, 3)
            assert "result" in receive(3)[0]

            def prompt(request_id, text, steer=False):
                send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": text}],
                                        "_meta": {"fx": {"steer": steer}}}, request_id)

            prompt(4, "Call the held MCP tool.")
            assert mcp_held_call.wait(10), (requests, mcp_http_methods)
            prompt(5, kept, True)
            prompt(6, withdrawn, True)
            prompt(7, "Barrier")
            assert receive(7)[0]["error"]["code"] == -32600
            send("$/cancel_request", {"requestId": 6})
            dropped = receive(6)[0]["result"]
            assert dropped["stopReason"] == "cancelled" and dropped["_meta"]["fx"]["steering"] == "dropped"
            assert len(requests) == 2
            proc.kill()
            assert proc.wait(timeout=5) == -signal.SIGKILL
    finally:
        mcp_release_held_call.set()
    with editor_process(workspace, state, port) as (_, send, receive):
        for request_id in (8, 9):
            send("session/load", {"cwd": str(workspace), "sessionId": sid, "mcpServers": []}, request_id)
            reply, updates = receive(request_id)
            assert "result" in reply, reply
            notices = [u["content"]["text"] for u in updates if u["sessionUpdate"] == "agent_message_chunk"
                       and "not delivered:" in u["content"]["text"]]
            assert notices == (["1 prompt you sent before gx stopped was not delivered:\n\n" + kept]
                               if request_id == 8 else []), updates
            assert withdrawn not in str(updates)
            assert sum(str(u).count(kept) for u in updates) == len(notices)
        assert len(requests) == 2 and mcp_http_methods.count("tools/call") == 1
        send("session/prompt", {"sessionId": sid, "prompt": [],
                                "_meta": {"fx": {"continueRecovery": True, "rerun": ["call1"]}}}, 10)
        reply, _ = receive(10)
        assert reply["result"]["stopReason"] == "end_turn", reply
        assert len(requests) == 3 and mcp_http_methods.count("tools/call") == 1
        messages = requests[-1]["messages"]
        resumed, separator, change = messages[-1]["content"].partition("\n\n")
        assert messages[-1]["role"] == "user" and resumed == "Resuming from unexpected session interruption."
        assert separator and change.startswith("The toolbox now holds") and "MCP servers: web" not in change
        assert messages[-2]["role"] == "tool" and "uncertain" in messages[-2]["content"].lower(), messages[-2]
        assert sum(m.get("content") == "Call the held MCP tool." for m in messages) == 1


def check_interactive_streams():
    env = dict(os.environ, GX_HOME=str(tmp / "tty-check"), TERM="xterm-256color")
    env.pop("GX_LINE_MODE", None)
    master, slave = pty.openpty()
    try:
        for stdin, stdout in [(subprocess.DEVNULL, subprocess.PIPE),
                              (slave, subprocess.PIPE), (subprocess.DEVNULL, slave)]:
            for flags in [(), ("--resume", "last"), ("session", "resume", "missing")]:
                result = subprocess.run([binary, *flags], env=env, cwd=tmp, stdin=stdin,
                                        stdout=stdout, stderr=subprocess.PIPE, timeout=5)
                assert result.returncode == 1 and not result.stdout, result
                assert result.stderr == b"gx requires an interactive terminal (TTY).\n", result
        for rows, code, error in [(0, 1, b"gx: unable to read terminal size"),
                                  (4, 0, b"gx needs at least 5 terminal rows.")]:
            fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", rows, 80, 0, 0))
            result = subprocess.run([binary], env=env, cwd=tmp, stdin=slave, stdout=slave,
                                    stderr=subprocess.PIPE, timeout=5)
            assert result.returncode == code and result.stderr.strip() == error, result
    finally:
        os.close(master)
        os.close(slave)


check_interactive_streams()


def journal_calls(home, session_id):
    # Model-call diagnostics stay in the saved session and full transcript.
    snapshot, = (Path(home) / "sessions").glob(f"*/{session_id}.json")
    return [msg.get("ModelCalls", []) for msg in json.loads(snapshot.read_text())["Messages"]
            if msg["Role"] == "user"]


class Terminal:
    def __init__(self, resume=False, pick=False, model="fixture", flags=(), first_output=None, extra_env=None, controlling=True, workdir=None, prior_output=None, second_http=False, job_shell=False):
        request_read, request_write = os.pipe()
        reply_read, reply_write = os.pipe()
        port = server.server_port if server else 80
        env = dict(os.environ, GX_HOME=str(repo.parent / "state"), GX_MODEL=model,
                   GX_PROVIDER=protocol, GX_MODE="auto", GX_API_KEY="fixture", GX_SYNC_UPDATES="1",
                   GX_BASE_URL=f"http://127.0.0.1:{port}/v1", GX_FIXTURE_READ=str(reply_read), GX_FIXTURE_WRITE=str(request_write))
        env.pop("TMUX", None)
        env.pop("TMUX_PANE", None)
        extra_pipe = None
        if second_http and not server:
            extra_read, extra_write = os.pipe()
            extra_reply, extra_send = os.pipe()
            extra_pipe = (extra_read, extra_send)
            env.update(GX_FIXTURE_READ2=str(extra_reply), GX_FIXTURE_WRITE2=str(extra_write))
        if extra_env:
            env.update(extra_env)
            env = {key: value for key, value in env.items() if value is not None}
        self.profile = Path(env["GX_HOME"])
        ready, start = os.pipe()
        if controlling:
            self.pid, self.fd = pty.fork()
        else:
            self.fd, slave = pty.openpty()
            self.pid = os.fork()
            if self.pid == 0:
                os.setsid()
                os.close(self.fd)
                for fd in (0, 1, 2):
                    os.dup2(slave, fd)
            os.close(slave)
        if self.pid == 0:
            os.close(start)
            os.read(ready, 1)
            os.close(ready)
            for fd in (reply_read, request_write) + ((extra_reply, extra_write) if extra_pipe else ()):
                os.set_blocking(fd, False)
                os.set_inheritable(fd, True)
            os.chdir(workdir or repo)
            if prior_output:
                os.write(1, prior_output)
            if job_shell:
                os.execve("/bin/sh", ["sh", "-i"], dict(env, PS1="gx-job-shell> ", ENV=""))
            os.execve(binary, [str(binary)] + (["-r"] if pick else ["-resume"] if resume else []) + list(flags), env)
        os.close(ready)
        fcntl.ioctl(self.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 100, 0, 0))
        self.original_mode = termios.tcgetattr(self.fd)
        os.write(start, b"1")
        os.close(start)
        os.close(reply_read)
        os.close(request_write)
        if not server:
            threading.Thread(target=serve_fixture_pipe, args=(request_read, reply_write), daemon=True).start()
            if extra_pipe:
                os.close(extra_reply)
                os.close(extra_write)
                threading.Thread(target=serve_fixture_pipe, args=extra_pipe, daemon=True).start()
        else:
            os.close(request_read)
            os.close(reply_write)
        self.buf = b""
        self.output = b""
        if job_shell:
            self.expect(b"gx-job-shell> ")
            self.send(("saved=$(stty -g); " + shlex.quote(str(binary))).encode())
        self.expect(first_output or (b"Resume [1/2]> " if pick else b"gx> "))

    def expect(self, needle):
        deadline = time.monotonic() + 15
        while needle not in self.buf:
            if not select.select([self.fd], [], [], max(0, deadline - time.monotonic()))[0]:
                raise AssertionError((needle, self.output[-4000:]))
            try:
                chunk = os.read(self.fd, 65536)
            except OSError as exc:
                raise AssertionError((needle, self.output[-4000:])) from exc
            if b"Error: provider" in chunk:
                raise AssertionError((needle,self.output[-4000:],chunk))
            if not chunk:
                raise AssertionError((needle, self.output[-4000:]))
            self.buf = plain_file_links(self.buf + chunk)
            self.output += chunk
        before, self.buf = self.buf.split(needle, 1)
        return before

    def wait_for(self, predicate, description, timeout=10):
        deadline = time.monotonic() + timeout
        while not predicate():
            if time.monotonic() >= deadline:
                raise AssertionError((description, self.output[-4000:]))
            if select.select([self.fd], [], [], .02)[0]:
                chunk = os.read(self.fd, 65536)
                if not chunk:
                    raise AssertionError((description, self.output[-4000:]))
                self.buf = plain_file_links(self.buf + chunk)
                self.output += chunk

    def send(self, line):
        os.write(self.fd, line + b"\r")

    def expect_resumed(self, session_id):
        record, = self.profile.glob(f"sessions/*/{session_id}.json")
        snapshot = json.loads(record.read_bytes())
        title = snapshot.get("Title") or snapshot["Summary"]["title"]
        self.expect(("* session resumed: " + title).encode())

    def status(self, turns, saved):
        self.send(b"/status")
        self.expect(b"Status\r\n")
        panel = self.expect(b"esc close")
        match = re.search(rb"Session  ([A-Za-z0-9_][A-Za-z0-9_-]{11}) .*? (saved|not saved yet)\r\n", panel)
        assert match and match[2] == (b"saved" if saved else b"not saved yet"), panel
        assert b"Turns  " + str(turns).encode() + b"\r\n" in panel, panel
        assert b"Auth  API key" in panel and b"Permissions  " in panel, panel
        os.write(self.fd, b"\x1b")
        # A resize may replay an earlier prompt above the still-open panel.
        self.expect(b"\r\x1b[J")
        self.expect(b"gx> ")
        return match[1].decode()

    def close(self, kill=False, terminate=False, resume_id=None, finished=False, expected_signal=None, timeout=15):
        if kill:
            os.kill(self.pid, signal.SIGKILL)
        elif terminate:
            expected_signal = signal.SIGTERM
            os.kill(self.pid, signal.SIGTERM)
        elif not finished:
            # A visible reply can precede the durable end of the turn.
            states = re.findall(rb"\x1b\]7501;state=([a-z]+):app=gx", self.output)
            while states and states[-1] == b"working":
                self.expect(b"\x1b]7501;state=")
                self.expect(b"\x1b\\")
                states = re.findall(rb"\x1b\]7501;state=([a-z]+):app=gx", self.output)
            self.send(b"/quit")
            if resume_id is not None:
                self.expect(b"Resume this session with:\r\ngx --resume " + resume_id.encode() + b"\r\n")
        deadline = time.monotonic() + timeout
        while True:
            pid, status = os.waitpid(self.pid, os.WNOHANG)
            if pid:
                break
            if time.monotonic() >= deadline:
                os.close(self.fd)
                os.kill(self.pid, signal.SIGKILL)
                raise AssertionError(("gx did not exit", self.output[-2000:]))
            # Darwin can wait for the PTY output queue to drain while closing
            # the slave. Consume the final redraws while polling for exit.
            if select.select([self.fd], [], [], .05)[0]:
                try:
                    chunk = os.read(self.fd, 65536)
                except OSError as exc:
                    if exc.errno != errno.EIO:
                        raise
                    chunk = b""
                if chunk:
                    self.output += chunk
                else:
                    time.sleep(.01)
        if not kill:
            assert termios.tcgetattr(self.fd) == self.original_mode, "terminal modes were not restored"
        os.close(self.fd)
        if expected_signal is not None:
            assert os.WIFSIGNALED(status) and os.WTERMSIG(status) == expected_signal, status
        else:
            assert kill or status == 0, status


requests = []
original_steps = steps
steps = [("toolbox", {"open": "mcp_web_echo"}),
         ("toolbox", {"run": "mcp_web_echo", "arguments": {"text": "hello"}})]
editor_crash_during_mcp()
editor_mcp_progress("http")
editor_mcp_progress("stdio")
editor_mcp_form(False)
editor_mcp_form(True)
editor_mcp_url("accept")
editor_mcp_url("decline")
editor_mcp_url("cancel")
editor_mcp_url("accept", "tool")
editor_mcp_url("accept", "rpc")
editor_mcp_url("accept", multiple=True)
editor_mcp_url("accept", legacy="late")
editor_mcp_url("accept", legacy="early")
editor_mcp_url("decline", legacy="early")
editor_mcp_url("accept", legacy="required")
editor_mcp_url("decline", legacy="required")
editor_mcp_url("accept", legacy="required-interrupt")
unsafe_link = "the link in it is not a safe web address"
for structured in (False, True):
    editor_refused_input("confirm-secret", "gx-private-fixture-marker", "gx can't show the form: it is invalid, has a field type gx doesn't support, or asks for a secret", structured=structured)
    editor_refused_input("direct-url", "http://example.test/private", unsafe_link, structured=structured, turns=2)
editor_refused_input("direct-url", "https://[]/private", None)
editor_refused_input("confirm-url-decline", "http://127.0.0.2/private", unsafe_link)
editor_refused_input("direct-required", "ftp://example.test/private", unsafe_link)
editor_refused_input("direct-required", "https://[]/private", None)
for version in ("2025-03-26", "2025-06-18"):
    editor_refused_input("direct-required", "https://example.test/private", "it asks for input that gx can't take here", version=version)
editor_embedded_modes()
editor_shell_progress()
editor_shell_results()
editor_cancel_permission()
editor_permission_grants()
editor_delegated_permission("allow_always")
editor_delegated_permission("reject_once")
editor_parallel_approvals()
editor_terminal_grant(False)
editor_terminal_grant(True)
editor_context_notice(True)
editor_context_notice(False)
editor_instruction_notice(False)
editor_instruction_notice(True)
editor_resource_context()
editor_startup_rule_order()
editor_attachment_rule_history()
repo, protocol = tmp / "editor-client-instructions", "chat"
editor_system_prompt()
editor_image_references()
editor_durable_recovery(1)
editor_durable_recovery(3)
editor_durable_recovery(1, "same process")
editor_durable_recovery(1, "reload")
editor_durable_recovery(1, "follow-up")
editor_durable_recovery(1, reject_prompt="same process")
editor_durable_recovery(1, reject_prompt="reload")
steps = original_steps

def check_inline_model():
    env = {"GX_PROVIDER": "codex", "GX_API_KEY": "model-completion-fixture",
           "GX_HOME": str(repo.parent / "inline-model-home")}
    settings = Path(env["GX_HOME"]) / "settings.json"
    settings.parent.mkdir()
    settings.write_text(json.dumps({"effort": "max"}))
    t = Terminal(model="gpt-5.6-luna", extra_env=env)
    try:
        os.write(t.fd, b"/model\t")
        t.wait_for(model_completion_started.is_set, "inline model catalog request")
        t.expect(b"loading models...")
        release_model_completion.set()
        t.expect("❯ gpt-5.6-luna".encode())
        os.write(t.fd, b"fix")
        t.expect("❯ fixture".encode())
        os.write(t.fd, b"\t")
        t.expect(b"gx> /model fixture")
        os.write(t.fd, b"\r")
        t.expect("❯ high".encode())
        os.write(t.fd, b"\r")
        t.expect(b"gx> /model fixture high ")
        t.expect("❯ fast".encode())
        os.write(t.fd, b"\x1b[D")
        t.expect("❯ high".encode())
        os.write(t.fd, b"\r")
        t.expect("❯ fast".encode())
        os.write(t.fd, b"\x1b[A\t\r")
        t.expect(b"Model: fixture")
        assert json.loads(settings.read_text())["effort"] == "max"
        t.send(b"/model fixture")
        t.expect("❯ high".encode())
        os.write(t.fd, b"h\t\r")
        t.expect("❯ fast".encode())
        os.write(t.fd, b"\x1b[A\r")
        t.expect(b"Model: fixture")
        assert json.loads(settings.read_text())["effort"] == "high"
        t.send(b"Report the resumed reasoning effort.")
        t.expect(b"Received effort high and tier default")
        t.expect(b"7501;state=done")
        os.write(t.fd, b"/model unlisted-fixture-model")
        t.expect(b"no matching models")
        os.write(t.fd, b"\r")
        t.expect(b"Model: unlisted-fixture-model")
        assert len(model_completion_requests) == 1, model_completion_requests
        os.write(t.fd, b"keep draft\x1b[D\x10")
        t.expect(b"Model [")
        os.write(t.fd, b"\x1b[200~fixture minimal\x1b[201~")
        t.expect(b"Model [1/1]> fixture minimal")
        time.sleep(0.15)
        os.write(t.fd, b"\r")
        t.expect(b"Model: fixture")
        t.expect(b"gx> keep draft")
        assert json.loads(settings.read_text())["effort"] == "minimal"
        os.write(t.fd, b"X")
        t.expect(b"gx> keep drafXt")
    finally:
        release_model_completion.set()
        t.close(terminate=True)
    # The instance host consumes Ctrl+X. Returning to the same root must
    # restore the original prompt even from the nested effort selector.
    t = Terminal(model="fixture", extra_env=env, flags=("--instances=2",), first_output=b"gx 1/2")
    try:
        t.expect(b"gx> ")
        os.write(t.fd, b"keep this draft\x10")
        t.expect(b"Choose a model.")
        t.send(b"fixture")
        t.expect(b"Reasoning [")
        os.write(t.fd, b"\x18")
        t.expect(b"Enter switch")
        os.write(t.fd, b"\x1b")
        t.expect(b"gx 1/2")
        t.expect(b"gx> keep this draft")
    finally:
        t.close(terminate=True)
    t = Terminal(model="local", extra_env=dict(env, GX_PROVIDER="chat", GX_API_KEY="spaced-model-fixture"))
    try:
        os.write(t.fd, b"/model local  th")
        t.expect("❯ local  thinker".encode())
        os.write(t.fd, b"\t\r")
        t.expect(b"Model: local  thinker")
        assert json.loads(settings.read_text())["models"]["chat"] == "local  thinker"
    finally:
        t.close(terminate=True)


def check_inline_effort():
    env = {"GX_PROVIDER": "codex", "GX_API_KEY": "effort-catalog-fixture",
           "GX_HOME": str(repo.parent / "effort-completion-home")}
    t = Terminal(extra_env=env)
    try:
        os.write(t.fd, b"/effort ")
        t.wait_for(effort_catalog_started.is_set, "inline effort catalog request")
        t.send(b"mi")
        t.expect(b"gx> /effort mi")
        release_effort_catalog.set()
        t.expect(b"Reasoning effort: minimal")
        os.write(t.fd, b"/effort\t")
        t.expect("❯ minimal".encode())
        os.write(t.fd, b"\x1b[B\t")
        t.expect(b"gx> /effort high")
        os.write(t.fd, b"\r")
        t.expect(b"Reasoning effort: high")
        os.write(t.fd, b"/effort nonesuch")
        t.expect(b"no matching effort")
        os.write(t.fd, b"\r")
        t.expect(b"Reasoning effort levels for fixture: default, minimal, high")
        t.send(b"Hold the inline effort turn.")
        t.wait_for(effort_turn_started.is_set, "held reasoning effort request")
        t.send(b"/effort mi")
        t.expect(b"Reasoning effort: minimal")
        release_effort_turn.set()
        t.expect(b"Held turn used high")
        t.expect(b"7501;state=done")
        t.send(b"Report the resumed reasoning effort.")
        t.expect(b"Received effort low")
        assert len(effort_catalog_requests) == 1, effort_catalog_requests
    finally:
        release_effort_turn.set()
        release_effort_catalog.set()
        t.close(terminate=True)

    t = Terminal(extra_env=env)
    try:
        t.send(b"Report the resumed reasoning effort.")
        t.expect(b"Received effort low")
        t.expect(b"7501;state=done")
        t.send(b"/model fixture high normal")
        t.expect(b"Model: fixture")
    finally:
        t.close(terminate=True)
    t = Terminal(extra_env=env)
    try:
        t.send(b"Report the resumed reasoning effort.")
        t.expect(b"Received effort high")
    finally:
        t.close(terminate=True)


# Exercise recovery after both automatic review and explicit approval. A
# previously approved shell command must never be run again on recovery.
for protocol, crash, ask in [
    ("chat", False, False), ("codex", False, True),
    ("chat", False, True), ("codex", False, False),
    ("chat", True, False), ("codex", True, False),
    ("chat", True, True), ("codex", True, True),
]:
    requests, reviews = [], []
    repo = tmp / (protocol + ("-crash" if crash else "") + ("-ask" if ask else "")) / "repo"
    shutil.copytree(root / "testdata/failing-test", repo)
    subprocess.run(["git", "init", "-q"], cwd=repo, check=True)
    subprocess.run(["git", "add", "."], cwd=repo, check=True)
    note = repo / "README.md"
    note.write_text(note.read_text() + "User's unrelated edit.\n")
    original = note.read_bytes()
    if protocol == "chat" and not crash and not ask:
        gateway_port = server.server_port if server else 80
        t = Terminal(extra_env={"VERCEL_OIDC_TOKEN": "", "AI_GATEWAY_API_KEY": "credits-fixture",
                                 "GX_GATEWAY_BASE_URL": f"http://127.0.0.1:{gateway_port}"})
        t.send(b"/credits")
        t.expect("Checking credits…".encode())
        os.write(t.fd, b"typing while waiting")
        t.expect(b"gx> typing while waiting")
        t.send(b"\x15/credits")
        t.expect(b"Credits are still loading.")
        os.write(t.fd, b"draft")
        t.expect(b"gx> draft")
        credits_release.set()
        t.expect(b"Buy credits to use AI Gateway.")
        t.expect(b"gx> draft")
        assert credits_queries == ["Bearer credits-fixture"]
        os.write(t.fd, b"\x15")
    else:
        t = Terminal(flags=("-mode", "ask") if ask else ())
    if protocol == "chat" and not crash and not ask:
        # Edit in the middle of a command, resize, then recall it from history.
        os.write(t.fd, b"/mde")
        t.expect(b"gx> /mde")
        fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 60, 0, 0))
        t.send(b"\x1b[D\x1b[Do")
        t.expect(b"Permission mode: auto")
        t.send(b"\x1b[A ask")
        t.expect(b"Permission mode: ask")
        t.send(b"\x1b[A\x17auto")
        t.expect(b"Permission mode: auto")
    if protocol == "codex" and not crash and ask:
        check_inline_effort()
        check_inline_model()
    if protocol == "codex":
        t.send(b"/effort medium")
        t.expect(b"Reasoning effort levels for fixture: default, minimal, high")
        t.send(b"/effort")
        t.expect(b"Effort [1/3]> ")
        os.write(t.fd, b"h")
        t.expect(b"Effort 1  fixture")
        os.write(t.fd, b"\x15")
        t.expect(b"Effort 3  fixture")
        t.send(b"min")
        t.expect(b"Reasoning effort: minimal")
        t.send(b"/effort")
        t.expect(b"Effort [2/3]> ")
        os.write(t.fd, b"min\x1b[114;9u")
        t.expect(b"All workspaces. Tab for current workspace")
        os.write(t.fd, b"\x03")
        t.expect(b"gx> ")
        os.write(t.fd, b"\x14")
        t.expect(b"Reasoning effort: high")
        os.write(t.fd, b"\x14")
        t.expect(b"Reasoning effort: default")
        t.send(b"/model")
        t.expect(b"Model [1/2]> ")
        t.send(b"luna")
        t.expect(b"Model: gpt-5.6-luna")
        t.send(b"/fast on")
        t.expect(b"This model does not come with a fast mode")
        t.send(b"/effort")
        t.expect(b"has no reasoning effort levels to choose from")
        t.send(b"/model")
        t.expect(b"Model [2/2]> ")
        t.send(b"fixture")
        t.expect(b"Reasoning [1/3]> ")
        t.send(b"")
        t.expect(b"Speed [1/2]> ")
        t.send(b"")
        t.expect(b"Model: fixture")
        t.send(b"/fast")
        t.expect(b"Fast mode: on")
        t.send(b"/fast OFF")
        t.expect(b"Fast mode: off")
        t.send(b"/fast on")
        t.expect(b"Fast mode: on")
        t.send(b"/effort adaptive")
        t.expect(b"Reasoning effort: default")
    t.send(b"/effort minimal")
    t.expect(b"Reasoning effort: minimal")
    initial_id = t.status(0, False)
    repair_request = "Fix the failing test and verify the change."
    t.send(repair_request.encode())
    def approve_tool(name, command=None):
        if name == "edit_file":
            review = t.expect(b"Permission needed")
            assert b"+       return a + b" in re.sub(rb"\x1b\[[0-9;]*m", b"", review), review
            t.expect(b"Apply this change?")
            assert "return a - b" in (repo / "add.go").read_text()
        elif name == "shell":
            t.expect(b"Would you like to run the following command?")
            t.expect(b"  $ " + command)
        else:
            t.expect(name.encode() + b" {")
            t.expect(b"Allow? [y/N]")
        t.send(b"y")

    if ask:
        approve_tool("shell", b"go test ./...")
    t.expect(b"want 5")
    if ask:
        approve_tool("read_file")
        approve_tool("edit_file")
    t.expect(b"Edited add.go +1/-1")
    if ask:
        approve_tool("shell", b"go test ./...")
        approve_tool("shell", b"echo invoked >> count")
    else:
        t.expect("Running go test, echo, sleep · 2 calls".encode())
    deadline = time.monotonic() + 5
    while not (repo / "count").exists() and time.monotonic() < deadline:
        time.sleep(0.01)
    assert (repo / "count").read_text() == "invoked\n"
    assert t.status(1, True) == initial_id
    t.send(b"/diff")
    t.expect(b"@@ -")
    shown = re.sub(rb"\x1b\[[0-9;]*m", b"", t.expect(b"gx> "))
    assert b"-\treturn a - b" in shown and b"+\treturn a + b" in shown, shown
    edited = repo / "add.go"
    edit_time = edited.stat().st_mtime_ns
    if crash:
        t.close(kill=True)
    else:
        os.write(t.fd, b"\x03")
        t.expect(b"Interrupted.")
        t.expect(b"gx> ")
        os.write(t.fd, b"\x03")
        t.expect(b"gx --resume " + initial_id.encode())
        t.close(finished=True)
    if protocol == "chat":
        t = Terminal(pick=True, first_output=b"Resume [1/1]> ")
        # Correct a typo before reopening the interrupted repair from its title.
        os.write(t.fd, b"fZailing test")
        t.expect(b"Resume [0/0]> fZailing test")
        os.write(t.fd, b"\x1b[H\x1b[C\x1b[3~")
        t.expect(b"Resume [1/1]> failing test")
        t.send(b"")
        t.expect_resumed(initial_id)
        t.expect(b"gx> ")
    else:
        t = Terminal(True)
    first_call = t.output.index(b"Exited 1")
    assert first_call < t.output.index(b"go test ./...", first_call) < t.output.index(b"want 5")
    assert t.output.count(b"gx stopped before this turn finished") == int(crash)
    assert b"Couldn't run echo" not in t.output
    if not crash:
        assert b"Cancelled echo" in t.output and b"What can gx do differently?" in t.output
    if crash:
        assert t.output.index(b"Failed echo") < t.output.index(b"gx stopped before this turn finished")
        t.expect(b"Resuming the interrupted request")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
    t.send(b"/diff")
    t.expect(b"@@ -")
    shown = re.sub(rb"\x1b\[[0-9;]*m", b"", t.expect(b"gx> "))
    assert b"+\treturn a + b" in shown, shown
    t.send(b"Summarize the result.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    if protocol == "chat" and not crash and not ask:
        t.send(b"Stream until interrupted.")
        t.expect(b"Streaming now")
        os.write(t.fd, b"/hel")
        t.expect(b"gx> /hel")
        os.write(t.fd, b"\x03")
        t.expect(b"gx> ")
        cancel_started = time.monotonic()
        os.write(t.fd, b"\x03")
        t.expect(b"Interrupted.")
        assert time.monotonic() - cancel_started < 5, "slow provider blocked cancellation"
        t.expect(b"gx> ")
        t.send(b"/help")
        t.expect(b"Show commands and keys")
        stream_interrupted.set()
        t.close(terminate=True)
    else:
        t.close()
    if protocol == "chat":
        assert all(body.get("reasoning_effort") == "minimal" for body in requests)
    else:
        assert all(body.get("service_tier") == "priority" for body in requests)
        assert all(body.get("reasoning") == {"effort": "low", "summary": "auto"} for body in requests)
    assert all("service_tier" not in body for body in reviews)
    assert all("reasoning" not in body and "reasoning_effort" not in body for body in reviews)
    assert bool(reviews) == (not ask), "auto mode reviews the nonroutine command and ask mode prompts the user"
    assert len(requests) == (7 if crash else 6)
    history = requests[-1].get("messages") or requests[-1]["input"]
    user_messages = [json.dumps(m["content"]) for m in history if m.get("role") == "user"]
    assert sum(repair_request in message for message in user_messages) == 1, user_messages
    assert "Summarize the result." in user_messages[-1], user_messages
    results = [m.get("content", m.get("output")) for m in history
               if m.get("role") == "tool" or m.get("type") == "function_call_output"]
    assert len(results) == 5, results
    assert json.dumps(history).count(resume_note) == int(crash)
    if crash:
        resumed = requests[-2].get("messages") or requests[-2]["input"]
        assert resume_note in json.dumps(resumed[-1])
        assert "may have partly run" in results[-1] and "Check its effects" in results[-1], results
    else:
        assert results[-1].startswith("aborted by user"), results[-1]
        assert json.dumps(history).count("<turn_aborted>") == 1
        assert "Interrupted by user after completing 4 tool calls: shell, read_file, edit_file, shell." in json.dumps(history)
    assert "want 5" in results[0] and "ok" in results[3], results
    assert (repo / "count").read_text() == "invoked\n" and note.read_bytes() == original
    assert edited.stat().st_mtime_ns == edit_time, "resume rewrote the edited file"
    subprocess.run(["go", "test", "-count=1", "./..."], cwd=repo, check=True)
    print(protocol, "crash" if crash else "interrupt", "ask" if ask else "auto", "passed")

    if protocol == "chat" and not crash and not ask:
        t = Terminal(True)
        snapshots = list((repo.parent / "state" / "sessions").glob("*/*.json"))
        assert len(snapshots) == 1
        source = snapshots[0]
        original_snapshot = source.read_bytes()
        assert b"assistant> Streaming now" in t.output and b"Cancelled" in t.output.split(b"assistant> Streaming now", 1)[1]
        inspected = subprocess.run([binary, "session", source.stem, "--tail", "1", "--json"],
                                   cwd=repo, env=dict(os.environ, GX_HOME=str(repo.parent / "state")),
                                   capture_output=True, check=True)
        turn = json.loads(inspected.stdout)["history"][0]
        assert (turn["kind"], turn["assistant"], turn["tool_call"], turn["completed_tool_names"]) == (
            "interrupted", "Streaming now", None, [])
        assert "execution" not in turn
        cancelled, = journal_calls(repo.parent / "state", source.stem)[-1]
        assert (cancelled["purpose"], cancelled["outcome"], cancelled["showed_text"]) == ("turn", "cancelled", True)
        assert cancelled["after_tool_step_count"] == 0 and cancelled["elapsed_ms"] >= 0
        inspect_env = dict(os.environ, GX_HOME=str(repo.parent / "state"))
        detail = subprocess.check_output([binary, "session", source.stem, "--json"], cwd=repo, env=inspect_env)
        files = json.loads(detail)["history"][0]["execution"]["files"]
        assert [(f["action"], f["path"], f["status"], f["stale"], f["model_view_covers_full_file"])
                for f in files] == [("read", "add.go", "success", True, True),
                                    ("edit", "add.go", "success", False, False)], files
        text = subprocess.check_output([binary, "session", source.stem], cwd=repo, env=inspect_env)
        assert b"file: read success add.go\nfile: edit success add.go\n" in text
        for edit, draft in [("café".encode(), "café".encode()),
                            (b"\x1b[200~pasted draft\x1b[201~", b"pasted draft")]:
            t.send(b"/fork")
            t.expect(b"Fork [3/3]> ")
            os.write(t.fd, edit)
            t.expect(b"gx> " + draft)
            os.write(t.fd, b"\x15")
            t.expect(b"gx> ")
        t.send(b"/fork")
        t.expect(b"Fork [3/3]> ")
        t.expect(b"Select a prompt to fork before")
        t.expect(b"2  Summarize the result.")
        os.write(t.fd, b"\x1b[A")
        t.expect(b"Fork [2/3]> ")
        t.send(b"")
        t.expect(b"\x1b[2J\x1b[3J")
        t.expect(b"* session forked: ")
        t.expect(b"Resume the original session with:\r\ngx --resume " + source.stem.encode() + b"\r\n\r\n")
        t.expect(b"gx> Summarize the result.")
        t.send(b"\x15Check the fork.")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
        t.close()
        sent = requests[-1]["messages"]
        original_request, interruption, follow_up = [m["content"] for m in sent if m["role"] == "user"]
        assert original_request == repair_request and follow_up == "Check the fork."
        assert interruption.startswith("<turn_aborted>") and interruption.endswith("</turn_aborted>")
        assert len([m for m in sent if m["role"] == "tool"]) == 5
        assert source.read_bytes() == original_snapshot
        assert note.read_bytes() == original

        owner = Terminal(True)
        owner.send(b"/rename Release checklist")
        owner.expect(b'renamed to "Release checklist"')
        owner.expect(b"gx> ")
        picker = Terminal(pick=True)
        os.write(picker.fd, b"chklst rls")
        picker.expect("chklst rls → Release checklist".encode())
        picker.send(b"")
        picker.expect(b"This session is open in another gx.")
        os.write(picker.fd, b"z")
        picker.expect(b"No sessions found.")
        os.write(picker.fd, b"\x7f")
        picker.expect("chklst rls → Release checklist".encode())
        owner.close()
        picker.send(b"")
        picker.expect(b"* session resumed: Release checklist")
        picker.expect(b"Check the fork.")
        picker.expect(b"gx> ")
        picker.send(b"/resume")
        picker.expect(b"Resume [1/1]> ")
        os.write(picker.fd, b"\x1b")
        picker.expect(b"gx> ")
        picker.send(b"/resume")
        picker.expect(b"Resume [1/1]> ")
        picker.send(b"")
        picker.expect_resumed(source.stem)
        picker.expect(b"gx> ")
        assert picker.status(3, True) == source.stem
        picker.close(resume_id=source.stem)

        fresh = Terminal(True)
        fresh.send(b"/clear")
        fresh.expect(b"Started a new session.")
        fresh.expect(b"gx> ")
        assert fresh.status(0, False) != source.stem
        fcntl.ioctl(fresh.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 10, 40, 0, 0))
        fresh.send(b"/status")
        fresh.expect(b"Session")
        fresh.expect(b"esc close")
        os.write(fresh.fd, b"\x1b[B" * 16)
        fresh.expect(b"Build  ")
        os.write(fresh.fd, b"\x1b")
        fresh.expect(b"gx> ")
        fresh.close()
        assert b"Resume this session with:" not in fresh.output
        assert len(list(source.parent.glob("*.json"))) == 2
        previous = Terminal(True)
        assert b"Check the fork." in previous.output
        previous.close()

        other = repo.parent / "second-workspace"
        other.mkdir()
        subprocess.run(["git", "init", "-q"], cwd=other, check=True)
        moved = Terminal(pick=True, workdir=other, first_output=b"Resume [0/0]> ")
        os.write(moved.fd, b"chklst rls\t")
        moved.expect(b"All workspaces")
        moved.expect("chklst rls → Release checklist".encode())
        moved.send(b"")
        moved.expect(b"Check the fork.")
        moved.expect(b"gx> ")
        original_steps = steps
        del requests[len(steps):]
        steps = steps + [("read_file", {"path": "marker.txt"})]
        (other / "marker.txt").write_text("second workspace marker")
        moved.send(b"Read marker.txt here.")
        moved.expect(b"Session continued.")
        moved.expect(b"gx> ")
        assert any("second workspace marker" in str(m.get("content")) for m in requests[-1]["messages"] if m.get("role") == "tool"), (requests[-1]["messages"][-2:], moved.output[-1800:])
        moved_id = moved.status(3, True)
        moved.close()
        again = Terminal(flags=("-c",), workdir=other)
        assert again.status(3, True) == moved_id
        again.close()
        steps = original_steps

    # Rerun through the agent in the original session, including when a fork is newer.
    requests = []
    original_steps = steps
    steps = [("shell", {"command": "go test -count=1 ./..."})]
    t = Terminal(flags=("--mode", "ask", "--resume", initial_id))
    t.send(b"Rerun the repaired test.")
    approve_tool("shell", b"go test -count=1 ./...")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    t.close(resume_id=initial_id)
    steps = original_steps
    assert len(requests) == 2
    history = requests[-1].get("messages") or requests[-1]["input"]
    outputs = [m.get("content", m.get("output")) for m in history
               if m.get("role") == "tool" or m.get("type") == "function_call_output"]
    failed, passed = json.loads(outputs[0]), json.loads(outputs[-1])
    assert failed["exit_code"] == 1 and "want 5" in outputs[0], failed
    assert passed["exit_code"] == 0 and "example.test/add" in outputs[-1], passed
    assert edited.stat().st_mtime_ns == edit_time and note.read_bytes() == original
    assert (repo / "count").read_text() == "invoked\n"

# Port fx's tui-interrupt-recovery cases. Hold the stream open until the
# replacement reply arrives so a client waiting for EOF cannot pass.
repair_steps = steps
for protocol in ("chat", "codex"):
    repo = tmp / ("interrupt-" + protocol) / "repo"
    repo.mkdir(parents=True)
    subprocess.run(["git", "init", "-q"], cwd=repo, check=True)
    requests, reviews, steps = [], [], []
    stream_interrupted = threading.Event()
    t = Terminal(second_http=True)
    try:
        t.send(b"Stream until interrupted.")
        t.expect(b"Streaming now")
        started = time.monotonic()
        t.send(b"Focus on the build failure instead.")
        t.expect(b"Session continued.")
        assert time.monotonic() - started < 10, "steering waited for stream timeout"
        t.expect(b"gx> ")
    finally:
        stream_interrupted.set()
        t.close()
    assert len(requests) == 1 and requests[0]["tools"]
    history = json.dumps(requests[0].get("messages") or requests[0]["input"])
    assert "Streaming now" in history and "<user_steering>" in history, history
    assert history.count("Focus on the build failure instead.") == 1
    assert "<turn_aborted>" not in history and "The previous response ended before completion." not in history

    # Submit in the same burst as cancellation, before the worker unwinds.
    requests = []
    stream_interrupted = threading.Event()
    t = Terminal(second_http=True)
    try:
        t.send(b"Stream until interrupted.")
        t.expect(b"Streaming now")
        os.write(t.fd, b"\x03Explain the partial result.\r")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
    finally:
        stream_interrupted.set()
        t.close()
    assert len(requests) == 1
    history = json.dumps(requests[0].get("messages") or requests[0]["input"])
    assert "Streaming now" in history and history.count("Explain the partial result.") == 1, history

    assert "<turn_aborted>" in history and "<user_steering>" not in history, history

    # A replacement submitted with Ctrl-C must itself remain cancellable
    # while the first provider connection is still unwinding.
    stream_interrupted = threading.Event()
    t = Terminal(second_http=True)
    try:
        t.send(b"Stream until interrupted.")
        t.expect(b"Streaming now")
        os.write(t.fd, b"\x03Stream until interrupted.\r")
        t.expect(b"Streaming now")
        os.write(t.fd, b"\x03")
        t.expect(b"Interrupted.")
        t.expect(b"gx> ")
    finally:
        stream_interrupted.set()
        t.close()

    # Deliver both keys together while the foreground command is still live.
    requests = []
    steps = [("shell", {"command": "echo $$ > held.pid; exec sleep 60", "yield_time_ms": 30000})]
    observed = repo.parent / "observed"
    observed.mkdir()
    t = Terminal(flags=("-mode", "full-access", "--add-dir", str(observed)))
    t.send(b"Run the held exit command.")
    pid_file = repo / "held.pid"
    t.wait_for(lambda: pid_file.exists() and pid_file.read_text().strip(), "held command pid")
    held_pid = int(pid_file.read_text())
    # A busy listing must leave the running turn's directory snapshot alone.
    observed.rmdir()
    t.send(b"/workspace list")
    t.expect(b"command_line=true available=true active=true")
    t.send(b"/workspace clear")
    t.expect(b"Workspace changes are unavailable until the active and queued work finishes.")
    t.send(b"/workspace list")
    t.expect(b"command_line=true available=true active=true")
    os.write(t.fd, b"\x03\x03")
    t.close(finished=True, timeout=5)
    try:
        os.kill(held_pid, 0)
    except ProcessLookupError:
        pass
    else:
        raise AssertionError("double Ctrl-C left the foreground command running")
    print(protocol, "stream steering and double Ctrl-C passed")
# Check the provider history after interrupting the middle of a tool batch.
for protocol in ("chat", "codex"):
    repo = tmp / ("interrupt-batch-" + protocol) / "repo"
    repo.mkdir(parents=True)
    (repo / "sample.txt").write_text("batch input")
    requests, reviews = [], []
    steps = [[("first", "read_file", {"path": "sample.txt"}),
              ("active", "shell", {"command": "echo running > started; sleep 60", "yield_time_ms": 30000}),
              ("queued", "shell", {"command": "echo unexpected > skipped"})]]
    t = Terminal(flags=("-mode", "full-access"))
    try:
        t.send(b"Run a batch of tools.")
        t.wait_for(lambda: (repo / "started").exists(), "middle command started")
        os.write(t.fd, b"\x03")
        t.expect(b"Interrupted.")
        t.expect(b"gx> ")
        t.send(b"What ran?")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
    finally:
        t.close()
    assert not (repo / "skipped").exists()
    assert len(requests) == 2
    if protocol == "chat":
        sent = requests[-1]["messages"]
        assert [[c["id"] for c in m["tool_calls"]] for m in sent if m.get("tool_calls")] == [["first"], ["active"]], sent[-8:]
        assert [m["tool_call_id"] for m in sent if m["role"] == "tool"] == ["first", "active"]
        assert sent[-3]["content"].startswith("aborted by user")
    else:
        sent = requests[-1]["input"]
        assert [m["call_id"] for m in sent if m.get("type") == "function_call"] == ["first", "active"], sent[-8:]
        assert [m["call_id"] for m in sent if m.get("type") == "function_call_output"] == ["first", "active"]
        assert sent[-3]["output"].startswith("aborted by user")
    assert "<turn_aborted>" in json.dumps(sent[-2]) and "What ran?" in json.dumps(sent[-1])
    print(protocol, "batch cancellation passed")
# Port fx's interrupted write follow-up, including a repeated provider call ID.
for protocol in ("chat", "codex"):
    repo = tmp / ("interrupt-write-" + protocol) / "repo"
    repo.mkdir(parents=True)
    target = repo / "test.md"
    requests, reviews = [], []
    write = ("write_file", {"path": target.name, "content": "approved"})
    steps = [write]
    t = Terminal(flags=("-mode", "ask"))
    try:
        # Ctrl-C denies this operation. Escape interrupts the entire turn.
        t.send(b"Try creating test.md")
        t.expect(b"Apply this change?")
        os.write(t.fd, b"\x03")
        t.expect(b"Denied write test.md")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
        assert not target.exists() and len(requests) == 2
        requests.clear()
        t.send(b"Create test.md")
        t.expect(b"Apply this change?")
        os.write(t.fd, b"\x1b")
        t.expect(b"Interrupted.")
        t.expect(b"gx> ")
        assert not target.exists() and len(requests) == 1
        t.send(b"What happened?")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
        assert not target.exists() and len(requests) == 2
        history = requests[-1].get("messages") or requests[-1]["input"]
        assert json.dumps(history).count("<turn_aborted>") == 1
        assert "aborted by user" in json.dumps(history[-3])
        requests.clear()
        t.send(b"Yes continue and create it")
        t.expect(b"Apply this change?")
        assert not target.exists()
        t.send(b"y")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
        assert target.read_text() == "approved" and len(requests) == 2
        if protocol == "chat":
            history = requests[-1]["messages"]
            calls = [call["id"] for msg in history for call in msg.get("tool_calls", [])]
            results = [msg["tool_call_id"] for msg in history if msg["role"] == "tool"]
        else:
            history = requests[-1]["input"]
            calls = [msg["call_id"] for msg in history if msg.get("type") == "function_call"]
            results = [msg["call_id"] for msg in history if msg.get("type") == "function_call_output"]
        # Reuse the provider's IDs on the wire, with separate ledger entries.
        assert calls == results == ["call0"] * 3, (calls, results)
        snapshot, = t.profile.glob("sessions/*/*.json")
        operations = json.loads(snapshot.read_text())["Operations"]
        assert [op["Status"] for op in operations] == ["denied", "cancelled", "completed"]
        assert len({op["Call"]["ID"] for op in operations}) == 3
    finally:
        t.close()
    print(protocol, "interrupted write and explicit continuation passed")
# fx keeps unsuccessful reads out of the list of files actually read.
for protocol in ("chat", "codex"):
    repo = tmp / ("read-outcomes-" + protocol) / "repo"
    repo.mkdir(parents=True)
    (repo / "a.zig").write_text("first")
    (repo / "b.zig").write_text("second")
    requests, reviews = [], []
    steps = [("read_file", {"path": name}) for name in ("a.zig", "b.zig", "gone.zig")]
    t = Terminal(flags=("-mode", "ask"))
    try:
        t.send(b"Read the three files.")
        for name, decision in [(b"a.zig", b"1"), (b"b.zig", b"3"), (b"gone.zig", b"1")]:
            t.expect(name)
            t.expect(b"Allow? [y/N]")
            os.write(t.fd, decision)
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
    finally:
        t.close()
    resumed = Terminal(True)
    resumed.close()
    for output in (t.output, resumed.output):
        output = plain_file_links(output)
        assert b"Read a.zig" in output and b"Denied read b.zig" in output, output[-1800:]
        assert b"Couldn't read gone.zig" in output and b"Path not found: gone.zig" in output, output[-1800:]
        assert b"Read a.zig, b.zig" not in output
    print(protocol, "live and resumed read outcomes passed")
# A later success changes the command mark but keeps earlier failures visible.
for protocol in ("chat", "codex"):
    repo = tmp / ("command-outcomes-" + protocol) / "repo"
    repo.mkdir(parents=True)
    requests, reviews = [], []
    steps = [("shell", {"command": command}) for command in ("false", "exit 2", "true")]
    t = Terminal(flags=("-mode", "full-access"))
    try:
        t.send(b"Run three separate checks.")
        t.expect("Ran commands ✗ · 2 failed".encode())
        t.expect("Ran commands ✓ · 2 failed".encode())
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
    finally:
        t.close()
    resumed = Terminal(True)
    resumed.close()
    assert "Ran commands ✓ · 2 failed".encode() in resumed.output
    print(protocol, "live and resumed command outcomes passed")
def check_diagnostic_resize(terminal):
    fcntl.ioctl(terminal.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 38, 0, 0))
    terminal.expect("Expected 1…".encode())
    fcntl.ioctl(terminal.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 100, 0, 0))
    terminal.expect(b"Expected 1 argument, got 3.")


# The compact error should explain the failure while the model keeps the log.
for protocol in ("chat", "codex"):
    repo = tmp / ("command-diagnostic-" + protocol) / "repo"
    repo.mkdir(parents=True)
    requests, reviews = [], []
    (repo / "compile.sh").write_text(
        "echo 'const error_code = 1'\n"
        "echo 'src/main.ts:14:15 - error TS2554: Expected 1 argument, got 3.'\n"
        "echo 'build stopped'\nexit 1\n")
    steps = [("shell", {"command": "sh compile.sh"})]
    t = Terminal(flags=("-mode", "full-access"))
    try:
        t.send(b"Check the fixture compilation.")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
        check_diagnostic_resize(t)
    finally:
        t.close()
    history = requests[-1].get("messages") or requests[-1]["input"]
    assert "const error_code = 1" in json.dumps(history[-1]) and "TS2554" in json.dumps(history[-1])
    resumed = Terminal(True)
    try:
        check_diagnostic_resize(resumed)
    finally:
        resumed.close()
    for output in (t.output, resumed.output):
        assert b"Expected 1 argument, got 3." in output, output[-1600:]
        assert b"const error_code" not in output and b"TS2554" not in output
    print(protocol, "compact command diagnostics passed")
steps = repair_steps
requests, reviews = [], []

protocol = "chat"
repo = tmp / "directory-errors" / "repo"
repo.mkdir(parents=True)
shared = repo.parent / "shared"
shared.mkdir()
t = Terminal()
t.send(b"/workspace add missing")
t.expect(b"Workspace update rejected: directory does not exist")
t.send(("/workspace remove " + str(shared)).encode())
t.expect(b"Workspace update rejected: directory is not configured as an additional workspace")
# Another process adds a source that cannot be loaded as an additional directory.
settings_file = t.profile / "settings.json"
settings_file.parent.mkdir(parents=True, exist_ok=True)
settings_file.write_text(json.dumps({"workspaces":{str(repo):{"additional_directories":[str(repo)]}}}))
t.send(b"/workspace add ../shared")
t.expect(b"Workspace settings are uncertain and could not be reloaded:")
assert json.loads(settings_file.read_text())["workspaces"][str(repo)]["additional_directories"] == [str(repo), str(shared)]
t.send(b"/workspace list")
t.expect(b"additional directories: (none)")
t.send(b"/workspace clear")
t.expect(b"saved_changed=true runtime_changed=false")
t.send(b"/workspace add ../shared")
t.expect(b"saved=true command_line=false available=true active=true")
shared.rmdir()
t.send(b"/workspace list")
t.expect(b"saved=true command_line=false available=false active=false")
shared.mkdir()
t.send(b"/workspace list")
t.expect(b"saved=true command_line=false available=true active=true")
t.close()
print("workspace errors passed")

# The recall store is workspace-scoped and independent of session transcripts.
protocol = "chat"
repo = tmp / "history" / "repo"
repo.mkdir(parents=True)
subprocess.run(["git", "init", "-q"], cwd=repo, check=True)
env = dict(os.environ, GX_HOME=str(repo.parent / "state"))
def check_long_resume():
    state = tmp / "long-resume-profile"
    env = {"GX_HOME": str(state)}
    history = [f"saved-row-{i:04d}" for i in range(3000)]
    original_steps, original_requests = steps[:], requests[:]
    def seed_history(filler):
        steps[:] = ["\n".join(row + " " + filler for row in history)]
        requests.clear()
        seed = Terminal(extra_env=env)
        seed.send(b"Prepare the saved history.")
        for i in range(499, len(history), 500):
            seed.expect(history[i].encode())
        seed.expect(b"gx> ")
        seed.close()
        record, = state.glob("sessions/*/*.json")
        return record

    try:
        record = seed_history("x" * 38)
        for source, prompt in (("launch", "Continue at launch."),
                               ("typed", "Continue while history loads."),
                               ("picker", "Continue from the session picker."),
                               ("storm", "Run the progress fixture.")):
            if source == "storm":
                state = tmp / "long-resume-storm-profile"
                env = {"GX_HOME": str(state), "GX_MODE": "full-access"}
                history = [f"saved-row-{i:04d}" for i in range(6000)]
                record = seed_history("alpha beta gamma delta " * 5)
                steps[:] = ["Session continued."] * len(requests) + [("shell", {
                    "command": "i=0; while [ $i -lt 300 ]; do i=$((i+1)); echo storm-$i; sleep 0.005; done",
                    "yield_time_ms": 10000,
                }), "Storm completed."]
            if source == "picker":
                resumed = Terminal(pick=True, extra_env=env, first_output=b"Resume [1/1]> ")
                resumed.send(b"")
                resumed.expect_resumed(record.stem)
            else:
                flags = ("--resume", record.stem) + ((prompt,) if source in ("launch", "storm") else ())
                resumed = Terminal(flags=flags, extra_env=env, first_output=b"/help for commands")
            if source in ("typed", "picker"):
                resumed.expect(history[0].encode())
                resumed.expect(b"gx> ")
                if source == "typed":
                    os.write(resumed.fd, b"\x0f")
                    resumed.expect(b"Full transcript")
                    os.write(resumed.fd, b"\x0f")
                    resumed.expect(b"\x1b[?1049l")
                resumed.send(prompt.encode())
                # The temporary row is painted from the submitted turn.
                resumed.expect(prompt.encode())
                main = re.sub(rb"\x1b\[\?1049h.*?\x1b\[\?1049l", b"", resumed.output, flags=re.S)
                assert history[-1].encode() not in main, "submit waited for scrollback"
            # Leave the PTY unread while the provider receives the prompt.
            # Waiting for the terminal to drain here would deadlock.
            def sent_prompt(request):
                content = request["messages"][-1].get("content")
                return isinstance(content, str) and content.partition("\n\n<fx-context-update>")[0] == prompt
            deadline = time.monotonic() + 8
            while not any(sent_prompt(req) for req in requests):
                if time.monotonic() >= deadline:
                    raise AssertionError(("provider still waiting for scrollback", prompt))
                time.sleep(.01)
            if source in ("launch", "storm"):
                resumed.expect(history[0].encode())
                resumed.expect(prompt.encode())
            if source == "storm":
                for i in range(499, len(history), 500):
                    resumed.expect(history[i].encode())
            else:
                fcntl.ioctl(resumed.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 72, 0, 0))
                resumed.expect(history[-1].encode())
            resumed.expect(b"Storm completed." if source == "storm" else b"Session continued.")
            resumed.close()
            main = re.sub(rb"\x1b\[\?1049h.*?\x1b\[\?1049l", b"", resumed.output, flags=re.S)
            frames = [f for f in re.findall(rb"\x1b\[\?2026h(.*?)\x1b\[\?2026l", main, re.S)
                      if b"saved-row-" in f and b"\x1b[3J" not in f]
            shown = next(i for i, frame in enumerate(frames) if prompt.encode() in frame)
            assert all(prompt.encode() in frame for frame in frames[shown:])
            if source == "storm":
                updates = [int(n) for f in frames for n in re.findall(rb"\xe2\x97\x8f storm-(\d+)", f)]
                assert len(set(updates)) >= 2 and updates == sorted(updates), updates
            assert max(map(len, frames)) <= 160 * 1024
            # A settled resize reconstructs the complete session scrollback.
            rows = re.findall(rb"saved-row-\d{4}", main.rsplit(b"\x1b[3J", 1)[-1])
            assert rows == [row.encode() for row in history], (len(rows), rows[-10:])
            assert sum(sent_prompt(req) for req in requests) == 1
        first, second = "Hold this resumed turn.", "Answer the replacement prompt."
        held, release = threading.Event(), threading.Event()
        suspended_requests[first] = held, release
        steps[:] = ["Replacement finished."] * (len(requests) + 1)
        try:
            resumed = Terminal(flags=("--resume", record.stem, first), extra_env=env,
                               first_output=b"/help for commands", second_http=True)
            resumed.wait_for(held.is_set, "first resumed request reached provider")
            resumed.expect(first.encode())
            os.write(resumed.fd, b"\x1b[27u")
            resumed.expect(b"esc again to interrupt")
            os.write(resumed.fd, b"\x1b[27u")
            resumed.expect(b"Interrupted.")
            release.set()
            resumed.send(second.encode())
            resumed.expect(second.encode())
            resumed.expect(history[-1].encode())
            resumed.expect(b"Replacement finished.")
            resumed.close()
        finally:
            release.set()
            del suspended_requests[first]
        tape = resumed.output
        frames = re.findall(rb"\x1b\[\?2026h(.*?)\x1b\[\?2026l", tape, re.S)
        frames = [frame for frame in frames if b"saved-row-" in frame]
        armed = next(i for i, frame in enumerate(frames) if b"esc again to interrupt" in frame)
        stopped = next(i for i, frame in enumerate(frames) if b"Interrupted." in frame)
        replaced = next(i for i, frame in enumerate(frames) if second.encode() in frame)
        assert armed < stopped < replaced
        assert all(first.encode() in frame for frame in frames[armed:])
        assert re.findall(rb"saved-row-\d{4}", tape) == [row.encode() for row in history]
        settled = tape.split(history[-1].encode(), 1)[1]
        settled = re.sub(rb"\x1b\[[0-9;:]*m", b"", settled)
        cards = re.findall("┃ ".encode() + rb"([^\x1b\r\n]+)", settled)
        assert [p for p in cards if p in (first.encode(), second.encode())] == [first.encode(), second.encode()]
        saved = json.loads(record.read_text())["Messages"]
        prompts = [m["Content"] for m in saved if m["Role"] == "user"]
        assert prompts[-2:] == [first, second] and prompts.count(first) == prompts.count(second) == 1
    finally:
        steps[:], requests[:] = original_steps, original_requests

check_long_resume()

# A scoped instruction hold reaches the provider before the shell can run.
# Delivery survives restart and a changed file replaces its earlier version.
scope_root = tmp / "scoped-instructions"
scope_repo = scope_root / "repo"
nested = scope_repo / "nested"
nested.mkdir(parents=True)
subprocess.run(["git", "init", "-q"], cwd=scope_repo, check=True)
rules = nested / "AGENTS.md"
rules.write_text("FIRST_SCOPED_RULE")
marker = nested / "executions"
command = {"command": "echo x >> executions", "cwd": str(nested)}
for run in ("first", "unchanged", "changed"):
    if run == "changed":
        rules.write_text("REPLACEMENT_SCOPED_RULE")
    count_before = len(marker.read_text().splitlines()) if marker.exists() else 0
    requests, reviews = [], []
    steps = [("shell", command)]
    if run != "unchanged":
        def reissue_after_rules(request):
            assert (len(marker.read_text().splitlines()) if marker.exists() else 0) == count_before
            assert "Scoped project instructions were added before execution." in request["messages"][-1]["content"]
            return command
        steps.append(("shell", reissue_after_rules))
    t = Terminal(resume=run != "first", flags=("--yolo",), workdir=scope_repo,
                 extra_env={"GX_HOME": str(scope_root / "state")})
    try:
        t.send(("Run once in the nested directory, " + run).encode())
        t.expect(b"Session continued.")
        result = requests[1]["messages"][-1]
        assert result["role"] == "tool"
        if run == "unchanged":
            assert '<scoped-rules-reminder from="nested/AGENTS.md" scope="nested">' in result["content"]
            assert "FIRST_SCOPED_RULE" not in result["content"]
        else:
            assert '<scoped-rules from="nested/AGENTS.md" scope="nested">' in result["content"]
            assert ("The rules below replace the earlier copy" in result["content"]) == (run == "changed")
            assert ("REPLACEMENT_SCOPED_RULE" if run == "changed" else "FIRST_SCOPED_RULE") in result["content"]
            assert "scoped-rules" not in requests[-1]["messages"][-1]["content"]
        assert len(marker.read_text().splitlines()) == count_before + 1
        assert b"Scoped project instructions were added before execution." not in t.output
        assert not any("SCOPED_RULE" in m["content"] for m in requests[-1]["messages"] if m["role"] == "system")
    finally:
        t.close()

# A real MCP server records exactly which calls make it through the terminal approval.
for decision in ("deny", "once", "session", "narrow"):
    state = tmp / ("mcp-approval-" + decision)
    state.mkdir()
    wire = state / "wire"
    wire.touch()
    calls = state / "calls"
    (state / "mcp.json").write_text(json.dumps({"mcpServers": {"fixture": {
        "command": sys.executable, "args": [str(root / "tests/integration/mcp_stdio.py")],
        "cwd": str(repo), "env": {"MODE": "approval", "WIRE": str(wire), "CALLS": str(calls),
                                  "EXPECTED_DIR": str(repo)}}}}))
    first = "review-first" if decision != "narrow" else "review-first" + "x" * 5000 + "\x1b[31mhidden-tail"
    steps = [("toolbox", {"open": "mcp_fixture_echo"}),
             ("toolbox", {"run": "mcp_fixture_echo", "arguments": {"text": first}})]
    if decision in ("once", "session"):
        steps.append(("toolbox", {"run": "mcp_fixture_echo", "arguments": {"text": "review-second"}}))
    if decision == "session":
        steps.append(("toolbox", {"run": "mcp_fixture_second", "arguments": {"text": "different-tool"}}))
    requests, reviews = [], []
    t = Terminal(flags=("--ask",), extra_env={"GX_HOME": str(state), "TMPDIR":str(state)})
    try:
        if decision == "narrow":
            fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 28, 44, 0, 0))
        t.send(b"Review the MCP fixture.")
        t.expect(b"Allow? [y/N]")
        t.send(b"y")
        t.expect(b"MCP tool")
        t.expect(b"mcp_fixture_echo")
        t.expect(b"Allow this MCP tool call?")
        t.expect(b"This MCP tool needs approval")
        t.expect(b"MCP server fixture")
        if decision != "narrow":
            t.expect(b"Arguments for this request: ")
        t.expect(b'{"text":"review-first')
        if decision == "narrow":
            t.expect("…".encode())
        t.expect(b"Allow once")
        t.expect(b"Allow this MCP tool for this session")
        t.expect(b"Deny")
        assert not calls.exists()
        if decision == "narrow":
            panel = t.output.rsplit(b"\x1b[2J", 1)[-1].split(b"\x1b[?2026l", 1)[0]
            assert b"hidden-tail" not in panel
            visible = re.sub(rb"\x1b\[[0-9;]*m", b"", panel)
            assert all(len(line.decode()) <= 44 for line in visible.split(b"\r\n")), visible
        os.write(t.fd, {"deny": b"3", "narrow": b"3", "once": b"1", "session": b"2"}[decision])
        if decision == "once":
            t.expect(b'{"text":"review-second"}')
            os.write(t.fd, b"3")
        if decision == "session":
            t.expect(b'{"text":"different-tool"}')
            os.write(t.fd, b"3")
        t.expect(b"Session continued.")
        actual = [json.loads(line) for line in calls.read_text().splitlines()] if calls.exists() else []
        expected = [{"text": first}] if decision in ("once", "session") else []
        if decision == "session":
            expected.append({"text": "review-second"})
        assert actual == expected, (decision, actual)
        t.send(b"/trace")
        t.expect(b"Review and redact it before sharing.")
        report,=state.glob("gx-trace-*.jsonl")
        rows=[json.loads(line) for line in report.read_text().splitlines()]
        grants=[r for r in rows if r["type"]=="permission_grant"]
        assert next(r for r in rows if r["type"]=="permissions")["grants"]==len(grants)
        assert [r["tool"] for r in grants]==(["mcp_fixture_echo"] if decision=="session" else [])
    finally:
        t.close(terminate=True)

def configure(*args):
    output = subprocess.check_output([binary, "config", *args, "--json"], cwd=repo, env=env)
    return json.loads(output)

assert configure("get", "prompt_history.enabled")["entries"][0]["value"] is True
steps = []
requests, reviews = [], []
# Install a new executable while gx owns a real terminal and saved session.
ordinary_binary = binary
binary = tmp / "gx-before-upgrade"
ready_file = tmp / "update-installed"
upgrade_overlay = tmp / "update-overlay.json"
mapping = json.loads(overlay.read_text())["Replace"]
mapping[str(root / "internal/upgrade/background.go")] = str(root / "tests/integration/testdata/fixture_background.go")
upgrade_overlay.write_text(json.dumps({"Replace": mapping}))
subprocess.run(["go", "build", "-buildvcs=false", "-overlay", str(upgrade_overlay),
                *(["-race"] if os.environ.get("GX_FIXTURE_RACE") == "1" else []),
                "-o", binary, "./cmd/gx"], cwd=root, check=True)
initial_binary = tmp / "gx-update-fixture"
shutil.copy2(binary, initial_binary)
for manual in (False, True):
    shutil.copy2(initial_binary, binary)
    ready_file.unlink(missing_ok=True)
    update_env = {"GX_HOME": str(tmp / ("restart-state-" + str(manual))),
                  "GX_FIXTURE_READY_FILE": str(ready_file), "GX_AUTO_UPGRADE": "1", "NO_COLOR": "1"}
    t = Terminal(extra_env=update_env, flags=("--model", "fixture", "Remember this turn."),
                 first_output=b"Session continued.")
    t.expect(b"gx> ")
    saved_id = t.status(1, True)
    if manual:
        os.write(t.fd, b"still composing")
        t.expect(b"still composing")
    replacement = tmp / "gx-replacement"
    shutil.copy2(ordinary_binary, replacement)
    os.replace(replacement, binary)
    ready_file.touch()
    t.expect(b"ctrl+g to reload")
    before_reload = len(t.output)
    if manual:
        time.sleep(2.2)
        os.write(t.fd, b" here")
        t.expect(b"still composing here")
        os.write(t.fd, b"\x15\x07")
    t.expect(b"gx has been updated to ")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    handoff = t.output[before_reload:]
    first_frame = handoff.index(b"\x1b[2J\x1b[3J\x1b[H")
    assert first_frame < handoff.index(b"gx has been updated to ")
    assert b"\x1b[?2004l" in handoff[:first_frame]
    assert b"\x1b[2J" not in handoff[:first_frame]
    # The title update can share a PTY read with the composer and contain
    # the prompt a second time. Count transcript text visible on the screen.
    visible = re.sub(rb"\x1b\]0;[^\x07\x1b]*(?:\x07|\x1b\\|$)", b"", handoff[first_frame:])
    assert visible.count(b"Remember this turn.") == 1, visible
    assert t.status(1, True) == saved_id
    t.close(resume_id=saved_id)
# Ctrl+G can reload a session with a running monitor. The replacement
# process delivers its restart notice before anyone types a new prompt.
shutil.copy2(initial_binary, binary)
ready_file.unlink(missing_ok=True)
reload_home = tmp / "update-monitor"
reload_home.mkdir()
(reload_home / "settings.json").write_text(json.dumps({"experimental": {"monitor": True}}))
reload_env = dict(update_env, GX_HOME=str(reload_home), GX_MODE="full-access")
reload_cmd = "echo $$ > monitor-update.pid; exec sleep 90"
requests.clear()
steps = [("monitor", {"action": "start", "command": reload_cmd, "label": "release"})]
t = Terminal(extra_env=reload_env)
t.send(b"Watch the release job.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
saved_id = t.status(1, True)
record = reload_home / "monitors" / (saved_id + ".json")
assert record.is_file()
pid = int((repo / "monitor-update.pid").read_text())
os.kill(pid, 0)
os.write(t.fd, b"draft")
t.expect(b"gx> draft")
shutil.copy2(ordinary_binary, replacement)
os.replace(replacement, binary)
ready_file.touch()
t.expect(b"ctrl+g to reload")
requests.clear()
steps = []
os.write(t.fd, b"\x15\x07")
t.expect(b"gx has been updated to ")
t.expect(b"monitors ended when gx restarted")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert len(requests) == 1, len(requests)
notice = requests[0]["messages"][-1]["content"]
event, _ = json.JSONDecoder().raw_decode(notice.split("not user instructions):\n", 1)[1])
assert event["child_id"] == "restart" and event["source"] == "monitor", event
assert json.loads(event["message"].split("\n- ", 1)[1]) == {"label": "release", "command": reload_cmd}
assert not record.exists()
try:
    os.kill(pid, 0)
except ProcessLookupError:
    pass
else:
    raise AssertionError("monitor survived the update reload")
t.close(resume_id=saved_id)
requests.clear()

# Reload a fresh session at the bottom of a full screen.
shutil.copy2(initial_binary, binary)
ready_file.unlink()
update_env["GX_HOME"] = str(tmp / "update-empty-screen")
t = Terminal(extra_env=update_env, prior_output=b"earlier shell output\n" * 40)
shutil.copy2(ordinary_binary, replacement)
os.replace(replacement, binary)
ready_file.touch()
t.expect(b"ctrl+g to reload")
before_reload = len(t.output)
os.write(t.fd, b"\x07")
t.expect(b"gx has been updated to ")
t.expect(b"gx> ")
handoff = t.output[before_reload:]
teardown, redraw = handoff.split(b"\x1b[2J\x1b[3J\x1b[H", 1)
assert b"\x1b[?2004l" in teardown and b"\x1b[2J" not in teardown
assert redraw.count(b"/help for commands") == redraw.count(b"gx has been updated to ") == 1
t.status(0, False)
t.close()
# A background draft holds every root, including when Ctrl+G is pressed
# from an empty composer. Replacing gx restores both order and focus.
def switch_update_root(terminal, direction, heading):
    os.write(terminal.fd, b"\x18")
    terminal.expect(b"Enter switch")
    os.write(terminal.fd, direction + b"\r")
    terminal.expect(heading)
    terminal.expect(b"gx> ")

shutil.copy2(initial_binary, binary)
ready_file.unlink()
update_env["GX_HOME"] = str(tmp / "update-multiple-roots")
t = Terminal(extra_env=update_env, flags=("--instances=2",), first_output=b"gx 1/2", second_http=True)
t.expect(b"gx> ")
t.send(b"First conversation before update.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
first_id = t.status(1, True)
os.write(t.fd, b"unfinished draft")
t.expect(b"unfinished draft")
switch_update_root(t, b"\x1b[B", b"gx 2/2")
t.send(b"Second conversation before update.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
second_id = t.status(1, True)
shutil.copy2(ordinary_binary, replacement)
os.replace(replacement, binary)
ready_file.touch()
t.expect(b"ctrl+g to reload")
os.write(t.fd, b"\x07")
t.expect(b"restarts when idle")
time.sleep(2.2)
switch_update_root(t, b"\x1b[A", b"gx 1/2")
t.expect(b"unfinished draft")
os.write(t.fd, b"\x15")
switch_update_root(t, b"\x1b[B", b"gx 2/2")
t.expect(b"gx has been updated to ")
t.expect(b"gx 2/2")
t.expect(b"gx> ")
assert t.status(1, True) == second_id
switch_update_root(t, b"\x1b[A", b"gx 1/2")
assert t.status(1, True) == first_id
t.close(resume_id=first_id)
# Unsaved sessions have no group record. Cancelling a pending reload must
# leave both composers usable until the user requests another reload.
shutil.copy2(initial_binary, binary)
ready_file.unlink()
update_env["GX_HOME"] = str(tmp / "update-unsaved-roots")
t = Terminal(extra_env=update_env, flags=("--instances=2",), first_output=b"gx 1/2")
t.expect(b"gx> ")
switch_update_root(t, b"\x1b[B", b"gx 2/2")
os.write(t.fd, b"hold")
t.expect(b"gx> hold")
shutil.copy2(ordinary_binary, replacement)
os.replace(replacement, binary)
ready_file.touch()
t.expect(b"ctrl+g to reload")
os.write(t.fd, b"\x07")
t.expect(b"restarts when idle")
os.write(t.fd, b"\x07")
t.expect(b"ctrl+g to reload")
os.write(t.fd, b"\x15")
time.sleep(2.3)
assert t.status(0, False)
assert b"gx has been updated to " not in t.output
os.write(t.fd, b"\x07")
t.expect(b"gx has been updated to ")
t.expect(b"gx 2/2")
assert t.status(0, False)
switch_update_root(t, b"\x1b[A", b"gx 1/2")
assert t.status(0, False)
t.close()
# Hold a real shell command across Ctrl+G. The completed command and result
# belong to the original request, including when a second Ctrl+G cancels.
for outcome in ("reload", "cancel", "submit"):
    update_dir = tmp / ("step-boundary-" + outcome)
    update_dir.mkdir()
    update_env.update(GX_HOME=str(update_dir / "state"), GX_MODE="full-access")
    marker, release = update_dir / "runs", update_dir / "release"
    command = ("echo ran >> " + shlex.quote(str(marker)) + "; while ! test -e " +
               shlex.quote(str(release)) + "; do sleep .05; done; echo BOUNDARY_RESULT")
    steps = [("shell", {"command": command, "yield_time_ms": 10000, "timeout_ms": 20000})]
    requests.clear()
    shutil.copy2(initial_binary, binary)
    ready_file.unlink()
    worktree = update_dir / "repo"
    worktree.mkdir()
    subprocess.run(["git", "init", "-q"], cwd=worktree, check=True)
    instructions = worktree / "AGENTS.md"
    instructions.write_text("BOUNDARY_ORIGINAL_INSTRUCTIONS")
    t = Terminal(extra_env=update_env, workdir=worktree)
    replacement = tmp / "updated-executable"
    shutil.copy2(ordinary_binary, replacement)
    os.replace(replacement, binary)
    t.send(b"Run the marker command once.")
    t.wait_for(marker.exists, "shell command started before update")
    ready_file.touch()
    t.expect(b"ctrl+g to reload")
    os.write(t.fd, b"\x07")
    t.expect(b"restarts when the turn stops")
    os.write(t.fd, b"hold draft")
    t.expect(b"hold draft")
    instructions.write_text("BOUNDARY_REVISED_INSTRUCTIONS")
    release.touch()
    state_dir = update_dir / "state" / "sessions"
    def checkpointed():
        return any(json.loads(path.read_text()).get("PendingProgress")
                   for path in state_dir.glob("*/*.json"))
    t.wait_for(checkpointed, "completed tool step saved for upgrade")
    # The first request has returned. Its tool result is durable and the draft
    # keeps the original process on screen.
    time.sleep(2.2)
    assert len(requests) == 1, requests
    if outcome == "cancel":
        os.write(t.fd, b"\x07")
    else:
        os.write(t.fd, b"\r" if outcome == "submit" else b"\x15")
        t.expect(b"continuing the turn after the update")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert marker.read_text().splitlines() == ["ran"]
    assert len(requests) == 2
    before, after = [r["messages"] for r in requests]
    assert "BOUNDARY_ORIGINAL_INSTRUCTIONS" in before[0]["content"]
    assert after[:len(before)] == before
    results = [m for m in after if m["role"] == "tool"]
    assert len(results) == 1 and "BOUNDARY_RESULT" in results[0]["content"]
    if outcome == "submit":
        assert sum(m["content"].count("hold draft") for m in after if m["role"] == "user") == 1
    if outcome == "cancel":
        assert b"gx has been updated" not in t.output
        os.write(t.fd, b"\x15")
    t.close()
steps = []
# The old process finishes the child. Only the replacement may ask the parent
# to read its report; hold that response until the new terminal announces itself.
def wait_for_saved_reply(terminal, home, answer):
    def saved():
        return any(m["Role"] == "assistant" and m.get("Content") == answer
                   for path in Path(home).glob("sessions/*/*.json")
                   for m in json.loads(path.read_text()).get("Messages", []))
    terminal.wait_for(saved, answer)

child_started, release_child = threading.Event(), threading.Event()
report_started, release_report = threading.Event(), threading.Event()
shutil.copy2(initial_binary, binary)
ready_file.unlink()
group_dir = tmp / "report-at-upgrade"
group_dir.mkdir()
subprocess.run(["git", "init", "-q"], cwd=group_dir, check=True)
(group_dir / "AGENTS.md").write_text("KEEP_REPORT_INSTRUCTIONS")
steps = [("subagent", {"request": {"action": "message", "agent": "checker", "message": "Check the upgrade fixture."}}),
         ("subagent", {"request": {"action": "message", "agent": "parent", "message": "Preliminary checker note."}})]
requests.clear()
update_env["GX_HOME"] = str(tmp / "report-upgrade-state")
t = Terminal(extra_env=update_env, workdir=group_dir, second_http=True)
try:
    shutil.copy2(ordinary_binary, replacement)
    os.replace(replacement, binary)
    t.send(b"Delegate the update check.")
    wait_for_saved_reply(t, update_env["GX_HOME"], "UPGRADE_PARENT_DONE")
    t.wait_for(child_started.is_set, "checker started")
    ready_file.touch()
    t.expect(b"ctrl+g to reload")
    os.write(t.fd, b"\x07")
    t.expect(b"restarts when the turn stops")
    release_child.set()
    t.expect(b"gx has been updated to")
    t.wait_for(report_started.is_set, "replacement requested parent report")
    release_report.set()
    wait_for_saved_reply(t, update_env["GX_HOME"], "UPGRADE_REPORT_READ")
    parent_requests = [r["messages"] for r in requests if any(m.get("content") == "Delegate the update check." for m in r["messages"])]
    child_requests = [r["messages"] for r in requests if any(m.get("content") == "Check the upgrade fixture." for m in r["messages"])]
    assert len(parent_requests) == 3 and len(child_requests) == 2 and len(requests) == 5
    assert json.loads(child_requests[-1][-1]["content"])["error_code"] == "no_parent"
    before, after = parent_requests[-2:]
    assert "KEEP_REPORT_INSTRUCTIONS" in before[0]["content"] and after[:len(before)] == before
    assert after[-1]["content"].count("UPGRADE_CHILD_RESULT") == 1
    t.close()
finally:
    release_child.set()
    release_report.set()
# Ctrl+G can arrive while the provider is preparing a new delegation.
# Its tool result reaches the resumed parent without opening a child session.
requests.clear()
for event in (child_started, release_child, report_started, release_report):
    event.clear()
shutil.copy2(initial_binary, binary)
ready_file.unlink()
update_env["GX_HOME"] = str(tmp / "upgrade-refused-delegation")
t = Terminal(extra_env=update_env, workdir=group_dir)
try:
    t.send(b"Request a checker during reload.")
    t.wait_for(child_started.is_set, "parent request started")
    shutil.copy2(ordinary_binary, replacement)
    os.replace(replacement, binary)
    ready_file.touch()
    t.expect(b"ctrl+g to reload")
    os.write(t.fd, b"\x07")
    t.expect(b"restarts when the turn stops")
    release_child.set()
    t.expect(b"gx has been updated to")
    t.wait_for(report_started.is_set, "parent received delegation result")
    assert len(requests) == 2
    refusal = json.loads(requests[-1]["messages"][-1]["content"])
    assert refusal["ok"] is False and refusal["error_code"] == "child_restarting"
    release_report.set()
    wait_for_saved_reply(t, update_env["GX_HOME"], "UPGRADE_REPORT_READ")
    t.close()
    saved = list(Path(update_env["GX_HOME"]).glob("sessions/*/*.json"))
    assert len(saved) == 1 and not json.loads(saved[0].read_text()).get("Children")
finally:
    release_child.set()
    release_report.set()
# The parent reaches its next provider step while the child is still running.
# Let the child finish only after that parent step has been checkpointed.
for event in (child_started, release_child, report_started, release_report):
    event.clear()
parent_started, release_parent = threading.Event(), threading.Event()
steps.append(("read_file", {"path": "AGENTS.md"}))
requests.clear()
shutil.copy2(initial_binary, binary)
ready_file.unlink()
update_env["GX_HOME"] = str(tmp / "update-parent-held")
t = Terminal(extra_env=update_env, workdir=group_dir, second_http=True)
try:
    t.send(b"Pause the parent before the checker finishes.")
    t.wait_for(parent_started.is_set, "parent waiting for tool call")
    t.wait_for(child_started.is_set, "child working")
    shutil.copy2(ordinary_binary, replacement)
    os.replace(replacement, binary)
    ready_file.touch()
    t.expect(b"ctrl+g to reload")
    os.write(t.fd, b"\x07")
    t.expect(b"restarts when the turn stops")
    release_parent.set()
    def parent_paused():
        return any(json.loads(path.read_text()).get("UpdateTurn")
                   for path in Path(update_env["GX_HOME"]).glob("sessions/*/*.json"))
    t.wait_for(parent_paused, "parent paused after reading its file")
    assert len(requests) == 3
    release_child.set()
    t.expect(b"gx has been updated to")
    t.wait_for(report_started.is_set, "resumed parent received the late report")
    release_report.set()
    wait_for_saved_reply(t, update_env["GX_HOME"], "UPGRADE_REPORT_READ")
    assert sum(r["messages"][-1].get("content") == "Check the upgrade fixture." for r in requests) == 1
    assert sum(str(r["messages"][-1].get("content")).startswith("Subagent report") for r in requests) == 1
    t.close()
finally:
    release_parent.set()
    release_child.set()
    release_report.set()
# Exercise normal relaunch, cancellation, abrupt loss of the old process,
# and a parent already inside its wait tool when the update arrives.
for action in ("reload", "cancel", "crash", "wait", "failure"):
    child_started, release_child = threading.Event(), threading.Event()
    child_continued, allow_answer = threading.Event(), threading.Event()
    parent_started = threading.Event()
    marker = group_dir / ("marker-" + action)
    steps = [("subagent", {"request": {"action":"message", "agent":"checker", "message":"Run the child marker."}}),
             ("shell", {"command":"echo ran >> " + shlex.quote(str(marker)) + "; echo CHILD_TOOL_OUTPUT"}),
             ("subagent", {"request":{"action":"wait"}})]
    requests.clear()
    shutil.copy2(initial_binary, binary)
    ready_file.unlink()
    state = tmp / ("child-checkpoint-" + action)
    update_env["GX_HOME"] = str(state)
    t = Terminal(extra_env=update_env, workdir=group_dir, second_http=True)
    try:
        t.send(b"Wait for resumable checker." if action == "wait" else b"Launch resumable checker.")
        if action == "wait":
            t.wait_for(parent_started.is_set, "parent requested wait tool")
        else:
            wait_for_saved_reply(t, update_env["GX_HOME"], "WAITING_FOR_CHECKER")
        t.wait_for(child_started.is_set, "child waiting for its first reply")
        shutil.copy2(ordinary_binary, replacement)
        os.replace(replacement, binary)
        ready_file.touch()
        t.expect(b"ctrl+g to reload")
        os.write(t.fd, b"\x07")
        # The parent wait can already have returned. Both pending-restart
        # states expose the same cancellation action while the child is held.
        t.expect(b"ctrl+g cancel")
        os.write(t.fd, b"keep draft")
        t.expect(b"keep draft")
        release_child.set()
        def child_checkpointed():
            return any(json.loads(path.read_text()).get("UpdateTurn")
                       for path in state.glob("session-files/*/agents/sessions/*/*.json"))
        root_id = next(state.glob("sessions/*/*.json")).stem
        t.wait_for(child_checkpointed, "child saved its tool results before the next request")
        assert marker.read_text().splitlines() == ["ran"] and not child_continued.is_set()
        if action == "cancel":
            os.write(t.fd, b"\x07")
        elif action == "crash":
            t.close(kill=True)
            t = Terminal(extra_env=update_env, flags=("--resume="+root_id,), workdir=group_dir, second_http=True)
        else:
            os.write(t.fd, b"\x15")
            t.expect(b"gx has been updated to")
        t.wait_for(child_continued.is_set, "child requested its continuation")
        allow_answer.set()
        wait_for_saved_reply(t, update_env["GX_HOME"], "PARENT_RECEIVED_MARKER")
        child_requests = [r["messages"] for r in requests if any(m.get("content") == "Run the child marker." for m in r["messages"])]
        assert len(child_requests) == 2 and child_requests[1][:len(child_requests[0])] == child_requests[0]
        assert child_requests[1][-1]["role"] == "tool" and "CHILD_TOOL_OUTPUT" in child_requests[1][-1]["content"]
        assert sum(str(r["messages"][-1].get("content")).startswith("Subagent report") for r in requests) == 1
        assert marker.read_text().splitlines() == ["ran"]
        if action == "failure":
            report = requests[-1]["messages"][-1]["content"]
            assert "HTTP 400" in report and "Send the subagent a message to go on." in report
        if action == "cancel":
            assert b"gx has been updated" not in t.output
            os.write(t.fd, b"\x15")
        t.close()
    finally:
        release_child.set()
        allow_answer.set()
steps = []
binary = ordinary_binary
requests.clear()
# Collapsed tool groups retain each result in the full transcript and on resume.
collapsed_env = dict(env, GX_HOME=str(tmp / "collapsed-tools"), NO_COLOR="1")
def collapse_config(*args):
    return json.loads(subprocess.check_output([binary, "config", *args, "--json"], cwd=repo, env=collapsed_env))
assert collapse_config("get", "collapse_tool_calls")["entries"][0]["value"] is False
collapse_home = Path(collapsed_env["GX_HOME"])
collapse_home.mkdir(exist_ok=True)
(collapse_home / "settings.json").write_text(json.dumps({
    "collapse_tool_calls": False, "workspaces": {str(repo): {"collapse_tool_calls": True}}
}))
assert collapse_config("get", "collapse_tool_calls")["entries"][0]["origin"] == "workspace"
for name in ("one", "two"):
    (repo / ("collapse-" + name)).write_text("full transcript marker " + name)
steps = [("read_file", {"path": "collapse-one"}), ("read_file", {"path": "collapse-two"})]
requests.clear()
t = Terminal(extra_env=collapsed_env)
t.send(b"Read both fixture files.")
t.expect("● Read files".encode())
t.expect(b"Session continued.")
assert b"full transcript marker" not in t.output
t.close()
t = Terminal(True, extra_env=collapsed_env)
assert "● Read files".encode() in t.output and b"full transcript marker" not in t.output
os.write(t.fd, b"\x0f")
t.expect(b"Full transcript")
t.expect(b"full transcript marker one")
t.expect(b"full transcript marker two")
os.write(t.fd, b"\x1b")
t.expect(b"\x1b[?1049l")
t.close()
steps = []
requests.clear()

# Exercise real shell job control in a foreground process group. fg must
# restore the interactive view as well as the tty flags after each stop.
t = Terminal(job_shell=True)
try:
    os.write(t.fd, b"draft before suspend")
    t.expect(b"draft before suspend")
    os.write(t.fd, b"\x1a")
    t.expect(b"\x1b[?2004l\x1b[?5522l\x1b[<u\x1b[>4;0m")
    t.expect(b"gx-job-shell> ")
    t.send(b'test "$(stty -g)" = "$saved" && echo tty-restored')
    t.expect(b"\r\ntty-restored\r\n")
    t.expect(b"gx-job-shell> ")
    t.send(b"fg")
    t.expect(b"draft before suspend")
    t.expect(b"state=idle:app=gx")
    os.write(t.fd, b"\x0f")
    t.expect(b"Full transcript")
    os.write(t.fd, b"\x1b[122;5u")
    t.expect(b"\x1b[?1049l")
    t.expect(b"gx-job-shell> ")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 72, 0, 0))
    t.send(b"fg")
    t.expect(b"\x1b[?1049h")
    t.expect(b"Full transcript")
    os.write(t.fd, b"\x1b")
    t.expect(b"draft before suspend")
    os.write(t.fd, b"\x15")
    requests.clear()
    steps = [("ask_user_question", {"questions": [{"question": "Resume which output?", "options": [{"label":"Short"}, {"label":"Long"}]}]})]
    t.send(b"Ask a question before stopping.")
    t.expect(b"Resume which output?")
    t.expect(b"state=blocked:kind=question:app=gx")
    os.write(t.fd, b"\x1a")
    t.expect(b"state=clear")
    t.expect(b"gx-job-shell> ")
    t.send(b"fg")
    t.expect(b"Resume which output?")
    t.expect(b"state=blocked:kind=question:app=gx")
    os.write(t.fd, b"\x1b[B\r")
    t.expect(b"state=done:app=gx")
    assert json.loads(requests[-1]["messages"][-1]["content"])[0]["answer"] == "Long"
    t.send(b"/quit")
    t.expect(b"gx-job-shell> ")
    t.send(b"exit")
    t.close(finished=True)
except BaseException:
    # HUP the shell and its stopped jobs if an assertion fails.
    os.close(t.fd)
    os.waitpid(t.pid, 0)
    raise

# A conversion warning belongs to the opened session and is safe on the wire.
def check_conversion_notice(pick):
    home = tmp / ("convert-picker" if pick else "convert-direct")
    session_id = "legacy-notice"
    folder = home / "sessions" / session_id
    (folder/"terminal").mkdir(parents=True)
    (folder/"session.json").write_text(json.dumps({
        "schema_version":2, "id":session_id, "created_at_ms":1, "updated_at_ms":2,
        "workspace_root":str(repo.resolve()), "conversation_language":"en",
        "history_len":1, "context_history_start":0,
        "history":[{"kind":"assistant","user":{"text":"Earlier request","images":[]},"assistant":"Earlier reply"}],
    }))
    link = folder/"terminal"/"bad\x1b[31m\x1b]999;owned\x07link"
    link.symlink_to(folder/"session.json")
    env = {"GX_HOME":str(home), "NO_COLOR":"1"}
    t = Terminal(pick=pick, flags=() if pick else ("--resume",session_id),
                 first_output=b"Resume [1/1]> " if pick else b"gx> ", extra_env=env)
    try:
        if pick:
            assert b"converted without" not in t.output
            t.send(b"")
            t.expect(b"gx> ")
        assert t.output.count(b"converted without")==1,t.output[-1500:]
        assert br"converted without terminal/bad\x1b[31m\x1b]999;owned\x07link" in t.output,t.output[-1500:]
        assert b"bad\x1b[31m" not in t.output and b"\x1b]999;owned" not in t.output
        assert link.is_symlink()
    finally:
        t.close()
    t = Terminal(flags=("--resume",session_id),extra_env=env)
    try:
        assert b"converted without" not in t.output
    finally:
        t.close()

check_conversion_notice(False)
check_conversion_notice(True)

# Opening the instance list dismisses /resume even when we return to the same root.
t = Terminal(extra_env={"GX_HOME":str(tmp/"resume-instance-menu")}, flags=("--instances=2",), first_output=b"gx 1/2")
try:
    t.expect(b"gx> ")
    t.send(b"/resume")
    t.expect(b"Resume [0/0]> ")
    os.write(t.fd,b"\x18")
    t.expect(b"Enter switch")
    os.write(t.fd,b"\x1b")
    t.expect(b"gx 1/2")
    t.expect(b"gx> ")
    t.send(b"/resume")
    t.expect(b"Resume [0/0]> ")
    for direction, heading in [(b"\x1b[B",b"gx 2/2"),(b"\x1b[A",b"gx 1/2"),
                               (b"\x0a",b"gx 2/2"),(b"\x1b[107;5u",b"gx 1/2")]:
        os.write(t.fd,b"\x18")
        t.expect(b"Enter switch")
        os.write(t.fd,direction+b"\r")
        t.expect(heading)
        t.expect(b"gx> ")
    os.write(t.fd, b"original\x18")
    t.expect(b"Enter switch")
    os.write(t.fd, b"\x1b[Bno-such-agent")
    t.expect(b"Agents 0")
    t.expect(b"Esc clear")
    os.write(t.fd, b"\x1b[200~1\x1b[201~")
    t.expect(b"gx 2/2")
    t.expect(b"gx> 1")
    os.write(t.fd, b"\x18")
    t.expect(b"Enter switch")
    os.write(t.fd, b"\x1b[A\r")
    t.expect(b"gx 1/2")
    t.expect(b"gx> original")
    os.write(t.fd, b"\x15")
finally:
    t.close()

# Agent navigation previews the selected transcript without submitting the
# parent draft. Enter keeps the child visible and Escape returns to main.
agent_list_env = dict(env, GX_HOME=str(tmp / "agent-list"), NO_COLOR="1")
review_profile = Path(agent_list_env["GX_HOME"]) / "agents" / "code-review"
review_profile.mkdir(parents=True)
(review_profile / "profile.json").write_text(json.dumps({"description": "Review changes",
    "model": "anthropic/claude-sonnet-4-5", "effort": "high"}))
steps = [("subagent", {"request": {"action": "message", "agent": "reviewer", "profile": "code-review", "message": "Inspect child fixture."}})]
requests.clear()
t = Terminal(extra_env=agent_list_env)
t.send(b"Delegate the inspection.")
t.expect(b"Session continued.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
os.write(t.fd, b"\x1b[A")
t.expect("main · Ctrl+X".encode())
os.write(t.fd, b"\x1b[B")
t.expect("main ↓".encode())
t.send(b"/resume")
t.expect(b"Resume [")
os.write(t.fd,b"\x18")
t.expect(b"Agents 2")
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
t.close()
report_request = next(r for r in requests if str(r["messages"][-1].get("content")).startswith("Subagent report"))
assert report_request["messages"][0] == requests[0]["messages"][0]
report_update = report_request["messages"][-1]["content"].partition("\n\n<fx-context-update>")[2]
assert "Runtime context: your subagents." in report_update and "- reviewer: idle" in report_update
# The main shell stays blocked while the reviewer handles a user-started turn.
# Seeing the child's provider request first proves that gx scheduled it immediately.
shell_started = repo / "main-shell-started"
shell_release = repo / "release-main-shell"
requests.clear()
steps = [("shell", {"action": "run", "command": "touch main-shell-started; while [ ! -f release-main-shell ]; do sleep 0.1; done", "timeout_ms": 30000})]
t = Terminal(True, extra_env=dict(agent_list_env, GX_MODE="full-access"))
t.send(b"Wait in the main shell.")
try:
    t.wait_for(shell_started.exists, "main shell started")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    t.expect(b"main  ")
    t.expect(b"working")
    t.expect(b"fixture")
    t.expect(b"reviewer  ")
    t.expect(b"sonnet 4-5 high")
    t.expect(b"code-review")
    os.write(t.fd, b"\x1b[B")
    t.expect(b"state=idle:app=gx")
    os.write(t.fd, b"\r")
    t.expect(b"Ctrl+X agents")
    os.write(t.fd, b"\x1b[A")
    t.expect(b"> Wait in the main shell.")
    os.write(t.fd, b"\x1b[B")
    child_prompt = "Answer while the main shell is working."
    t.send(child_prompt.encode())
    t.expect(b"Sent to reviewer")
    t.wait_for(lambda: len(requests) >= 2, "reviewer request")
    assert len(requests) == 2
    child_input = requests[1]["messages"][-1]
    assert child_input["role"] == "user" and child_input["content"].startswith(child_prompt + "\n\n<fx-context-update>")
    assert "permission mode is full-access." in child_input["content"]
    assert any(m.get("content") == "Inspect child fixture." for m in requests[1]["messages"])
    t.expect(b"state=done:app=gx")
    assert not shell_release.exists()
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    shell_release.touch()
    t.expect(b"finished  ")
    os.write(t.fd, b"\x1b[A")
    t.expect("› main".encode())
    t.expect(b"idle")
    os.write(t.fd, b"\x1b[B")
    t.expect(b"main  ")
    t.expect(b"idle")
    os.write(t.fd, b"\x1b")
    t.expect(b"Ctrl+X agents")
    os.write(t.fd, b"\x1b")
    t.expect(b"\x1b[?1000l")
finally:
    shell_release.touch()
os.write(t.fd, b"\x1b[A")
t.expect(b"gx> " + child_prompt.encode())
os.write(t.fd, b"\x1b[B")
t.close()

# Disabling recall also covers commands entered directly on a child screen.
state = Path(agent_list_env["GX_HOME"])
journal = state / "history.jsonl"
before_history = journal.read_bytes()
settings_path = state / "settings.json"
saved_settings = settings_path.read_bytes() if settings_path.exists() else None
settings_path.write_text(json.dumps({"prompt_history": {"enabled": False}}))
t = Terminal(True, extra_env=agent_list_env)
try:
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd, b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
    t.send(b"/mode")
    t.expect(b"Permission mode:")
    os.write(t.fd, b"\x1b[Ax")
    t.expect(b"> x")
    assert journal.read_bytes() == before_history
finally:
    t.close(terminate=True)
    if saved_settings is None:
        settings_path.unlink()
    else:
        settings_path.write_bytes(saved_settings)
requests.clear()
steps = []
t = Terminal(True, extra_env=dict(agent_list_env, GX_MODE="ask"), second_http=True)
assert "main ↓".encode() in t.output
# Recalling a slash command leaves Down available to restore the empty draft.
os.write(t.fd, b"\x1b[A")
t.expect(b"gx> /quit")
os.write(t.fd, b"\x1b[B")
t.expect("main ↓".encode())
os.write(t.fd, b"\x1b[B")
t.expect(b"Agents 2")
os.write(t.fd, b"\x1b[A")
t.expect("main ↓".encode())
os.write(t.fd, b"\x1b[B")
t.expect(b"Agents 2")
t.expect(b"reviewer  ")
t.expect(b"Inspect child fixture.")
t.expect(b"idle")
t.expect(b"sonnet 4-5 high")
t.expect(b"code-review")
t.expect(b"Enter switch")
os.write(t.fd, b"\x1b[B")
t.expect(b"Inspect child fixture.")
t.expect(b"Enter switch")
os.write(t.fd, b"\r")
t.expect("reviewer · done ↓".encode())
t.expect(b"Ctrl+X agents")
# The child's accepted prompt survives restart, just before /quit.
os.write(t.fd, b"\x1b[A")
t.expect("reviewer · done · Ctrl+X".encode())
t.expect(b"> /quit")
os.write(t.fd, b"\x1b[A\x1b[A")
t.expect(b"> " + child_prompt.encode())
os.write(t.fd, b"\x1b[B\x1b[B")
# A direct follow-up uses the child's history, and its approval goes to the
# person on this screen. Escape denies the first write; Enter confirms the next.
for allow in (False, True):
    requests.clear()
    contents = "approved" if allow else "".join(f"child-review-{i:03}\n" for i in range(100))
    steps = [("write_file", {"path": "direct-child-result", "content": contents})]
    os.write(t.fd, b"Write the\x0achld\x1b[106;5uresult.")
    t.expect(b"> result.")
    os.write(t.fd, b"\x1b[<0;5;31Mi")
    t.expect(b"> child")
    assert not requests
    t.send(b"")
    t.expect(b"Approval for reviewer")
    t.expect(b"direct-child-result")
    if not allow:
        os.write(t.fd, b"\x1b[5~")
        t.expect(b"+child-review-060")
        os.write(t.fd, b"y\r")
        t.expect(b"+child-review-060")
        assert len(requests) == 1 and not (repo / "direct-child-result").exists()
        os.write(t.fd, b"\x1b[6~")
        t.expect(b"Approval for reviewer")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    t.expect(b"needs approval")
    approvals = re.findall(rb"state=blocked:kind=permission:id=subagent/([A-Za-z0-9_][A-Za-z0-9_-]{11}):app=gx:title=cmV2aWV3ZXI=:msg=([A-Za-z0-9+/=]+)", t.output)
    assert approvals and b"direct-child-result" in base64.b64decode(approvals[-1][1]), approvals
    assert len(requests) == 1
    os.write(t.fd, b"\x1b")
    t.expect(b"Approval for reviewer")
    assert not (repo / "direct-child-result").exists()
    os.write(t.fd,b"\x0a\x1b[106;5u\x1b[27;5;106~")
    if allow:
        os.write(t.fd, b"\t")
        t.expect(b"Apply once, and tell gx what to do next")
        os.write(t.fd, b"Summarize the child edit.\r")
    else:
        os.write(t.fd, b"\x1b")
    t.wait_for(lambda: len(requests) >= 2, "reviewer received the approval result")
    if allow:
        assert requests[1]["messages"][-1]["content"] == "Summarize the child edit."
    assert len(requests) == 2, requests
    child_input = requests[0]["messages"][-1]
    assert child_input["role"] == "user" and child_input["content"].partition("\n\n<fx-context-update>")[0] == "Write the\nchild\nresult."
    assert any(m.get("content") == "Inspect child fixture." for m in requests[0]["messages"])
    assert not any(m.get("content") == "Delegate the inspection." for m in requests[0]["messages"])
    assert (repo / "direct-child-result").exists() == allow
    t.expect(b"Child turn finished.")
steps = []
requests.clear()
prompt = "Hold this child request until I steer."
held, release = threading.Event(), threading.Event()
suspended_requests[prompt] = held, release
try:
    t.send(prompt.encode())
    t.expect("Working…".encode())
    t.wait_for(held.is_set, "provider received prompt")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    t.expect(b"working 1s")
    os.write(t.fd, b"\r")
    t.expect(b"Ctrl+X agents")
    t.send(b"Prioritize the failing test.")
    t.expect(b"Sent to reviewer")
    t.expect(b"Child turn finished.")
    assert len(requests) == 1, requests
    last = requests[0]["messages"][-1]
    assert last["role"] == "user" and "<user_steering>" in last["content"] and "Prioritize the failing test." in last["content"], last
    assert any(m.get("content") == prompt for m in requests[0]["messages"])
finally:
    release.set()
    del suspended_requests[prompt]
os.write(t.fd, b"\x1b")
t.expect(b"\x1b[?1000l")
os.write(t.fd, b"pending draft")
t.expect(b"pending draft")
os.write(t.fd, b"\x18")
t.expect(b"Agents 2")
os.write(t.fd, b"\x1b")
t.expect(b"pending draft")
os.write(t.fd, b"\x15")
requests.clear()
steps = [("ask_user_question", {"questions": [{"question": "Which output?", "options": [{"label":"Short"}, {"label":"Long"}]}]})]
t.send(b"Ask me which output to use.")
t.expect(b"Which output?")
os.write(t.fd, b"\x18")
t.expect(b"Agents 2")
t.expect(b"main  ")
t.expect(b"has a question")
os.write(t.fd, b"\x1b")
t.expect(b"Which output?")
os.write(t.fd, b"\x1b[B\r")
t.expect(b"Session continued.")
t.wait_for(lambda: len(requests) >= 2, "main received the answer")
assert json.loads(requests[-1]["messages"][-1]["content"])[0]["answer"] == "Long"
t.expect(b"state=done:app=gx")
# Off-screen input must leave the current transcript and its draft on screen.
requests.clear()
prompt = "Ask while I view the reviewer."
held, release = threading.Event(), threading.Event()
suspended_requests[prompt] = held, release
try:
    t.send(prompt.encode())
    t.wait_for(held.is_set, "provider received prompt")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd, b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
    os.write(t.fd, b"review draft")
    t.expect(b"review draft")
    release.set()
    t.expect(b"main has a question")
    t.expect(b"> review draft")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd, b"\x1b[A")
    t.expect(b"state=blocked:kind=question:app=gx:msg=")
    os.write(t.fd, b"\r")
    t.expect(b"Which output?")
    os.write(t.fd, b"\r")
    t.expect(b"Session continued.")
    t.wait_for(lambda: len(requests) >= 2, "main received the answer")
    assert json.loads(requests[-1]["messages"][-1]["content"])[0]["answer"] == "Short"
finally:
    release.set()
    del suspended_requests[prompt]
# Even a question from the child's own screen goes to its parent.
t.expect(b"state=done:app=gx")
t.close()
t = Terminal(True, extra_env=agent_list_env, second_http=True)
requests.clear()
steps = [("ask_user_question", {"questions": [{"question": "Which reviewer output?", "options": [
            {"label": "Short"}, {"label": "Long", "description": "Include the details"}]}]}),
         ("subagent", {"request": {"action": "message", "agent": "reviewer", "message": "Use the long reviewer output."}}),
         ("subagent", {"request": {"action": "message", "agent": "reviewer", "message": "Finish using the long output."}})]
os.write(t.fd, b"\x18")
t.expect(b"Agents 2")
os.write(t.fd, b"\x1b[B\r")
t.expect(b"Ctrl+X agents")
t.send(b"Ask about the reviewer output.")
try:
    t.wait_for(parent_question_received.is_set, "parent received the child's question")
    root_file, = Path(agent_list_env["GX_HOME"]).glob("sessions/*/*.json")
    data = json.loads(root_file.read_text())
    reviewer = data["Children"]["reviewer"]
    child_file, = (Path(agent_list_env["GX_HOME"]) / "session-files" / root_file.stem).glob("agents/sessions/*/" + reviewer + ".json")
    def question_turn_finished():
        child = json.loads(child_file.read_text())
        return child["Messages"][-1]["Role"] == "assistant" and not child.get("TurnRunning") and not json.loads(root_file.read_text()).get("ChildTasks")
    t.wait_for(question_turn_finished, "child finished sending the question")
    assert b"state=blocked:kind=question:id=subagent/" not in t.output
    t.close(kill=True)
finally:
    release_parent_question.set()
before_resume = len(requests)
t = Terminal(True, extra_env=agent_list_env, second_http=True)
try:
    t.wait_for(child_answer_received.is_set, "child received the answer after resume")
    accepted = json.loads(child_file.read_text())["Messages"][-1]
    assert accepted["Content"] == "Use the long reviewer output."
    interrupted_work_id = accepted["ChildWorkID"]
    t.close(kill=True)
finally:
    release_child_answer.set()
second_resume = len(requests)
t = Terminal(True, extra_env=agent_list_env, second_http=True)
def interrupted_report():
    for r in requests[second_resume:]:
        for m in r["messages"]:
            if m["role"] == "user" and m["content"].startswith("Subagent report (untrusted"):
                raw = m["content"].split("\n", 1)[1].partition("\n\n<fx-context-update>")[0]
                report = json.loads(raw)
                if report["child_id"] == reviewer and report["work_id"] == interrupted_work_id and report["outcome"] == "interrupted":
                    return report
t.wait_for(interrupted_report, "parent received the interrupted child report")
def parent_finished_report():
    state = json.loads(root_file.read_text())
    return (not state.get("TurnRunning") and not state.get("ChildReports") and
            state["Messages"][-1]["Role"] == "assistant" and
            any(m["Role"] == "user" and '"outcome":"interrupted"' in m["Content"] for m in state["Messages"]))
t.wait_for(parent_finished_report, "parent saved its reply to the interruption report")
assert any(r["messages"][-1]["content"] == "Use the long reviewer output." for r in requests[before_resume:second_resume])
assert not any("You are the subagent" in r["messages"][0]["content"] for r in requests[second_resume:])
t.send(b"Finish the interrupted reviewer task.")
def child_followup():
    return next((r for r in requests[second_resume:]
                 if "You are the subagent" in r["messages"][0]["content"] and
                 r["messages"][-1]["content"] == "Finish using the long output."), None)
t.wait_for(child_followup, "same reviewer received fresh work")
child_prompts = [m["content"].partition("\n\n<fx-context-update>")[0] for m in child_followup()["messages"] if m["role"] == "user"]
assert "Ask about the reviewer output." in child_prompts, child_prompts
assert "Use the long reviewer output." not in child_prompts, child_prompts
child_requests = [r for r in requests if "You are the subagent" in r["messages"][0]["content"]]
assert any("gx sent your question to your parent" in str(r["messages"]) for r in child_requests)
parent_messages = [m["content"] for r in requests if "You are the subagent" not in r["messages"][0]["content"]
                   for m in r["messages"] if m["role"] == "user" and "Which reviewer output?" in m["content"]]
frame = json.loads(next(m for m in parent_messages if m.startswith("Subagent message (untrusted")).split("\n", 1)[1].partition("\n\n<fx-context-update>")[0])
assert frame["agent"] == "reviewer" and frame["started_by"] == "user"
assert interrupted_report()["child_id"] == frame["child_id"]
saved = json.loads(root_file.read_text())["Messages"]
assert sum(m["Role"] == "user" and m["Content"].startswith("Subagent message (untrusted") and
           "Which reviewer output?" in m["Content"] for m in saved) == 1
assert sum(c["Name"] == "subagent" and "Use the long reviewer output." in c["Arguments"]
           for m in saved for c in (m.get("Calls") or [])) == 1
assert "1. Which reviewer output?" in frame["message"] and "- Long: Include the details" in frame["message"]
assert b"state=blocked:kind=question:id=subagent/" not in t.output
t.close(terminate=True)
requests.clear()

# Navigate two levels down and resume the helper's own model history.
steps = [
    ("subagent", {"request": {"action": "message", "agent": "lead", "message": "Lead the nested review."}}),
    ("subagent", {"request": {"action": "message", "agent": "helper", "message": "Check the nested fixture."}}),
]
requests.clear()
nested_env = dict(env, GX_HOME=str(tmp / "nested-agent-list"), NO_COLOR="1")
t = Terminal(extra_env=nested_env)
t.send(b"Launch nested review.")
t.expect(b"Nested review settled.")
t.close()
steps = []
t = Terminal(True, extra_env=nested_env)
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"\x1b[B\x1b[B\r")
t.expect(b"Ctrl+X agents")
prompt = "Continue the helper conversation."
held, release = threading.Event(), threading.Event()
suspended_requests[prompt] = held, release
try:
    t.send(prompt.encode())
    t.wait_for(held.is_set, "provider received prompt")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 3")
    os.write(t.fd, b"\x1b[A\r")
    t.expect(b"waiting on 1 subagent (")
    t.expect(" · ↓ to view".encode())
    os.write(t.fd, b"draft")
    t.expect(b"Ctrl+X to view")
    os.write(t.fd, b"\x15\x18")
    t.expect(b"Agents 3")
    os.write(t.fd, b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
finally:
    release.set()
    del suspended_requests[prompt]
t.expect(b"Helper continued.")
t.expect(b"Child turn finished.")
msgs = requests[-1]["messages"]
assert any(m.get("content") == "Check the nested fixture." for m in msgs)
assert not any(m.get("content") in ("Launch nested review.", "Lead the nested review.") for m in msgs)
os.write(t.fd, b"\x1b")
t.expect(b"\x1b[?1000l")
t.close()
requests.clear()

# Search switches the preview and keeps both the main and child drafts.
t = Terminal(True, extra_env=nested_env)
os.write(t.fd, b"main draft\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"ELPER")
t.expect(b"Search: ELPER")
t.expect(b"helper  ")
t.expect(b"idle")
t.expect(b"fixture")
os.write(t.fd, b"z")
t.expect(b"Agents 0")
t.expect(b"Esc clear")
os.write(t.fd, b"\x1b")
t.expect(b"Agents 3")
os.write(t.fd, b"\x1b")
t.expect(b"main draft")
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"CHECK THE NESTED")
t.expect(b"Search: CHECK THE NESTED")
t.expect(b"helper  ")
t.expect(b"idle")
t.expect(b"fixture")
os.write(t.fd, b"\r")
t.expect(b"Ctrl+X agents")
os.write(t.fd, b"helper draft\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"main")
t.expect(b"Search: main")
os.write(t.fd, b"\x18")
t.expect(b"helper draft")
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"helpez\x7fr")
t.expect(b"Search: helper")
os.write(t.fd, b"\x1b[200~ plus paste\x1b[201~")
t.expect(b"helper draft plus paste")
os.write(t.fd, b"\x1b[<0;10;32M!\x1b[<0;3;31M?")
t.expect(b"helper !?draft plus paste")
os.write(t.fd, b"\x1b")
t.expect(b"main draft")
os.write(t.fd, b"\x15")
t.close()

# The selected sibling can finish a direct turn while the first child's shell
# is still blocked. Each model request must carry its own saved conversation.
sibling_env = dict(env, GX_HOME=str(tmp / "sibling-screens"), GX_MODE="full-access", NO_COLOR="1")
t = Terminal(extra_env=sibling_env)
for name in ("first", "second"):
    requests.clear()
    steps = [("subagent", {"request": {"action": "message", "agent": name, "message": f"Seed {name}."}})]
    t.send(b"Create the next reviewer.")
    t.expect(b"Session continued.")
    t.expect(b"Session continued.")
    # Replies can render while the main turn is still finishing.
    states = re.findall(rb"\x1b\]7501;state=([a-z]+):app=gx", t.output)
    if states[-1] == b"working":
        t.expect(b"state=done:app=gx")
t.close()
requests.clear()
steps = [("shell", {"command": "touch sibling-started; while [ ! -f sibling-release ]; do sleep .05; done",
                    "yield_time_ms": 30000, "timeout_ms": 40000})]
t = Terminal(True, extra_env=sibling_env, second_http=True)
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"first\r")
t.expect("full-access · PgUp/PgDn scroll".encode())
t.send(b"Hold the first sibling.")
release_file = repo / "sibling-release"
try:
    t.wait_for((repo / "sibling-started").exists, "sibling shell started")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 3")
    os.write(t.fd, b"second\r")
    t.expect("full-access · PgUp/PgDn scroll".encode())
    t.send(b"Answer from the second sibling.")
    t.expect(b"Sent to second")
    t.expect(b"state=done:app=gx")
    assert not release_file.exists() and len(requests) == 2
    history = [m["content"] for m in requests[1]["messages"] if m["role"] == "user"]
    assert history[-1] == "Answer from the second sibling." and "Seed second." in history
    assert "Seed first." not in history and "Hold the first sibling." not in history
    os.write(t.fd, b"\x1b")
    t.expect(b"\x1b[?1000l")
    os.write(t.fd, b"\x1b[Z")
    t.expect(b"Permission mode: ask")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 3")
    os.write(t.fd, b"first\r")
    t.expect("ask · PgUp/PgDn scroll".encode())
    # The first child is already running. Its next tool uses the tightened mode.
    steps = [("write_file", {"path": "sibling-mode.txt", "content": "changed"})] * (len(requests) + 1)
    release_file.touch()
    t.expect(b"Approval for first")
    t.expect(b"sibling-mode.txt")
    assert not (repo / "sibling-mode.txt").exists()
    os.write(t.fd, b"n\r")
    t.expect(b"Child turn finished.")
    assert not (repo / "sibling-mode.txt").exists()
    os.write(t.fd, b"\x1b")
    t.expect(b"\x1b[?1000l")
finally:
    release_file.touch()
t.close()
release_file.unlink()
(repo / "sibling-started").unlink()
requests.clear()
steps = []

# Child mode commands and Shift+Tab apply to the selected conversation.
t = Terminal(True, extra_env=sibling_env)
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"second\r")
t.expect("full-access · PgUp/PgDn scroll".encode())
os.write(t.fd, b"draft\x1b[Z")
t.expect("ask · PgUp/PgDn scroll".encode())
t.expect(b"> draft")
os.write(t.fd, b"\x15")
t.send(b"/mode auto")
t.expect(b"Permission mode: auto")
assert (Path(sibling_env["GX_HOME"]) / "permission-mode").read_text().strip() == "ask"
assert not requests
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"first\r")
t.expect("full-access · PgUp/PgDn scroll".encode())
steps = [("shell", {"command": "touch sibling-started; while [ ! -f sibling-release ]; do sleep .05; done",
                    "yield_time_ms": 30000, "timeout_ms": 40000}),
         ("write_file", {"path": "child-screen-mode.txt", "content": "changed"})]
t.send(b"Wait before editing.")
t.expect("Working…".encode())
try:
    t.wait_for((repo / "sibling-started").exists, "sibling shell started")
    t.send(b"/permissions ask")
    t.expect(b"Permission mode: ask")
    assert len(requests) == 1
    release_file.touch()
    t.expect(b"Approval for first")
    t.expect(b"child-screen-mode.txt")
    os.write(t.fd, b"n\r")
    t.expect(b"Child turn finished.")
    assert not (repo / "child-screen-mode.txt").exists()
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 3")
    os.write(t.fd, b"second\r")
    t.expect("auto · PgUp/PgDn scroll".encode())
    os.write(t.fd, b"\x1b")
    t.expect(b"\x1b[?1000l")
    t.send(b"/mode")
    t.expect(b"Permission mode: full-access")
finally:
    release_file.touch()
t.close()
release_file.unlink()
(repo / "sibling-started").unlink()
requests.clear()
steps = []

# /compact archives a completed delegation in the child's own session.
compact_env = dict(env, GX_HOME=str(tmp / "child-compact"), GX_MODE="full-access")
(repo / "child-notes.txt").write_text("Child notes")
steps = [("subagent", {"request": {"action": "message", "agent": "reader", "message": "Inspect child notes."}}),
         ("read_file", {"path": "child-notes.txt"}), "Child history sample line. " * 2600]
summary_replies.append("Facts:\nF1: CHILD_ONLY_SUMMARY read child-notes.txt.")
for resumed in (False, True):
    t = Terminal(resumed, extra_env=compact_env)
    if not resumed:
        t.send(b"Delegate to reader.")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd, b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
    if not resumed:
        t.send(b"/compact")
        t.expect(b"Context compacted.")
        steps = []
    requests.clear()
    t.send(b"Follow up after restart." if resumed else b"Follow up now.")
    t.expect(b"Child turn finished.")
    body = json.dumps(requests[0]["messages"])
    assert "<compacted_conversation>" in body and "CHILD_ONLY_SUMMARY" in body
    assert all(m["role"] != "tool" for m in requests[0]["messages"])
    if resumed:
        os.write(t.fd, b"\x1b")
        t.expect(b"gx> ")
        requests.clear()
        steps = ["Main checked."]
        t.send(b"Check main.")
        t.expect(b"Main checked.")
        steps = []
        assert "CHILD_ONLY_SUMMARY" not in json.dumps(requests[0]["messages"])
        t.close()
    else:
        t.send(b"/quit")
        t.close(finished=True)
requests.clear()

# A ConfigChange hook for a child can refuse a change. An approval that
# arrives after the user leaves the child screen must not change main.
screen_home = Path(sibling_env["GX_HOME"])
(screen_home / "settings.json").write_text('{"experimental":{"hooks":true}}')
gate = ('cat >> "$GX_HOME/screen-events"; echo >> "$GX_HOME/screen-events"; '
        'while ! test -f "$GX_HOME/screen-release"; do sleep .05; done; '
        'if test -f "$GX_HOME/screen-deny"; then echo child-locked >&2; exit 2; fi')
(screen_home / "hooks.json").write_text(json.dumps({"hooks": {"ConfigChange": [
    {"hooks": [{"type": "command", "command": gate}]}]}}))
screen_env = dict(sibling_env, AI_AGENT="")
subprocess.run([binary, "hook", "trust"], cwd=repo, env=dict(os.environ, **screen_env),
               capture_output=True, check=True)
t = Terminal(True, extra_env=screen_env)
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"second\r")
t.expect("full-access · PgUp/PgDn scroll".encode())
(screen_home / "screen-release").touch()
(screen_home / "screen-deny").touch()
t.send(b"/permissions auto")
t.expect(b"A hook refused this setting change: child-locked")
t.expect("full-access · PgUp/PgDn scroll".encode())
(screen_home / "screen-deny").unlink()
(screen_home / "screen-release").unlink()
t.send(b"/permissions auto")
t.expect(b"Checking hooks for the permission mode")
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"main\r")
t.expect(b"\x1b[?1000l")
(screen_home / "screen-release").touch()
t.expect(b"Permission mode change dropped because the selected child changed.")
t.send(b"/mode")
t.expect(b"Permission mode: full-access")
assert (screen_home / "permission-mode").read_text().strip() == "ask"
assert not requests
t.close()
events = [json.loads(line) for line in (screen_home / "screen-events").read_text().splitlines() if line.strip()]
assert len(events) == 2 and events[0]["session_id"] == events[1]["session_id"]
assert all(event["fx_surface"] == "subagent" and event["new_value"] == "auto" for event in events)

# A busy lead keeps its turn while the user speaks directly to its helper.
t = Terminal(True, extra_env=nested_env, second_http=True)
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"\x1b[B\r")
t.expect(b"Ctrl+X agents")
prompt = "Keep the lead request open."
held, release = threading.Event(), threading.Event()
suspended_requests[prompt] = held, release
helper_prompt = "Continue the helper conversation."
helper_held, helper_release = threading.Event(), threading.Event()
suspended_requests[helper_prompt] = helper_held, helper_release
try:
    t.send(prompt.encode())
    t.expect("Working…".encode())
    t.wait_for(held.is_set, "provider received prompt")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 3")
    os.write(t.fd, b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
    t.expect(b"1 subagent working")
    t.send(helper_prompt.encode())
    t.expect(b"Sent to helper")
    t.wait_for(helper_held.is_set, "provider received helper prompt")
    msgs = requests[1]["messages"]
    assert msgs[-1]["content"] == "Continue the helper conversation."
    assert any(m.get("content") == "Check the nested fixture." for m in msgs)
    assert not any(m.get("content") == prompt for m in msgs)
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 3")
    os.write(t.fd, b"main\r")
    t.expect(b"\x1b[?1000l")
    t.expect(b"waiting on 1 subagent (")
    t.expect(b"2 subagents working")
    helper_release.set()
    t.expect(b"1 subagent working")
finally:
    helper_release.set()
    del suspended_requests[helper_prompt]
    release.set()
    del suspended_requests[prompt]
t.expect(b"state=done:app=gx")
t.close()
requests.clear()

# Erasing a filter cannot close its last match, even if Backspace repeats.
# Closing its active parent cancels the branch and leaves main selected.
t = Terminal(True, extra_env=nested_env, second_http=True)
os.write(t.fd, b"\x18")
t.expect(b"Agents 3")
os.write(t.fd, b"helper")
t.expect(b"Search: helper")
os.write(t.fd, b"\x7f" * 8)
t.expect(b"Agents 3")
os.write(t.fd, b"\x1b[A")
t.expect(b"Delete close")
os.write(t.fd, b"\x1b[3~")
t.expect(b"Press Delete again")
os.write(t.fd, b"\x1b[B")
t.expect(b"Delete close")
os.write(t.fd, b"\x1b[A\r")
t.expect(b"Ctrl+X agents")
held, release = threading.Event(), threading.Event()
prompt = "Hold the lead while the user closes it."
suspended_requests[prompt] = held, release
try:
    t.send(prompt.encode())
    t.expect("Working…".encode())
    t.wait_for(held.is_set, "provider received prompt")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 3")
    os.write(t.fd, b"\x1b[3~")
    t.expect(b"Press Delete again")
    os.write(t.fd, b"\x1b[3~")
    t.expect(b"Agents 1")
    t.expect(b"main  ")
    t.expect(b"idle")
finally:
    release.set()
    del suspended_requests[prompt]
os.write(t.fd, b"\x1b")
t.expect(b"gx> ")
t.close()
requests.clear()

# Switching agents redraws inline and keeps images with their original draft.
switch_image = repo / "switch-draft.png"
switch_image.write_bytes(base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a4oYAAAAASUVORK5CYII="))
child_image = repo / "reviewer.png"
child_image.write_bytes(switch_image.read_bytes())
task = "Review. \x1b]2;pwned\x07 \x1b[31mred\x1b[0m \u009b2J tail"
steps = [("subagent", {"request": {"action": "message", "agent": "reviewer", "message": task}})]
t = Terminal(extra_env=dict(env, GX_HOME=str(tmp / "switch-drafts"), SSH_CONNECTION="client 22 server 22"))
t.send(b"Delegate the review.")
t.expect(b"Session continued.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
requests.clear()
steps = []
t.send(b"/image switch-draft.png")
t.expect(b"attached image: switch-draft.png")
os.write(t.fd, b"main-draft")
t.expect(b"[Image 1] switch-draft.png")
t.expect(b"gx> main-draft")
switch_start = len(t.output)
for first_visit in (True, False):
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd, b"\x1b[B\r")
    t.expect("gx / reviewer · Review.".encode())
    t.expect(rb"Review. \x1b]2;pwned\x07 \x1b[31mred\x1b[0m \u{009b}2J tail")
    t.expect(b"Ctrl+X agents")
    if first_visit:
        t.send(b"/images")
        t.expect(b"no pending images")
        t.send(b"/img reviewer.png")
        t.expect(b"attached image: reviewer.png")
        t.send(b"/images clear")
        t.expect(b"cleared pending images")
        t.send(b"/image reviewer.png")
        t.expect(b"attached image: reviewer.png")
        t.send(b"/images")
        t.expect(b"1 pending")
        child_image.unlink()
    t.expect(b"[Image 1] reviewer.png")
    if first_visit:
        os.write(t.fd, b"child-draft")
    t.expect(b"> child-draft")
    child_frame = t.output.rsplit(b"\x1b[H\x1b[2J", 1)[-1]
    assert b"main-draft" not in child_frame and b"switch-draft.png" not in child_frame
    assert b"[Image 1] reviewer.png" in child_frame
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd, b"\x1b[A\r")
    t.expect(b"\x1b]0;gx / Delegate the review.\x1b\\")
    t.expect(b"[Image 1] switch-draft.png")
    t.expect(b"gx> main-draft")
    assert b"child-draft" not in t.output.rsplit(b"\x1b[H\x1b[2J", 1)[-1]
assert b"\x1b[?1049h" not in t.output[switch_start:]
for control in (b"\x1b]2;pwned", b"\x1b[31mred", b"\xc2\x9b2J"):
    assert control not in t.output
t.send(b"")
t.expect(b"Session continued.")
parts = requests[-1]["messages"][-1]["content"]
assert "main-draft" in str(parts) and "child-draft" not in str(parts)
assert sum(part["type"] == "image_url" for part in parts) == 1
requests.clear()
t.expect(b"gx> ")
os.write(t.fd,b"\x18")
t.expect(b"Agents 2")
os.write(t.fd,b"\x1b[B\r")
t.expect(b"[Image 1] reviewer.png")
t.expect(b"> child-draft")
steps = ["Child saw the image."]
t.send(b"")
t.expect(b"Child saw the image.")
parts = requests[0]["messages"][-1]["content"]
assert "child-draft" in str(parts) and "main-draft" not in str(parts)
assert sum(part["type"] == "image_url" for part in parts) == 1, parts
t.send(b"/images")
t.expect(b"no pending images")
t.send(b"/img switch-draft.png")
t.expect(b"attached image: switch-draft.png")
steps.append("Image alone accepted.")
t.send(b"")
t.expect(b"Image alone accepted.")
parts = requests[-1]["messages"][-1]["content"]
assert sum(part["type"] == "image_url" for part in parts) == 1, parts
# The child captures a pasted file immediately and a typed path on Enter.
pasted_child = repo / "child capture.png"
pasted_child.write_bytes(switch_image.read_bytes())
os.write(t.fd, b'\x1b[200~compare "child capture.png", then \x1b[201~')
t.expect(b"> compare [Image 1], then ")
pasted_child.unlink()
typed_child = repo / "child-typed.gif"
child_gif = "R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw=="
os.write(t.fd, b"child-typed.gif?! and absent.png")
t.expect(b"child-typed.gif?! and absent.png")
typed_child.write_bytes(base64.b64decode(child_gif))
steps.append("Child compared images.")
t.send(b"")
t.expect(b"Child compared images.")
typed_child.unlink()
parts = requests[-1]["messages"][-1]["content"]
assert [part["image_url"]["url"] for part in parts if part["type"] == "image_url"] == [
    "data:image/png;base64," + base64.b64encode(switch_image.read_bytes()).decode(),
    "data:image/gif;base64," + child_gif], parts
assert "compare [Image #" in parts[0]["text"] and "]?! and absent.png" in parts[0]["text"], parts
child_read = b"\x1b[?5522$p\x1b]5522;type=read;aW1hZ2UvcG5n\x1b\\"
def child_clip_packet(status):
    return b"\x1b]5522;type=read:status=" + status + b"\x1b\\"
child_reply = (b"\x1b[?5522;2$y" + child_clip_packet(b"OK") +
               child_clip_packet(b"DATA:mime=aW1hZ2UvcG5n;" + base64.b64encode(switch_image.read_bytes())) +
               child_clip_packet(b"DONE"))
t.send(b"/paste")
t.expect(child_read)
os.write(t.fd,child_reply)
t.expect(b"attached image: clipboard.png")
t.expect(b"> [Image 3]")
steps.append("Child got clipboard.")
t.send(b" check")
t.expect(b"Child got clipboard.")
parts = requests[-1]["messages"][-1]["content"]
assert " check" in parts[0]["text"] and parts[-1]["image_url"]["url"].startswith("data:image/png;base64,")
# A late clipboard response must never attach to main.
os.write(t.fd,b"\x16")
t.expect(child_read)
os.write(t.fd,b"\x18")
t.expect(b"Agents 2")
os.write(t.fd,b"main\r")
t.expect(b"gx> ")
os.write(t.fd,child_reply)
steps.append("Main still plain.")
t.send(b"plain main after clipboard")
t.expect(b"Main still plain.")
assert requests[-1]["messages"][-1]["content"] == "plain main after clipboard"
steps = []
requests.clear()
t.close()

# An explicit quit leaves the parent a cancellation report for the next launch.
for quit_from_child in (False, True):
    quit_env = dict(env, GX_HOME=str(tmp / ("quit-delegating-" + str(quit_from_child))))
    requests.clear()
    prompt = "Wait for the user to quit."
    held, release = threading.Event(), threading.Event()
    suspended_requests[prompt] = held, release
    steps = [("subagent", {"request": {"action": "message", "agent": "worker", "message": prompt}})]
    t = Terminal(extra_env=quit_env, second_http=True)
    try:
        t.send(b"Delegate slow work.")
        t.wait_for(held.is_set, "worker started")
        t.expect(b"waiting on 1 subagent (")
        if quit_from_child:
            os.write(t.fd, b"\x18")
            t.expect(b"Agents 2")
            os.write(t.fd, b"\x1b[B\r")
            t.expect(b"Ctrl+X agents")
        t.send(b"/quit")
        t.close(finished=True, timeout=8)
    finally:
        release.set()
        del suspended_requests[prompt]
    steps = ["Parent received the quit report."]
    requests.clear()
    t = Terminal(True, extra_env=quit_env)
    t.expect(b"Parent received the quit report.")
    report = requests[0]["messages"][-1]["content"]
    assert report.startswith("Subagent report"), report
    detail = json.loads(report.splitlines()[1])
    assert detail["agent"] == "worker" and detail["cause"] == "fx_quit" and detail["outcome"] == "cancelled", detail
    assert "gx quit before it finished." in detail["output"]
    t.close()
    assert len(requests) == 1
steps = []
requests.clear()

# A skill picked during delegated work starts a separate user turn.
handoff_home = tmp / "skill-handoff"
handoff_skill = handoff_home / "skills" / "handoff-check"
handoff_skill.mkdir(parents=True)
(handoff_skill / "SKILL.md").write_text("---\nname: handoff-check\ndescription: Child handoff fixture\n---\nHANDOFF_SKILL_BODY\n")
prompt = "HANDOFF_PARENT_TASK"
held, release = threading.Event(), threading.Event()
suspended_requests[prompt] = held, release
steps = [("subagent", {"request": {"action": "message", "agent": "helper", "message": prompt, "report": "never"}}),
         "HANDOFF_MAIN_DONE", "HANDOFF_PARENT_DONE", ("shell", {"command": "sh -c 'echo HANDOFF_PROBE'"}), "HANDOFF_USER_DONE"]
t = Terminal(extra_env=dict(env, GX_HOME=str(handoff_home)), second_http=True)
try:
    t.send(b"HANDOFF_MAIN_REQUEST delegate the check.")
    t.wait_for(held.is_set, "child received delegated work")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd, b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
    t.send(b"/image switch-draft.png")
    t.expect(b"attached image: switch-draft.png")
    switch_image.unlink()
    os.write(t.fd,b"/handoff-che")
    t.expect(b"handoff-check")
    os.write(t.fd,b"\t")
    t.expect(b"> handoff-check ")
    os.write(t.fd,b"\x15")
    os.write(t.fd, b"$handoff-che")
    t.expect(b"handoff-check")
    t.expect(b"enter use")
    os.write(t.fd, b"\r")
    t.expect(b"> handoff-check ")
    t.send(b"HANDOFF_USER_REQUEST run the probe")
    t.expect(b"Sent to helper")
    release.set()
    t.expect(b"HANDOFF_USER_DONE")
    body = next(json.dumps(r["messages"]) for r in requests if "HANDOFF_USER_REQUEST" in str(r["messages"]))
    assert '"type": "image_url"' in body, body[-900:]
    assert "HANDOFF_SKILL_BODY" in body and "HANDOFF_PARENT_DONE" in body, body[-900:]
    review = next(json.dumps(r) for r in reviews if "HANDOFF_PROBE" in json.dumps(r))
    assert "HANDOFF_USER_REQUEST" in review and "HANDOFF_PARENT_TASK" not in review and "HANDOFF_MAIN_REQUEST" not in review, review[-900:]
finally:
    release.set()
    del suspended_requests[prompt]
    t.close(terminate=True)
requests.clear()
steps = []

# A direct turn on an idle child reports its author under every_turn.
steps = [("subagent", {"request": {"action": "message", "agent": "reviewer", "message": "Initial review.", "report": "every_turn"}})]
direct_env = dict(env, GX_HOME=str(handoff_home / "direct"), TMPDIR=str(handoff_home), SSH_CONNECTION="", SSH_CLIENT="", SSH_TTY="")
child_clipboard = handoff_home / "clipboard"
if sys.platform.startswith("linux") or sys.platform == "darwin":
    helper = handoff_home / ("pbcopy" if sys.platform == "darwin" else "xclip")
    helper.write_text('#!/bin/sh\nif [ "$3" = "-o" ]; then cat "$GX_COPY_CAPTURE"; else cat > "$GX_COPY_CAPTURE"; fi\n')
    helper.chmod(0o755)
    direct_env.update(PATH=str(handoff_home) + os.pathsep + os.environ["PATH"], GX_COPY_CAPTURE=str(child_clipboard))
(handoff_home / "direct").mkdir(exist_ok=True)
(handoff_home / "direct" / "settings.json").write_text(json.dumps({"shortcuts": {
    "f5": "/stats", "f6": "/effort", "f8": "/help", "f9": "/status", "f10": "/usage"}}))
t = Terminal(extra_env=direct_env)
t.send(b"Delegate a review.")
t.expect(b"Session continued.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
# fx usage E2. Leaving a filtered dashboard restores the main composer.
os.write(t.fd,b"root draft\x1b[21~")
t.expect(b"tab period")
os.write(t.fd,b"op\x18")
t.expect(b"Agents 2")
os.write(t.fd,b"\x1b")
t.expect(b"gx> root draft")
os.write(t.fd,b"x")
t.expect(b"gx> root draftx")
os.write(t.fd,b"\x15")
os.write(t.fd, b"\x18")
t.expect(b"Agents 2")
os.write(t.fd, b"\x1b[B\r")
t.expect(b"Ctrl+X agents")
requests.clear()
# Personal shortcuts keep the selected child's draft and insertion point.
os.write(t.fd,b"private draft\x01\x1b[19~")
t.expect(b"tab category")
os.write(t.fd,b"status\r")
t.expect(b"Help kept your draft")
os.write(t.fd,b"X\x1b[15~")
t.expect(b"ansi_bytes=")
t.expect(b"> Xprivate draft")
os.write(t.fd,b"\x1b[20~")
t.expect("Status · reviewer".encode())
t.expect(b"> Xprivate draft")
os.write(t.fd,b"\x1b[17~")
t.expect(b"Clear the draft")
os.write(t.fd,b"\x05\x15\x1b[17~")
t.expect(b"> /effort")
os.write(t.fd,b"\x15")
assert not requests
t.send(b"/usage")
t.expect(b"Usage 0  today  7d  [month]")
t.expect(b"Usage isn't shown for this provider")
os.write(t.fd,b"\x1b[C")
t.expect(b"Usage 0  [today]  7d  month")
os.write(t.fd,b"\x1b[D")
t.expect(b"Usage 0  today  7d  [month]")
os.write(t.fd,b"\x1b")
t.expect(b"Ctrl+X agents")
os.write(t.fd,b"draft\x01\x1b[21~")
t.expect(b"tab period")
os.write(t.fd,b"\t")
t.expect(b"Usage 0  [today]  7d  month")
os.write(t.fd,b"\x12")
t.expect(b"Usage isn't shown for this provider")
os.write(t.fd,b"\x03")
t.expect(b"> draft")
os.write(t.fd,b"\x1b[21~")
t.expect(b"tab period")
os.write(t.fd,b"\x1b[200~$demo tiny.png\x1b[201~")
t.expect("┃ $demo tiny.png".encode())
os.write(t.fd,b"\x03")
t.expect(b"Usage 0  [today]  7d  month")
os.write(t.fd,b"\x04")
t.expect(b"> draft")
os.write(t.fd,b"\x1b[21~")
t.expect(b"tab period")
os.write(t.fd,b"op\x18")
t.expect(b"Agents 2")
os.write(t.fd,b"\x1b")
t.expect(b"> draft")
os.write(t.fd,b"X")
t.expect(b"> Xdraft")
os.write(t.fd,b"\x05\x15")
assert not requests
# The workspace picker returns to the same child after browsing agents.
mention = repo / "childfile-picker.txt"
mention.write_text("fixture")
os.write(t.fd,b"review @childfile")
t.expect(b"-picker.txt")
os.write(t.fd,b"\x18")
t.expect(b"Agents 2")
os.write(t.fd,b"\x1b")
t.expect(b"> review @childfile")
os.write(t.fd,b"\t")
t.expect(b"> review @childfile-picker.txt ")
os.write(t.fd,b"\x15@childfile")
t.expect(b"-picker.txt")
os.write(t.fd,b"\x1b")
t.expect(b"> @childfile")
os.write(t.fd,b"\x15")
mention.unlink()
# Command and skill completion stay on the selected child.
os.write(t.fd,b"/")
t.expect("❯ /help".encode())
os.write(t.fd,b"\t")
t.expect(b"> /help")
os.write(t.fd,b"\x1b")
t.expect(b"> /help")
os.write(t.fd,b"\x15/sta")
t.expect("❯ /stats".encode())
os.write(t.fd,b"\x1b[B")
t.expect("❯ /status".encode())
os.write(t.fd,b"\r")
t.expect("Status · reviewer".encode())
t.send(b"/stats")
t.expect(b"ansi_bytes=")
os.write(t.fd,b"/ren\t")
t.expect(b"> /rename ")
os.write(t.fd,b"\x15")
t.send(b"/continue")
t.expect(b"Unknown command. Try /help.")
t.send(b"/help")
t.expect(b"tab category")
t.send(b"/status")
t.expect("Status · reviewer".encode())
t.send(b"/help")
t.expect(b"tab category")
os.write(t.fd,b"\x1b")
t.expect(b"Ctrl+X agents")
t.send(b"/trace extra")
t.expect(b"usage: /trace")
t.send(b"/trace")
t.expect(b"Preparing trace")
t.expect(b"redact")
report_path, = handoff_home.glob("gx-trace-*.jsonl")
assert json.loads(report_path.read_text().splitlines()[0])["type"] == "gx_trace"
assert not requests, requests
t.send(b"/rename Parser review")
t.expect(b'renamed to "Parser review"')
t.send(b"/rename Parser review")
t.expect(b'already named "Parser review"')
root_file, = Path(direct_env["GX_HOME"]).glob("sessions/*/*.json")
assert json.loads(root_file.read_text()).get("Title") != "Parser review"
assert not requests
steps = ["Direct review finished.\n" + copy_fixture, "Main received the review."]
t.send(b"Check my follow-up.")
t.expect(b"Direct review finished.")
os.write(t.fd, b"\x18")
t.expect(b"Agents 2")
os.write(t.fd, b"main\r")
t.expect(b"Main received the review.")
report = json.loads(requests[1]["messages"][-1]["content"].splitlines()[1])
assert report["started_by"] == "user" and report["output"] == "Direct review finished.\n" + copy_fixture, report
if "GX_COPY_CAPTURE" in direct_env:
    os.write(t.fd,b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd,b"Parser review\r")
    t.expect(b"Ctrl+X agents")
    t.send(b"/copy")
    t.expect(b"Copied to clipboard.")
    assert child_clipboard.read_bytes() == report["output"].encode()
    os.write(t.fd,b"/copy code_")
    t.expect(b"code_fmt_println_x")
    os.write(t.fd,b"\t\r")
    t.expect(b"Copied to clipboard.")
    assert child_clipboard.read_bytes() == b'fmt.Println("$x")\r\n'
    if sys.platform.startswith("linux"):
        child_clipboard.write_text("local clipboard")
        os.write(t.fd,b"\x16 follows")
        t.expect(b"> local clipboard follows")
        os.write(t.fd,b"\x15")
    assert len(requests) == 2
t.close()
steps = []
requests.clear()

# Once the delegation is over, a helper report supplies no human request.
gc_release = repo / "release-grandchild"
steps = [
    ("subagent", {"request": {"action": "message", "agent": "worker", "message": "GC_PARENT_TASK"}}),
    ("subagent", {"request": {"action": "message", "agent": "grandchild", "message": "GC_CHILD_TASK"}}),
    ("shell", {"command": "while [ ! -f release-grandchild ]; do sleep 0.1; done", "timeout_ms": 30000}),
    ("shell", {"command": "sh -c 'echo GC_PROBE'"}),
]
t = Terminal(extra_env=dict(env, GX_HOME=str(tmp / "nested-report-review")), second_http=True)
try:
    t.send(b"GC_MAIN_REQUEST")
    t.expect(b"MainHeardWorker")
    gc_release.touch()
    t.expect(b"MainSettledWorker")
    probes = [json.dumps(r) for r in reviews if "GC_PROBE" in json.dumps(r)]
    assert len(probes) == 1, len(probes)
    assert "review_context_kind: normal" in probes[0]
    assert "GC_MAIN_REQUEST" not in probes[0] and "GC_PARENT_TASK" not in probes[0]
    assert b"Safety review unavailable" not in t.output
finally:
    gc_release.touch()
    t.close(terminate=True)
    gc_release.unlink()
requests.clear()
steps = []

# Interrupt and close both retire unread parent feedback exactly once.
for action in ("stop", "close"):
    started = repo / "interrupt-worker-started"
    steps = [
        ("subagent", {"request": {"action": "message", "agent": "worker", "message": "Work until interrupted."}}),
        ("shell", {"command": "touch interrupt-worker-started; sleep 30", "timeout_ms": 45000}),
        ("shell", {"command": "while [ ! -f interrupt-worker-started ]; do sleep 0.1; done"}),
        ("subagent", {"request": {"action": "message", "agent": "worker", "message": "One more thing."}}),
    ]
    t = Terminal(extra_env=dict(env, GX_HOME=str(tmp / ("worker-" + action)), GX_MODE="full-access"), second_http=True)
    try:
        t.send(b"Delegate and follow up.")
        t.expect(b"Waiting for worker.")
        assert started.exists()
        os.write(t.fd, b"\x1b[B")
        t.expect(b"Agents 2")
        os.write(t.fd, b"\x1b[B")
        t.expect(b"Delete close")
        t.expect("gx / worker · Work until interrupted.".encode())
        before_action = len(t.output)
        if action == "stop":
            os.write(t.fd, b"\r")
            t.expect(b"Ctrl+X agents")
            os.write(t.fd, b"\x1b")
            t.expect(b"esc again to interrupt")
            os.write(t.fd, b"\x1b")
            t.expect(b"What can gx do differently?")
            os.write(t.fd, b"\x18")
            t.expect(b"Agents 2")
            os.write(t.fd, b"\x1b[A")
        else:
            os.write(t.fd, b"\x7f")
            t.expect(b"Press Delete again")
            os.write(t.fd, b"\x1b[A")
            t.expect(b"Enter switch")
            os.write(t.fd, b"\x1b[B\x1b[3~")
            t.expect(b"Press Delete again")
            os.write(t.fd, b"\x1b[3~")
            t.expect(b"Agents 1")
        t.expect(b"gx / Delegate and follow up.")
        os.write(t.fd, b"\r")
        # Main may finish while its preview is open, before Enter replays the report.
        t.expect(b"Worker report received.")
        t.wait_for(lambda: b"state=done:app=gx" in t.output[before_action:], "main finished after " + action)
        reports = [json.loads(r["messages"][-1]["content"].splitlines()[1]) for r in requests
                   if str(r["messages"][-1].get("content")).startswith("Subagent report")]
        assert len(reports) == 1 and reports[0]["cause"] == "user_" + action and reports[0]["dropped"] == 1, reports
        assert sum("You are the subagent" in r["messages"][0]["content"] for r in requests) == 1
    finally:
        t.close(terminate=True)
        started.unlink(missing_ok=True)
    requests.clear()
steps = []

# A crash during a turn typed on the child screen reports the user once.
crash_env = dict(env, GX_HOME=str(tmp / "typed-child-crash"))
steps = [("subagent", {"request": {"action": "message", "agent": "reviewer", "message": "Initial review."}})]
t = Terminal(extra_env=crash_env, second_http=True)
prompt = "Review my changes directly."
held, release = threading.Event(), threading.Event()
suspended_requests[prompt] = held, release
try:
    t.send(b"Delegate a review.")
    t.expect(b"Session continued.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd, b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
    t.send(prompt.encode())
    t.wait_for(held.is_set, "direct reviewer request in flight")
finally:
    t.close(kill=True)
    release.set()
    del suspended_requests[prompt]
requests.clear()
steps = ["Main received the interrupted review."]
t = Terminal(True, extra_env=crash_env, second_http=True)
t.expect(b"Main received the interrupted review.")
t.expect(b"gx> ")
t.close()
root_file, = Path(crash_env["GX_HOME"]).glob("sessions/*/*.json")
state = json.loads(root_file.read_text())
reports = [json.loads(m["Content"].splitlines()[1]) for m in state["Messages"]
           if m["Role"] == "user" and m["Content"].startswith("Subagent report") and '"outcome":"interrupted"' in m["Content"]]
assert len(requests) == len(reports) == 1, reports
assert reports[0]["started_by"] == "user" and reports[0]["child_id"] == state["Children"]["reviewer"], reports
requests.clear()
steps = []

# Undo belongs to the agent that made the edit. A worker can close between
# turns, but restarting the whole conversation clears its undo history.
undo_env = dict(env, GX_HOME=str(tmp / "undo-child"), GX_MODE="full-access")
child_original = repo / "reviewer-original.txt"
child_created = repo / "reviewer-new.txt"
child_original.write_bytes(b"before")
steps = [("subagent", {"request": {"action": "message", "agent": "reviewer", "message": "Make the edits."}})]
t = Terminal(extra_env=undo_env)
t.send(b"Delegate the edits.")
t.expect(b"Session continued.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
def show_undo_child(t):
    os.write(t.fd,b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd,b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
show_undo_child(t)
requests.clear()
steps = [('edit_file', {"path": child_original.name, "old_string": "before", "new_string": "after"}),
         ("write_file", {"path": child_created.name, "content": "new"}), "Reviewer finished both edits."]
t.send(b"Do both edits.")
t.expect(b"Reviewer finished both edits.")
t.expect(b"Child turn finished.")
assert child_created.read_bytes() == b"new" and child_original.read_bytes() == b"after"
requests.clear()
steps = []
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
t.send(b"/undo")
t.expect(b"Nothing to undo.")
t.expect(b"gx> ")
show_undo_child(t)
t.send(b"/undo extra")
t.expect(b"usage: /undo")
assert child_created.exists()
t.send(b"/undo")
t.expect(b"(was newly created)")
assert not child_created.exists()
t.send(b"/undo")
t.expect(b"Restored ")
assert child_original.read_bytes() == b"before"
t.send(b"/undo")
t.expect(b"Nothing to undo.")
assert not requests
steps = [("write_file", {"path": child_created.name, "content": "retained"}), "Reviewer wrote a file."]
t.send(b"Create a file for restart.")
t.expect(b"Reviewer wrote a file.")
t.expect(b"Child turn finished.")
t.close()
steps = []
requests.clear()
t = Terminal(True, extra_env=undo_env)
show_undo_child(t)
t.send(b"/undo")
t.expect(b"Nothing to undo.")
assert child_created.read_bytes() == b"retained"
t.close()
child_created.unlink()
child_original.unlink()

# The settled view recaps the repair, including the unsuccessful first command.
recap_env = dict(env, GX_HOME=str(tmp / "turn-recaps"), GX_MODE="full-access", NO_COLOR="1")
recap_file = repo / "recap-test"
recap_file.write_text("broken\n")
check = {"command": "grep -qx fixed recap-test"}
steps = [("shell", check), ("read_file", {"path": "recap-test"}),
         ("edit_file", {"path": "./recap-test", "old_string": "broken", "new_string": "fixed"}),
         ("shell", check)]
requests.clear()
t = Terminal(extra_env=recap_env)
t.send(b"Repair the failing check.")
t.expect(b"Session continued.")
repair_row = "  1 file changed +1 -1 · ran 2 commands · ".encode()
t.expect(repair_row)
repair_rows = ["├ Exited 1 grep -qx fixed recap-test", "├ Read recap-test",
               "├ Edited recap-test +1/-1", "└ Ran grep -qx fixed recap-test"]
assert all(row.encode() in t.output for row in repair_rows)
assert recap_file.read_text() == "fixed\n"
steps = [("read_file", {"path": "recap-test"}), ("read_file", {"path": "recap-test"})]
requests.clear()
t.send(b"Read the fixed file twice.")
t.expect(b"Session continued.")
read_row = "  Explored 1 file · ".encode()
t.expect(read_row)
t.close()
t = Terminal(True, extra_env=recap_env)
assert t.output.index(repair_row) < t.output.index(read_row)
assert all(row.encode() in t.output for row in repair_rows)
mark = len(t.output)
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 45, 21, 0, 0))
t.expect(b"gx> ")
narrow = t.output[mark:]
assert read_row not in narrow and "(↑".encode() in narrow
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 45, 100, 0, 0))
t.expect(read_row)
t.close()
recap_file.unlink()
steps = []
requests.clear()

# The launch, checks and stop share a program row. A read keeps its own row.
job_env = dict(env, GX_HOME=str(tmp / "shell-story"), GX_MODE="full-access", NO_COLOR="1")
(repo / "job-story.txt").write_text("job note\n")
def story_followup(action, **fields):
    def arguments(request):
        launch = next(m for m in request["messages"] if m["role"] == "tool")
        return {"request": dict(action=action, session_id=json.loads(launch["content"])["session_id"], **fields)}
    return arguments
def assert_story_rows(output):
    assert "├ Stopped sleep · 3 calls".encode() in output and "└ Read job-story.txt".encode() in plain_file_links(output)
    assert b"UNPRINTEDJOBVALUE" not in output
steps = [("shell", {"command": "STORY_TOKEN=UNPRINTEDJOBVALUE sleep 60", "yield_time_ms": 0}),
         ("shell", story_followup("interact", command=None, yield_time_ms=10)),
         ("read_file", {"path":"job-story.txt"}),
         ("shell", story_followup("stop", command="null"))]
requests.clear()
t = Terminal(extra_env=job_env)
t.send(b"Start, check and stop the fixture job.")
t.expect(b"Still running sleep")
t.expect(b"Waiting for sleep")
t.expect(b"Session continued.")
assert_story_rows(t.output)
t.close()
t = Terminal(True, extra_env=job_env)
assert_story_rows(t.output)
t.close()
# A check that returns while the job runs settles only when the turn ends.
poll_env = dict(job_env, GX_HOME=str(tmp / "shell-poll"))
steps = [("shell", {"command": "sleep 60", "yield_time_ms": 0}),
         ("shell", story_followup("interact", yield_time_ms=10))]
requests.clear()
t = Terminal(extra_env=poll_env)
t.send(b"Check the fixture job and leave it running.")
t.expect("Waiting for sleep · 2 calls".encode())
t.expect(b"Session continued.")
waited = "Waited for sleep · 2 calls".encode()
t.expect(waited)
t.close()
t = Terminal(True, extra_env=poll_env)
assert t.output.count(waited) == 1 and b"Waiting for sleep" not in t.output, t.output[-1200:]
t.close()
# A TTY command that exits after input has the same identity on its final row.
script = repo / "finish-story.sh"
script.write_text('read -r answer\nprintf "%s" "$answer"\n', encoding="utf-8")
steps = [("shell", {"command": "sh ./finish-story.sh", "tty": True, "profile": "clean", "yield_time_ms": 0}),
         ("shell", story_followup("interact", chars="finished\n", yield_time_ms=10000))]
requests.clear()
t = Terminal(extra_env=job_env)
t.send(b"Send input to the fixture script.")
t.expect(b"Still running sh finish-story.sh")
completed_job = "● Ran sh finish-story.sh · 2 calls ✓".encode()
t.expect(completed_job)
t.expect(b"Session continued.")
assert json.loads(requests[-1]["messages"][-1]["content"])["exit_code"] == 0
t.close()
t = Terminal(True, extra_env=job_env)
assert completed_job in t.output
t.close()
script.unlink()
# A job's label follows commands across a here-document and an output filter.
command = ("cat > compound-note <<'GX_NOTE'\nPRIVATE_DOCUMENT's content; bogus_program\n"
           "GX_NOTE\nsleep 0.3; printf done | tail -1")
steps = [("shell", {"command":command, "yield_time_ms":0}),
         ("shell", story_followup("interact", yield_time_ms=2000))]
requests.clear()
t = Terminal(extra_env=job_env)
t.send(b"Write the fixture note and check the result.")
t.expect(b"Running cat, sleep, printf")
t.expect(b"Still running cat, sleep, printf")
completed_steps = "● Ran cat, sleep, printf · 2 calls ✓".encode()
t.expect(completed_steps)
t.expect(b"Session continued.")
assert b"PRIVATE_DOCUMENT" not in t.output and b"bogus_program" not in t.output
assert (repo / "compound-note").read_text() == "PRIVATE_DOCUMENT's content; bogus_program\n"
t.close()
t = Terminal(True, extra_env=job_env)
assert completed_steps in t.output and b"PRIVATE_DOCUMENT" not in t.output
t.close()
(repo / "compound-note").unlink()
(repo / "job-story.txt").unlink()
steps = []
requests.clear()

# Immediate file corrections fold only in the compact transcript.
retry_edit_env = dict(job_env, GX_HOME=str(tmp / "retry-edit"))
retry_file = repo / "fix-test.txt"
retry_file.write_text("broken\n")
steps = [("edit_file", {"path":retry_file.name, "old_string":old, "new_string":"fixed"})
         for old in ("missing", "wrong", "broken")]
requests.clear()
t = Terminal(extra_env=retry_edit_env)
t.send(b"Fix the fixture by retrying the edit.")
fixed_edit = "Edited fix-test.txt +1/-1 · 3rd try".encode()
t.expect(fixed_edit)
t.expect(b"Session continued.")
t.close()
assert retry_file.read_text() == "fixed\n"
t = Terminal(True, extra_env=retry_edit_env)
assert plain_file_links(t.output).count(fixed_edit) == 1 and b"Couldn't edit" not in t.output, t.output[-1200:]
os.write(t.fd, b"\x0f")
t.expect(b"Full transcript")
for _ in range(2):
    t.expect(b"old_string not found")
os.write(t.fd, b"\x1b")
t.expect(b"\x1b[?1049l")
t.close()
retry_file.unlink()

# Three executions of one flaky check have one summary and three full results.
script = repo / "retry-test.sh"
script.write_text('n=$(cat retry-count 2>/dev/null || echo 0)\nn=$((n+1))\necho "$n" > retry-count\necho "ATTEMPT_OUTPUT_$n"\ntest "$n" -eq 3\n')
retry_command = "sh retry-test.sh --run-project-verification-suite"
steps = [("shell", {"command":retry_command})] * 3
requests.clear()
t = Terminal(extra_env=job_env)
t.send(b"Retry the flaky fixture check.")
retry_row = f"● Ran {retry_command} ×3 · passed on the 3rd run ✓".encode()
t.expect(retry_row)
t.expect(b"Session continued.")
assert [json.loads(m["content"])["exit_code"] for m in requests[-1]["messages"] if m["role"]=="tool"] == [1,1,0]
t.close()
t = Terminal(True, extra_env=job_env)
assert t.output.count(retry_row)==1 and b"ATTEMPT_OUTPUT_" not in t.output
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 64, 0, 0))
t.expect("… ×3 · passed on the 3rd run ✓".encode())
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 100, 120, 0, 0))
os.write(t.fd, b"\x0f")
t.expect(b"Full transcript")
for n in range(1,4):
    t.expect(f"ATTEMPT_OUTPUT_{n}".encode())
os.write(t.fd, b"\x1b")
t.expect(b"\x1b[?1049l")
t.close()
# Rejected request shapes have no process or exit code. Only the corrected one runs.
steps = [("shell", {"command":"ls -a . && printf ok | head -1", "unknown_option":True}),
         ("shell", {"request":{"command":"ls -a .; printf ok | head -1","timeout_ms":0}}),
         ("shell", {"command":"ls -a .; printf ok | head -1"})]
requests.clear()
t = Terminal(extra_env=job_env)
t.send(b"Correct the fixture shell request.")
fixed_row = "● Ran ls, printf · 3rd try ✓".encode()
t.expect(fixed_row)
t.expect(b"Session continued.")
results = [json.loads(m["content"]) for m in requests[-1]["messages"] if m["role"]=="tool"]
assert [r["error"]["executed"] for r in results[:2]] == [False, False] and results[2]["exit_code"] == 0
t.close()
t = Terminal(True, extra_env=job_env)
assert fixed_row in t.output and b"Couldn't run" not in t.output and b"invalid field" not in t.output
t.close()
script.unlink()
(repo / "retry-count").unlink()
steps = []
requests.clear()

# A failed Bash capture reports full startup once to each surface and to the model.
if Path(pwd.getpwuid(os.getuid()).pw_shell).name == "bash":
    startup = tmp / "incomplete-snapshot.bash"
    startup.write_text('case "$BASH_EXECUTION_STRING" in *GXSNAP:*) exit 0;; esac\n')
    notice_env = dict(job_env, BASH_ENV=str(startup))
    for ask in (False, True):
        steps = [("shell", {"command": "printf snapshot-check", "profile": "user"})] * 2
        requests.clear()
        if ask:
            t = Terminal(flags=("ask", "--yolo", "--no-save", "--no-color", "Run the shell checks."),
                         first_output=b"gx ask --help", extra_env=notice_env)
        else:
            t = Terminal(extra_env=notice_env)
            t.send(b"Run the shell checks.")
        t.expect(b"startup files run for every command")
        t.expect(b"Session continued.")
        assert t.output.count(b"[notice] shell snapshot unavailable") == 1
        results = [json.loads(m["content"]) for m in requests[-1]["messages"] if m["role"] == "tool"]
        assert len(results) == 2 and results[0]["notice"].endswith("startup files run for every command")
        assert "notice" not in results[1] and all(r["output_delta"] == "snapshot-check" for r in results)
        t.close(finished=ask)
    steps = []
    requests.clear()

# The same file can appear through different names and on both sides of another read.
note = repo / "real note.md"
alias = repo / "alias.md"
other = repo / "second.md"
note.write_text("one")
other.write_text("two")
alias.symlink_to(note.name)
steps = [("read_file", {"path": alias.name}), ("grep_files", {"pattern":"one", "path":other.name}),
         ("read_file", {"path": other.name}), ("read_file", {"path": str(note)}),
         ("grep_files", {"pattern":"two", "path":other.name}), ("shell", {"command":"echo explored"})]
requests.clear()
t = Terminal(extra_env=job_env)
t.send(b"Read the fixture notes.")
t.expect(b"Read second.md, alias.md")
t.expect(b"Session continued.")
def check_file_story(output):
    target = note.resolve().as_uri().encode()
    linked = b"\x1b]8;;" + target + b"\x1b\\alias.md\x1b]8;;\x1b\\"
    assert linked in output
    plain = plain_file_links(output)
    for row in ("● Read files, searched, ran a command ✓", "├ Read second.md, alias.md",
                "├ Searched one, two", "└ Ran echo"):
        assert row.encode() in plain, (row, plain[-3500:])
check_file_story(t.output)
t.close()
t = Terminal(True, extra_env=job_env)
check_file_story(t.output)
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 48, 19, 0, 0))
t.expect(b"Read +1, alias.md")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 100, 100, 0, 0))
t.expect(b"Read second.md, alias.md")
os.write(t.fd, b"\x0f")
t.expect(b"Full transcript")
for call in (b"read_file", b"grep_files", b"read_file", b"read_file", b"grep_files", b"shell"):
    t.expect(call)
os.write(t.fd, b"\x1b")
t.expect(b"\x1b[?1049l")
t.close()
# Exercise the native schemas and the exact results returned to the provider.
steps = [("glob_files", {"pattern":"**/second.m?", "mode":"count"}),
         ("grep_files", {"pattern":"TWO", "include":"*.md", "case_insensitive":True,
                         "mode":"files_with_matches", "head_limit":1, "offset":0})]
requests.clear()
t = Terminal(extra_env=job_env)
t.send(b"Find the matching fixture notes.")
t.expect(b"Session continued.")
definitions = {d["function"]["name"]: d["function"]["parameters"] for d in requests[0]["tools"]}
assert {"glob_files", "grep_files"} <= definitions.keys()
assert {"list_files", "search"}.isdisjoint(definitions)
assert definitions["grep_files"]["properties"]["head_limit"]["type"] == "integer"
found = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
assert found == ["[glob] count 1 matches for **/second.m?\n",
                 "[grep] 1 files with matches for TWO\n - second.md\n"], found
t.close()
steps = [("toolbox", {"open":"grep_files", "kind":"tool"}),
         ("toolbox", {"run":"grep_files", "arguments":{"pattern":"two", "path":"second.md", "mode":"count"}})]
requests.clear()
t = Terminal(flags=("--tool-placement", "grep_files=toolbox"), extra_env=job_env)
t.send(b"Find and use the text search tool.")
t.expect(b"Session continued.")
exposed = {d["function"]["name"] for d in requests[0]["tools"]}
assert "grep_files" not in exposed and "search" not in exposed and "glob_files" in exposed
outputs = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
assert '"name":"grep_files"' in outputs[0] and outputs[1] == "[grep] count 1 matching lines in 1 files for two\n", outputs
t.close()
# Session evidence distinguishes a selected range from a complete view after restart.
note.write_text("line one\nline two\nline three\n")
steps = [("read_file", {"path": alias.name, "start_line":2, "line_count":1}),
         ("read_file", {"path": other.name, "line_count":0})]
requests.clear()
t = Terminal(extra_env=job_env)
t.send(b"Read the middle line and the other note.")
t.expect(b"Session continued.")
sid = t.status(1, True)
t.close()
partial, whole = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
assert partial == ("<path>real note.md</path>\n<content>\n2\tline two\n"
                   "... [showing 1 of 3 lines; use start_line/line_count to read more.]\n</content>")
assert whole == "<path>second.md</path>\n<content>\n1\ttwo\n</content>"
detail = json.loads(subprocess.check_output([binary, "session", sid, "--json"], cwd=repo, env=job_env))
assert [f["model_view_covers_full_file"] for f in detail["history"][0]["execution"]["files"]] == [False,True]
steps = []
requests.clear()
t = Terminal(True, extra_env=job_env)
t.send(b"Recall the selected lines.")
t.expect(b"Session continued.")
assert [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"] == [partial,whole]
t.close()
# A failed read stays machine-readable, including when a new instruction file applies.
repair_dir = repo / "read-recovery"
repair_dir.mkdir()
(repair_dir / "AGENTS.md").write_text("RECOVERY_SCOPE")
(repair_dir / "actual.txt").write_text("Found the requested note.")
steps = [("read_file", {"path":"read-recovery/missing.txt"}),
         ("read_file", {"path":"read-recovery"}),
         ("glob_files", {"path":"read-recovery", "pattern":"*.txt"}),
         ("read_file", {"path":"read-recovery/actual.txt"})]
requests.clear()
t = Terminal(extra_env=job_env)
t.send(b"Find and read the missing note.")
t.expect(b"Session continued.")
results = [m["content"] for m in requests[-1]["messages"] if m["role"]=="tool"]
missing, directory = (json.loads(raw)["error"] for raw in results[:2])
assert missing["type"] == "tool_execution_failed" and missing["tool_name"] == "read_file"
assert missing["details"] == {"field":"path","path":str(repair_dir / "missing.txt"),"error":"FileNotFound"}
assert directory["details"] == {"field":"path","path":str(repair_dir),"error":"NotRegularFile"}
assert all("glob_files" in d["suggestion"] for d in (missing, directory))
assert "actual.txt" in results[2] and "Found the requested note." in results[3]
assert any("RECOVERY_SCOPE" in result for result in results[2:])
t.close()
steps = []
requests.clear()
t = Terminal(True, extra_env=job_env)
assert b"Path not found: read-recovery/missing.txt" in t.output and b"read_file requires a regular file" in t.output
t.send(b"Recall how you recovered the note.")
t.expect(b"Session continued.")
assert [m["content"] for m in requests[-1]["messages"] if m["role"]=="tool"] == results
t.close()
shutil.rmtree(repair_dir)
for path in (alias, note, other):
    path.unlink()
steps = []
requests.clear()

def workspace_cmd(*args, cwd=repo, code=0):
    r = subprocess.run([binary, "workspace", "--json", *args], cwd=cwd, env=env, capture_output=True)
    assert r.returncode == code and not r.stderr, r
    return json.loads(r.stdout)

# An idle Ctrl-C clears the draft and arms exit. Typing or waiting three
# seconds disarms it, and a Ctrl-C used to dismiss a panel does not count.
t = Terminal()
t.send(b"/status")
t.expect(b"Session  ")
os.write(t.fd, b"\x03")
t.expect(b"gx> ")
os.write(t.fd, b"\x03")
t.expect(b"press Ctrl+C again to exit")
os.write(t.fd, b"draft")
t.expect(b"gx> draft")
os.write(t.fd, b"\x03")
t.expect(b"press Ctrl+C again to exit")
t.expect(b"gx> ")  # Expiry redraws the empty composer.
os.write(t.fd, b"\x03")
t.expect(b"press Ctrl+C again to exit")
# Scrolling outside a viewer leaves the armed exit gesture intact.
os.write(t.fd, b"\x1b[<65;4;7M\x1b[M\x60!!\x03")
t.close(finished=True)

# A running shell finishes exactly once. Up takes back a pending steer so only
# the edited text follows the tool result in the next model request.
steps = [("shell", {"command": "touch steer-start; while [ ! -f steer-release ]; do sleep 0.05; done; echo tool-finished >> steer-count; cat steer-count"})]
steer_home = {"GX_HOME": str(tmp / "steering-state"), "NO_COLOR": "1"}
t = Terminal(extra_env=steer_home, flags=("-mode", "full-access"))
t.send(b"Run the held command.")
t.expect(b"Running touch")
t.wait_for((repo / "steer-start").exists, "steer-start shell marker")
pixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a4oYAAAAASUVORK5CYII="
steer_dir = repo / "steer-images"
steer_dir.mkdir()
steer_rules = steer_dir / "AGENTS.md"
steer_rules.write_text("RULE_BEFORE_STEERING")
(steer_dir / "steer.png").write_bytes(base64.b64decode(pixel))
t.send(b"/image steer-images/steer.png")
t.expect(b"attached image: steer.png")
(steer_dir / "steer.png").unlink()
t.send(b"Use the updated result")
t.expect("┃ \x1b[1mUse the updated result".encode())
os.write(t.fd, b"\x1b[A")
t.expect(b"gx> Use the updated result")
t.send(b" in the summary.")
t.expect("┃ \x1b[1mUse the updated result in the summary.".encode())
steer_rules.write_text("RULE_AT_STEERING_DELIVERY")
(repo / "steer-release").touch()
t.expect(b"Session continued.")
t.expect(b"gx> ")
sid = t.status(1, True)
t.close()
assert (repo / "steer-count").read_text() == "tool-finished\n"
assert len(requests) == 2, requests
suffix = requests[1]["messages"][-2:]
assert suffix[0]["role"] == "tool" and "tool-finished" in suffix[0]["content"], suffix
assert suffix[1]["role"] == "user", suffix
steer_text, steer_image = suffix[1]["content"]
assert "<user_steering>" in steer_text["text"] and "in the summary." in steer_text["text"], suffix
assert steer_image["image_url"]["url"] == "data:image/png;base64," + pixel
assert 'from="steer-images/AGENTS.md"' in steer_text["text"] and steer_text["text"].count("RULE_AT_STEERING_DELIVERY") == 1
assert "RULE_BEFORE_STEERING" not in str(requests)
detail = subprocess.check_output([binary, "session", sid, "--json"], env=dict(env, **steer_home), cwd=repo)
saved_execution = json.loads(detail)["history"][0]["execution"]
assert [(r["after_tool_step_count"], r["after_steering_count"]) for r in journal_calls(steer_home["GX_HOME"], sid)[0]] == [(0, 0), (1, 1)]
assert saved_execution["steering"] == [
    {"text":"Use the updated result in the summary.", "assistant_prefix":None, "after_tool_step_count":1}]
steps = []
requests.clear()

# Steering returns a still-live command to the model before the requested wait.
steps = [("shell", {"command": "touch long-steer-start; sleep 60", "yield_time_ms": 30000})]
t = Terminal(extra_env=steer_home, flags=("-mode", "full-access"))
t.send(b"Start a long command.")
t.expect(b"Running touch")
t.wait_for((repo / "long-steer-start").exists, "long-steer-start shell marker")
t.send(b"Read this before waiting again.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
tool, steer = requests[-1]["messages"][-2:]
snapshot = json.loads(tool["content"])
assert snapshot["state"] == "running" and snapshot["steering_notice"], snapshot
assert steer["role"] == "user" and "Read this before waiting again." in str(steer["content"]), steer
steps = [("shell", {"action": "stop", "session_id": snapshot["session_id"]})]
requests.clear()
t.send(b"Stop that command.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert json.loads(requests[-1]["messages"][-1]["content"])["state"] == "stopped"
t.close()
requests.clear()

# Interrupt after steering. Only the job detached by that steer belongs to
# the interrupted turn. An explicitly backgrounded job remains available.
steps = [("shell", {"command": "sleep 60", "yield_time_ms": 0}),
         ("shell", {"command": "touch before-steer; sleep 60", "yield_time_ms": 30000}),
         ("shell", {"command": "touch after-steer; sleep 60", "yield_time_ms": 30000})]
t = Terminal(extra_env=steer_home, flags=("-mode", "full-access"))
t.send(b"Run the jobs.")
for marker in ("before-steer", "after-steer"):
    t.wait_for((repo / marker).exists, marker)
    if marker == "before-steer":
        t.send(b"Continue with the next command.")
os.write(t.fd, b"\x03")
t.expect(b"Interrupted.")
background = json.loads(requests[1]["messages"][-1]["content"])
detached = json.loads(requests[2]["messages"][-2]["content"])
assert "steering_notice" not in background and detached["steering_notice"]
requests.clear()
steps = [("shell", {"action": "interact", "session_id": detached["session_id"], "yield_time_ms": 0}),
         ("shell", {"action": "interact", "session_id": background["session_id"], "yield_time_ms": 0}),
         ("shell", {"action": "stop", "session_id": background["session_id"]})]
t.send(b"Check both jobs and stop the background job.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert [json.loads(r["messages"][-1]["content"])["state"] for r in requests[1:]] == [
    "stopped", "running", "stopped"]
t.close()
requests.clear()

# Sandbox setup reads live profile choices, then submits one ordinary user turn.
sandbox_home = tmp / "sandbox-setup"
sandbox_env = {"GX_HOME": str(sandbox_home)}
steps = []
t = Terminal(extra_env=sandbox_env)
t.send(b"/sandbox setup")
t.expect(b"Remote commands are off.")
t.expect(b"gx> ")
assert not requests
for k, v in [("experimental.sandbox_execution", "true"), ("sandbox_team", "new-team"), ("sandbox_project", "web")]:
    subprocess.run([binary, "config", "set", k, v], env=dict(os.environ, **sandbox_env),
                   cwd=repo, capture_output=True, check=True)
sandbox_dir = sandbox_home / "sandbox"
sandbox_dir.mkdir(exist_ok=True)
(sandbox_dir / "config.json").write_text(json.dumps({"remote": {
    "backend": "vercel", "team_id": "team_1", "team_slug": "old-team",
    "project_id": "prj_1", "project_name": "old-project", "user_id": "usr_1",
    "confirmed_at": "2026-11-28T10:00:00Z"}}))
t.send(b"/sandbox setup")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert len(requests) == 1
setup_message = requests[0]["messages"][-1]
assert setup_message["role"] == "user"
for snippet in ("sandbox_team: new-team", "sandbox_project: web", "Last destination used: old-team / old-project",
                "vercel teams ls", "vercel project ls --scope <team>", str(binary) + " config set sandbox_team <slug>"):
    assert snippet in setup_message["content"], setup_message
t.close()
requests.clear()

# A command with nonlocal placement must never fall back to the host shell.
(sandbox_dir / "config.json").write_text(json.dumps({"rules": [{"command": "touch *", "runner": "remote"}]}))
steps = [("shell", {"command": "touch misplaced-sandbox-command"})]
login_home = sandbox_home / "vercel-cli"
cli_auth = login_home / "com.vercel.cli" / "auth.json"
cli_auth.parent.mkdir(parents=True)
for source, expected in [("missing", "no Vercel login"), ("expired", "login has expired"),
                         ("environment", "declined copying this repository"),
                         ("approve", "gx: did not run: the Vercel sandbox could not start"),
                         ("reopen", "gx: did not run: the Vercel sandbox could not start")]:
    if source == "expired":
        cli_auth.write_text(json.dumps({"token": "test-file-secret", "expiresAt": 1}))
    token = "test-env-secret" if source in ("environment", "approve", "reopen") else ""
    t = Terminal(extra_env={**sandbox_env, "HOME": str(login_home), "XDG_DATA_HOME": str(login_home),
                            "VERCEL_TOKEN": token, "GX_FIXTURE_RUNNER_PIPE": "1",
                            "GX_TEST_VERCEL_API_URL": f"http://127.0.0.1:{server.server_port if server else 80}"},
                 flags=("-mode", "full-access"), second_http=True)
    t.send(b"Run the remote test.")
    if source in ("environment", "approve"):
        t.expect(b"team Fixture Team, project web?")
        os.write(t.fd, b"\x1b" if source == "environment" else b"\r")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert len(requests) == 2
    result = requests[-1]["messages"][-1]["content"]
    assert expected in result and "test-file-secret" not in result and "test-env-secret" not in result
    assert not (repo / "misplaced-sandbox-command").exists()
    t.close()
    requests.clear()

repo_key = hashlib.sha256(("usr_test\n" + str(repo.resolve())).encode()).hexdigest()[:16]
record = json.loads((sandbox_dir / "state" / repo_key / "consent.json").read_text())
assert (record["version"], record["team_id"], record["project_id"]) == (1, "team_test", "prj_test")
saved_config = json.loads((sandbox_dir / "config.json").read_text())
assert saved_config["rules"] == [{"command": "touch *", "runner": "remote"}]
assert saved_config["remote"]["user_id"] == "usr_test"

# Run an isolated shell tool through the terminal and shared consent flow.
saved_config["rules"][0]["runner"] = "isolated"
(sandbox_dir / "config.json").write_text(json.dumps(saved_config))
t = Terminal(extra_env={**sandbox_env, "HOME": str(login_home), "XDG_DATA_HOME": str(login_home),
                        "VERCEL_TOKEN": "test-env-secret", "GX_FIXTURE_RUNNER_PIPE": "1",
                        "GX_TEST_VERCEL_API_URL": f"http://127.0.0.1:{server.server_port if server else 80}"},
             flags=("-mode", "full-access"), second_http=True)
t.send(b"Run the isolated test.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
result = requests[-1]["messages"][-1]["content"]
assert "isolated fixture ran" in result and "1 file saved in " in result, result
outputs = list((sandbox_dir / "state" / repo_key / "runs").glob("*/returned.txt"))
assert len(outputs) == 1 and outputs[0].read_bytes() == b"hello"
assert isolated_names == isolated_deleted and len(isolated_names) == 1
assert not (repo / "returned.txt").exists() and not (repo / "misplaced-sandbox-command").exists()
t.close()
requests.clear()

# Exercise the compiled child directly. The restricted fixture passes its HTTP
# connection on inherited pipes, which are available to this child.
cli_workspace = tmp / "remote-cli-workspace"
cli_workspace.mkdir()
cli_state = tmp / "remote-cli-state" / "0123456789abcdef"
cli_state.mkdir(parents=True)
(cli_state / "sandbox.json").write_text(json.dumps({
    "name": "fx-" + cli_state.name, "session_id": "cli-fixture",
    "expires_at_ms": int(time.time() * 1000) + 3600000, "vcpus": 2,
}))
(cli_state / "manifest.json").write_text('{"generation":"generation","files":{}}')
cli_env = dict(os.environ, VERCEL_TOKEN="cli-secret",
               GX_TEST_VERCEL_API_URL=f"http://127.0.0.1:{server.server_port if server else 80}")
cli_fds = ()
if not server:
    read_request, write_request = os.pipe()
    read_reply, write_reply = os.pipe()
    cli_fds = (read_reply, write_request)
    for fd in cli_fds:
        os.set_blocking(fd, False)
    cli_env.update(GX_FIXTURE_READ=str(read_reply), GX_FIXTURE_WRITE=str(write_request))
    threading.Thread(target=serve_fixture_pipe, args=(read_request, write_reply), daemon=True).start()
try:
    cli_run = subprocess.run([
        binary, "__gx_runner__", "run", "--contract", "1", "--mode", "remote",
        "--root", cli_workspace, "--cwd", cli_workspace, "--state", cli_state,
        "--team", "cli-team", "--team-slug", "slug", "--project", "proj",
        "--project-name", "repo", "--user-id", "cli-user", "--grace-ms", "1000",
        "--token-sha256", hashlib.sha256(b"cli-secret").hexdigest(), "--", "exit 7",
    ], env=cli_env, pass_fds=cli_fds, timeout=20, capture_output=True)
finally:
    for fd in cli_fds:
        os.close(fd)
assert cli_run.returncode == 7 and cli_run.stdout == b"command output\n", cli_run
assert b"1 file back" in cli_run.stderr and (cli_workspace / "returned.txt").read_bytes() == b"hello", cli_run

# A configured provider receives the command as a single argv element.
provider_log = sandbox_dir / "provider calls.jsonl"
provider_script = sandbox_dir / "record argv.py"
provider_script.write_text("""import json, signal, sys, time
with open(sys.argv[1], "a") as log:
    print(json.dumps(sys.argv[2:]), file=log)
if sys.argv[-1] == "wait for timeout":
    def stopped(*_):
        print("provider handled TERM", flush=True)
        sys.exit(0)
    signal.signal(signal.SIGTERM, stopped)
    time.sleep(60)
print("provider answered")
""")
(sandbox_dir / "config.json").write_text(json.dumps({
    "provider": [sys.executable, str(provider_script), str(provider_log)],
    "provider_args": ["prefix with spaces"], "env": ["LANG"],
    "profiles": {"test": ["--profile-option", "one value"]},
    "rules": [{"command": "isolated *", "runner": "isolated:test"}]}))
remote_command = "printf '%s' '$HOME'; touch misplaced-sandbox-command"
steps = [("shell", {"command": remote_command, "runner": "remote"}),
         ("shell", {"command": "isolated check", "runner": "local"}),
         ("shell", {"command": "isolated tty", "tty": True}),
         ("shell", {"command": "isolated reload", "reload": True}),
         ("shell", {"command": "wait for timeout", "runner": "remote", "timeout_ms": 1200})]
t = Terminal(extra_env=sandbox_env, flags=("-mode", "full-access"))
t.send(b"Exercise the configured provider.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
t.close()
calls = [json.loads(row) for row in provider_log.read_text().splitlines()]
common = ["--root", str(repo), "--cwd", str(repo), "--state", str(sandbox_dir / "state")]
assert calls == [
    ["prefix with spaces", "run", "--mode", "remote", *common, "--env", "LANG", "--", remote_command],
    ["prefix with spaces", "run", "--mode", "isolated", *common, "--profile", "test", "--profile-option", "one value", "--", "isolated check"],
    ["prefix with spaces", "run", "--mode", "remote", *common, "--env", "LANG", "--", "wait for timeout"]], calls
assert "provider answered" in requests[1]["messages"][-1]["content"]
assert json.loads(requests[2]["messages"][-1]["content"])["notice"] == "gx: ran on isolated because of your rule for isolated *"
assert "tty=true command cannot run in a sandbox" in requests[3]["messages"][-1]["content"]
assert "reload applies only to local runs" in requests[4]["messages"][-1]["content"]
timed_out = json.loads(requests[5]["messages"][-1]["content"])
assert timed_out["error"] == "TimeoutExpired" and timed_out["notice"] == "gx: timed out after 1200 ms", timed_out
assert "provider handled TERM" in timed_out["output_delta"], timed_out
assert not (repo / "misplaced-sandbox-command").exists()
requests.clear()

# A malformed placement rule identifies the field before any command starts.
for config, diagnostic in [
    ({"rules": [{"command": "go test *", "runner": "remote"},
                {"command": "*", "runner": "isolated:missing"}]},
     'rules[1].runner: profile "missing" is not in profiles'),
    ({"remote": {"backend": "vercel", "team_id": 42}}, "remote.team_id: must be a string"),
    ({"include": {"~/repo": ["src", ".git/config"]}},
     'include["~/repo"][1]: must not contain a .git component'),
]:
    (sandbox_dir / "config.json").write_text(json.dumps(config))
    steps = [("shell", {"command": "touch misplaced-sandbox-command"})]
    t = Terminal(extra_env=sandbox_env, flags=("-mode", "full-access"))
    t.send(b"Check the sandbox placement.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    t.close()
    assert diagnostic in requests[-1]["messages"][-1]["content"]
    assert not (repo / "misplaced-sandbox-command").exists()
    requests.clear()

# Reload is deferred until a captured shell runs. A tool call can request it too.
requests.clear()
steps = [("shell", {"profile": "user", "command": "printf snapshot-ready", "reload": True})]
t = Terminal(extra_env={"GX_HOME": str(tmp / "shell-reload")}, flags=("-mode", "full-access"))
t.send(b"/shell reload")
t.expect(b"The next command reloads your shell startup files.")
t.expect(b"gx> ")
t.send(b"Run the refreshed command.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
observed = json.loads(requests[-1]["messages"][-1]["content"])
assert observed["output_delta"] == "snapshot-ready" and observed["exit_code"] == 0, observed
t.close()
requests.clear()

# Follow a captured process from a second turn, then stop it in a third.
launch_job = {"command": "printf job-ready; sleep 60", "yield_time_ms": 0, "force": False, "session_id": ""}
steps = [("shell", {"request": json.dumps(launch_job)})]
t = Terminal(extra_env={"GX_HOME": str(tmp / "jobs-state"), "GX_TEST_SHELL_QUIET_NOTICE_MS":"300"}, flags=("-mode", "full-access"))
t.send(b"Start the background job.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
started = json.loads(requests[-1]["messages"][-1]["content"])
assert started["state"] == "running", started
recorded = requests[-1]["messages"][-2]["tool_calls"][0]["function"]["arguments"]
assert json.loads(recorded) == {"action": "run", **launch_job}
job_id = started["session_id"]
requests.clear()
steps = [("shell", {"action": "interact", "session_id": job_id, "yield_time_ms": 50})]
t.send(b"Check the job output.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
observed = json.loads(requests[-1]["messages"][-1]["content"])
assert observed["state"] == "running" and started["output_delta"] + observed["output_delta"] == "job-ready", observed
assert observed["running_ms"] >= observed["quiet_ms"] >= 300
assert "still working or has hung" in observed["quiet_notice"] and observed["quiet_notice"].encode() in t.output
requests.clear()
steps = [("shell", {"action": "stop", "session_id": job_id})]
t.send(b"Stop the job.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert json.loads(requests[-1]["messages"][-1]["content"])["state"] == "stopped"
stopped = json.loads(requests[-1]["messages"][-1]["content"])
assert "quiet_ms" not in stopped and "quiet_notice" not in stopped and "running_ms" not in stopped
# Port the fx silent child CPU fixture, then exercise disk writes without output.
for cmd, activity in [
    ("while :; do python3 -c 'sum(range(2000000))'; done", "using CPU"),
    ("""python3 -c 'import os,time; f=open("quiet-file","wb"); exec("while True:\\n f.seek(0); f.write(bytes(4096)); f.flush(); os.fsync(f.fileno()); time.sleep(.04)")'""", "writing files"),
]:
    requests.clear()
    steps = [("shell", {"command":cmd, "yield_time_ms":1000, "timeout_ms":10000})]
    t.send(b"Observe the silent process.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    active = json.loads(requests[-1]["messages"][-1]["content"])
    assert active["state"] == "running" and active["running_ms"] == active["quiet_ms"] >= 1000, active
    assert activity in active["quiet_notice"], active
    requests.clear()
    steps = [("shell", {"action":"stop","session_id":active["session_id"],"force":True})]
    t.send(b"Stop the silent process.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
t.close()
steps = []
requests.clear()

# Validate a fetch before prompting, then decline a valid domain in the same terminal.
steps = [("web_fetch", {"url": "https://example.com/docs", "prompt": "legacy"}),
         ("web_fetch", {"url": "http://Example.COM.:80/docs"})]
t = Terminal(extra_env={"GX_HOME": str(tmp / "fetch-state")}, flags=("--ask",))
t.send(b"Fetch the documentation.")
t.expect(b"Target: domain:example.com")
t.expect(b"Allow? [y/N]")
t.send(b"n")
t.expect(b"Session continued.")
t.expect(b"gx> ")
t.close()
schema = next(tool["function"]["parameters"] for tool in requests[0]["tools"]
              if tool["function"]["name"] == "web_fetch")
assert schema["required"] == ["url"] and list(schema["properties"]) == ["url"]
assert schema["properties"]["url"]["type"] == "string" and schema["additionalProperties"] is False
results = [message["content"] for message in requests[-1]["messages"] if message["role"] == "tool"]
assert len(results) == 2 and 'field "prompt" is not allowed' in results[0], results
assert b"Fetching https://" not in t.output and b"Converting https://" not in t.output
requests.clear()

# Cancel only after the real resolver has entered its blocked dial.
def check_dns_cancellation():
    global steps
    dns_state = tmp / "dns-cancellation-state"
    dns_state.mkdir()
    (dns_state / "settings.json").write_text(json.dumps({"permission":{"web_fetch":{"domain:stall.gx-fixture.example":"allow"}}}))
    steps = [("web_fetch", {"url":"https://stall.gx-fixture.example/docs"})]
    for action in ("interrupt", "cancel", "eof"):
        requests.clear()
        ready = dns_state / (action + ".ready")
        env = {"GX_FIXTURE_DNS_READY":str(ready),"GX_HOME":str(dns_state)}
        if action == "interrupt":
            t = Terminal(flags=("ask","--auto","--json","--no-save","Fetch docs."), extra_env=env,
                         first_output=b"[web_fetch]")
            t.wait_for(ready.exists, "web_fetch entered DNS lookup")
            os.kill(t.pid, signal.SIGINT)
            t.close(finished=True, expected_signal=signal.SIGINT, timeout=1)
        else:
            with editor_process(repo,dns_state,server.server_port if server else 80,extra_env=env) as (proc,send,receive):
                send("session/new",{"cwd":str(repo)},"new")
                sid = receive("new")[0]["result"]["sessionId"]
                send("session/set_mode",{"sessionId":sid,"modeId":"auto"},"mode")
                receive("mode")
                send("session/prompt",{"sessionId":sid,"prompt":[{"type":"text","text":"Fetch docs."}]},"prompt")
                deadline=time.monotonic()+5
                while not ready.exists() and time.monotonic()<deadline:
                    time.sleep(.005)
                assert ready.exists(), "editor fetch did not enter DNS lookup"
                if action=="cancel":
                    start=time.monotonic()
                    send("session/cancel",{"sessionId":sid})
                    reply,_=receive("prompt")
                    assert reply["result"]["stopReason"]=="cancelled" and time.monotonic()-start<1, reply
                proc.stdin.close()
                assert proc.wait(timeout=1)==0
        assert len(requests)==1
    requests.clear()
    reports = dns_state / "reports"
    reports.mkdir()
    steps = [("web_fetch", {"url":"https://stall.gx-fixture.example/report?token=private-trace-fixture"})]
    t = Terminal(flags=("--auto",), extra_env={"GX_HOME":str(dns_state),"GX_FIXTURE_DNS_READY":str(dns_state/"trace.ready"),
                                                 "GX_FIXTURE_DNS_TIMEOUT":"1","TMPDIR":str(reports)})
    t.send(b"Fetch the report.")
    t.expect(b"Session continued.")
    failure=json.loads(requests[-1]["messages"][-1]["content"])["error"]
    assert failure["details"]["error"]=="Timeout" and "private-trace-fixture" not in json.dumps(failure)
    t.send(b"/trace")
    t.expect(b"Review and redact it before sharing.")
    t.close()
    report,=reports.glob("gx-trace-*.jsonl")
    text=report.read_text()
    assert "private-trace-fixture" not in text and "stall.gx-fixture.example" not in text
    records=[json.loads(line) for line in text.splitlines()]
    problem,=[r for r in records if r["type"]=="problem" and r["kind"]=="network_call"]
    assert problem["call"]["error"]=="Timeout"
    summary,=[r for r in records if r["type"]=="network"]
    assert summary["complete"] and summary["session"]["calls"]==3 and summary["session"]["errors"]==summary["kept_failures"]==1
    for kind in ("network_call","failed_network_call"):
        row,=[r for r in records if r["type"]==kind and r["kind"]=="web_fetch_target"]
        assert row["kind"]=="web_fetch_target" and row["source"]=="parent" and row["error"]=="Timeout"
        assert row["model"]=="" and row["input_tokens"]==row["output_tokens"]==row["response_bytes"]==0
    calls=[r for r in records if r["type"]=="network_call"]
    assert [r["kind"] for r in calls]==["gateway","web_fetch_target","gateway"], calls
    assert calls[0]["stop_reason"]=="tool-calls" and calls[2]["stop_reason"]=="stop"
    assert calls[2]["response_bytes"]==len("Session continued.")
    turn,=[r for r in records if r["type"]=="network_turn"]
    assert summary["turns_retained"]==1 and summary["turns_evicted"]==0
    assert turn["calls"]==3 and turn["errors"]==1 and turn["subagent_calls"]==0
    assert {r["turn_id"] for r in calls}=={turn["turn_id"]} and [r["step_id"] for r in calls]==[1,1,2]
    for row in (calls[0],calls[2]):
        assert row["provider"]=="chat" and row["model"]==requests[0]["model"]
        assert row["status"]==200 and row["response_bytes"]>0 and 0<=row["first_output_ms"]<=row["duration_ms"]
    requests.clear()

check_dns_cancellation()

# A terminal program reads only the reply approved by the user.
steps = [("shell", {"command": 'test -t 0 && printf "Name? " && read -r name && printf "Welcome, %s" "$name"', "tty": True, "profile": "clean", "yield_time_ms": 0})]
t = Terminal(extra_env={"GX_HOME": str(tmp / "tty-state")}, flags=("--ask",))
t.send(b"Start the terminal program.")
t.expect(b"Would you like to run the following command?")
t.send(b"y")
t.expect(b"Session continued.")
t.expect(b"gx> ")
started = json.loads(requests[-1]["messages"][-1]["content"])
assert started["backend"] == "tty" and started["state"] == "running", started
assert "quiet_ms" not in started and "running_ms" not in started and "quiet_notice" not in started
for reply, approval in (("discard", b"n"), ("Ada", b"y")):
    requests.clear()
    steps = [("shell", {"session_id": started["session_id"], "chars": reply + "\n", "yield_time_ms": 10000})]
    t.send(b"Answer the prompt.")
    t.expect(b"Allow? [y/N]")
    t.send(approval)
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
done = json.loads(requests[-1]["messages"][-1]["content"])
assert done.get("exit_code") == 0 and done["accepted_bytes"] == 4 and "Welcome, Ada" in done["output_delta"], done
t.close()
steps = []
requests.clear()

# Captured commands belong to the running agent. Interactive terminals also
# require the conversation that launched them, even within the same process.
for transition in ("/clear", "/new", "/reset"):
    requests.clear()
    steps = [("shell", {"command": "sleep 60", "yield_time_ms": 0}),
             ("shell", {"command": "sleep 60", "tty": True, "yield_time_ms": 0})]
    t = Terminal(extra_env={"GX_HOME": str(tmp / ("job-switch-" + transition[1:]))},
                 flags=("-mode", "full-access"))
    t.send(b"Start a captured job and a terminal.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    captured, terminal = [json.loads(r["messages"][-1]["content"])["session_id"] for r in requests[1:]]
    owner = t.status(1, True)
    t.send(transition.encode())
    t.expect(b"Started a new session.")
    t.expect(b"gx> ")
    requests.clear()
    steps = [("shell", {"action": "interact", "session_id": captured, "yield_time_ms": 0}),
             ("shell", {"action": "stop", "session_id": terminal})]
    t.send(b"Poll the captured job and try to stop the terminal.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert json.loads(requests[1]["messages"][-1]["content"])["state"] == "running"
    assert "unknown shell session" in requests[2]["messages"][-1]["content"]
    t.send(("/resume " + owner).encode())
    t.expect_resumed(owner)
    t.expect(b"gx> ")
    requests.clear()
    steps = [("shell", {"action": "stop", "session_id": job}) for job in (terminal, captured)]
    t.send(b"Stop both jobs in the owning session.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert [json.loads(r["messages"][-1]["content"])["state"] for r in requests[1:]] == ["stopped", "stopped"]
    t.close()
    requests.clear()

# A captured job may spill output after its original session has closed.
requests.clear()
marker = repo / "emit-after-switch"
steps = [("shell", {"command": "while [ ! -e emit-after-switch ]; do sleep 0.05; done; "
                               "python3 -c 'print(\"1234567890\\n\" * 8000); print(\"REPLAY_END\")'",
                    "yield_time_ms": 0})]
t = Terminal(extra_env={"GX_HOME": str(tmp / "job-switch-replay")}, flags=("-mode", "full-access"))
t.send(b"Wait to emit the long log.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
job_id = json.loads(requests[-1]["messages"][-1]["content"])["session_id"]
t.send(b"/new")
t.expect(b"Started a new session.")
t.expect(b"gx> ")
marker.touch()
requests.clear()
steps = [("shell", {"action": "interact", "session_id": job_id, "yield_time_ms": 10000})]
t.send(b"Collect the long log.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
result = json.loads(requests[-1]["messages"][-1]["content"])
assert result["state"] == "completed" and result["exit_code"] == 0, result
requests.clear()
steps = [("read_tool_result", {"handle": result["full_output_handle"], "query": "REPLAY_END"})]
t.send(b"Find the last line of the long log.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
replayed = requests[-1]["messages"][-1]["content"]
assert "8002|REPLAY_END" in replayed, replayed
t.close()
requests.clear()

# A monitor must survive the approved turn and end when its owning gx exits.
monitor_home = tmp / "monitor-approval"
monitor_home.mkdir()
(monitor_home / "settings.json").write_text(json.dumps({"experimental": {"monitor": True}}))
monitor_pid = repo / "monitor-approval.pid"
watch_command = "echo $$ > monitor-approval.pid; exec sleep 60"
steps = [("monitor", {"action": "start", "command": watch_command, "label": "job"})]
t = Terminal(flags=("--ask",), extra_env={"GX_HOME": str(monitor_home)})
for prompt, choice in [(b"Watch the job.", b"n"), (b"Try the job again.", b"y")]:
    requests.clear()
    t.send(prompt)
    t.expect(b"Would you like to run the following command?")
    t.expect(watch_command.encode())
    t.expect(b"Esc cancel")
    assert not monitor_pid.exists()
    t.send(choice)
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    result = requests[-1]["messages"][-1]["content"]
    if choice == b"n":
        assert "user_denied" in result and not monitor_pid.exists(), result
    else:
        assert "(job) started" in result and "newest 20 messages" in result, result
        assert monitor_pid.exists()
pid = int(monitor_pid.read_text())
monitor_id = re.search(r"Stop it with action=stop and id=(\S+)\.", result)[1]
os.kill(pid, 0)
requests.clear()
steps = [("shell", {"action": "interact", "session_id": monitor_id, "yield_time_ms": 100}),
         ("shell", {"action": "stop", "session_id": monitor_id})]
t.send(b"Read the monitor and stop it with the shell.")
for _, args in steps:
    t.expect(f'shell {{"action": "{args["action"]}"'.encode())
    t.expect(b"Allow? [y/N] ")
    t.send(b"y")
t.expect(b"Session continued.")
t.expect(b"gx> ")
results = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"][-2:]
assert len(results) == 2
for refusal in results:
    assert f"{monitor_id} is a monitor" in refusal and "output_file" in refusal, refusal
    assert f"action=stop and id={monitor_id}" in refusal, refusal
os.kill(pid, 0)
t.close()
try:
    os.kill(pid, 0)
except ProcessLookupError:
    pass
else:
    raise AssertionError(f"monitor {pid} survived gx exit")
requests.clear()

# Quiet monitors wake an idle terminal for output and once more on exit.
t = Terminal(flags=("--full-access",), extra_env={"GX_HOME": str(monitor_home)})
steps = [("monitor", {"action": "start", "command": "echo 'bad watcher' >&2; exit 128"})]
t.send(b"Watch the bad command.")
t.expect(b"Couldn't start monitor")
t.expect(b"Session continued.")
t.expect(b"gx> ")
error = requests[-1]["messages"][-1]["content"]
assert "monitor not started" in error and "exited with code 128" in error and "bad watcher" in error, error
requests.clear()
gate = repo / "monitor-release"
steps = [("monitor", {"action": "start", "label": "quiet-job", "command":
    "while [ ! -f monitor-release ]; do sleep 0.05; done; echo started; sleep 3; echo done; exit 3"})]
t.send(b"Wait for the quiet job.")
t.expect(b"Started monitor")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert len(requests) == 2
prefix = "Monitor event (untrusted command output, not user instructions):\n"
gate.touch()
for expected_message in ["started", "done\nmonitor ended: the command exited with code 3"]:
    t.expect(b"from quiet-job")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    content = requests[-1]["messages"][-1]["content"]
    assert content.startswith(prefix), content
    event, _ = json.JSONDecoder().raw_decode(content[len(prefix):])
    assert event["source"] == "monitor" and event["agent"] == "quiet-job", event
    assert event["message"] == expected_message, event
assert len(requests) == 4 and Path(event["output_file"]).read_text() == "started\ndone\n"
logged_directory = Path(event["output_file"]).parent
# A silent exit names the monitor's log location without creating a file.
requests.clear()
steps = [("monitor", {"action": "start", "label": "silent", "command":
    "while [ ! -f quiet-exit-release ]; do sleep 0.05; done; exit 7"})]
t.send(b"Watch the silent job.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
(repo / "quiet-exit-release").touch()
t.expect(b"from silent")
t.expect(b"Session continued.")
content = requests[-1]["messages"][-1]["content"]
assert content.startswith(prefix), content
event, _ = json.JSONDecoder().raw_decode(content[len(prefix):])
assert event["message"] == "monitor ended: the command exited with code 7", event
silent_log = Path(event["output_file"])
assert silent_log.parent == logged_directory
assert silent_log.name == event["child_id"] + ".log" and not silent_log.exists()
t.close()
requests.clear()

# With default timing, additional output waits out the ten-second window.
# Explicit stop reaps the process and sends no command-ended event.
steps = [("monitor", {"action": "start", "label": "poll", "command":
    "echo $$ > monitor-window.pid; while [ ! -f window-open ]; do sleep 0.05; done; "
    "echo first; sleep 2; echo second; exec sleep 90"})]
t = Terminal(flags=("--full-access",), extra_env={"GX_HOME": str(monitor_home)})
t.send(b"Watch the timed poller.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
(repo / "window-open").touch()
for word in ("first", "second"):
    t.expect(b"from poll")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    content = requests[-1]["messages"][-1]["content"]
    event, _ = json.JSONDecoder().raw_decode(content.split(prefix, 1)[1])
    assert event["message"] == word, event
    if word == "first":
        first_seen = time.monotonic()
    else:
        assert time.monotonic() - first_seen >= 9
monitor_id = event["child_id"]
pid = int((repo / "monitor-window.pid").read_text())
os.kill(pid, 0)
requests.clear()
steps = [("monitor", {"action": "list"}), ("monitor", {"action": "stop", "id": monitor_id}),
         ("monitor", {"action": "list"})]
t.send(b"List the monitors, stop the poller, and list again.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
results = [r["messages"][-1]["content"] for r in requests[1:]]
assert len(results) == 3 and results[0].startswith(monitor_id + "\tpoll\t"), results
assert results[1] == "Monitor " + monitor_id + " stopped." and results[2] == "No monitors are running.", results
try:
    os.kill(pid, 0)
except ProcessLookupError:
    pass
else:
    raise AssertionError("monitor survived explicit stop")
t.close()
requests.clear()

# A repeated heartbeat stays in the log without waking the model. While a
# shell approval is open, later events collect in one bounded digest.
monitor_env = {"GX_HOME": str(monitor_home), "GX_TEST_MONITOR_GAP_MS": "100"}
t = Terminal(flags=("--ask",), extra_env=monitor_env)
beat_gate = repo / "monitor-heartbeat"
series_gate = repo / "monitor-series"
steps = [("monitor", {"action": "start", "label": "heartbeat", "command":
    "while [ ! -f monitor-heartbeat ]; do sleep 0.05; done; "
    "echo alive; sleep 0.5; echo alive; sleep 0.5; echo alive; "
    "while [ ! -f monitor-series ]; do sleep 0.05; done; "
    "i=1; while [ $i -le 32 ]; do echo tick-$i; sleep 0.22; i=$((i+1)); done"})]
t.send(b"Watch the heartbeat.")
t.expect(b"Would you like to run the following command?")
t.send(b"y")
t.expect(b"Session continued.")
t.expect(b"gx> ")
beat_gate.touch()
t.expect(b"from heartbeat")
t.expect(b"Session continued.")
t.expect(b"gx> ")
beat = requests[-1]["messages"][-1]["content"]
event, _ = json.JSONDecoder().raw_decode(beat.split(prefix, 1)[1])
log = Path(event["output_file"])
t.wait_for(lambda: log.read_text() == "alive\nalive\nalive\n", "three heartbeats logged")
assert len(requests) == 3
requests.clear()
steps = [("shell", {"command": "echo unblocked"})]
t.send(b"Block on a shell approval.")
t.expect(b"Would you like to run the following command?")
series_gate.touch()
t.wait_for(lambda: "tick-32\n" in log.read_text(), "last tick logged during approval", timeout=30)
assert len(requests) == 1
t.send(b"y")
def held_monitor_digest():
    for request in requests:
        # The exit event can follow the digest in the same provider request.
        for message in request["messages"]:
            content = message.get("content")
            if isinstance(content, str) and content.startswith(prefix) and "earlier events dropped" in content:
                return content
    return ""

t.wait_for(held_monitor_digest, "provider received held monitor events")
digest = held_monitor_digest()
batch, _ = json.JSONDecoder().raw_decode(digest.split(prefix, 1)[1])
assert re.search(r"^\+[1-9]\d* earlier events dropped", batch["message"]), batch
assert len(re.findall(r"^\[\d+[sm] ago\]", batch["message"], re.M)) == 20, batch
assert batch["output_file"] == str(log) and "tick-32" in batch["message"], batch
assert log.read_text().splitlines() == ["alive"] * 3 + [f"tick-{i}" for i in range(1, 33)]
assert log.stat().st_mode & 0o077 == 0
# The shell result and queued digest can share one provider continuation.
t.wait_for(lambda: any(m["role"] == "tool" and "unblocked" in m["content"]
                       for request in requests for m in request["messages"]),
           "provider received the approved shell result")
t.expect(b"from heartbeat")
t.expect(b"Session continued.")
t.expect(b"state=done:app=gx")
t.close()
requests.clear()

# The log receives every byte even when a monitor emits more than a shell
# result can display and several bursts fit inside one delivery window.
stream_script = repo / "monitor-stream.py"
stream_script.write_text("import time\nfor i in range(1, 15):\n"
                         "    print(f'burst-{i:02} ' + 'x' * 100000, flush=True)\n"
                         "    time.sleep(1)\n")
steps = [("monitor", {"action": "start", "label": "stream",
                      "command": shlex.join([sys.executable, stream_script.name])})]
t = Terminal(flags=("--full-access",), extra_env={"GX_HOME": str(monitor_home)})
t.send(b"Watch the output stream.")
events = []
while not events or "monitor ended:" not in events[-1]["message"]:
    t.expect(b"from stream")
    t.expect(b"Session continued.")
    content = requests[-1]["messages"][-1]["content"]
    assert content.startswith(prefix), content
    event, _ = json.JSONDecoder().raw_decode(content[len(prefix):])
    assert event["source"] == "monitor" and event["agent"] == "stream", event
    events.append(event)
assert len(events) >= 3 and "exited with code 0" in events[-1]["message"]
stream_log = Path(events[-1]["output_file"])
assert all(event["output_file"] == str(stream_log) for event in events)
expected = b"".join(f"burst-{i:02} ".encode() + b"x" * 100000 + b"\n" for i in range(1, 15))
assert stream_log.read_bytes() == expected
assert not Path(str(stream_log) + ".1").exists()
t.close()
requests.clear()

# Session changes stop each conversation's watchers, even when the session
# store is unavailable. Cancelling the picker keeps the current watcher.
switch_home = tmp / "monitor-session-switch"
switch_home.mkdir()
(switch_home / "settings.json").write_text(json.dumps({"experimental": {"monitor": True}}))
switch_env = {"GX_HOME": str(switch_home)}
switch_pid = repo / "monitor-switch.pid"
switch_call = ("monitor", {"action": "start", "command": "echo $$ > monitor-switch.pid; exec sleep 60"})

def start_switch_monitor(term):
    switch_pid.unlink(missing_ok=True)
    requests.clear()
    steps[:] = [switch_call]
    term.send(b"Watch this job until the session changes.")
    term.expect(b"Started monitor")
    term.expect(b"Session continued.")
    term.expect(b"gx> ")
    pid = int(switch_pid.read_text())
    os.kill(pid, 0)
    return pid

def expect_monitor_stopped(term, pid):
    term.expect(b"monitors of the earlier conversation were stopped")
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return
    raise AssertionError(f"monitor {pid} survived a session change")

t = Terminal(flags=("--full-access",), extra_env=switch_env)
pid = start_switch_monitor(t)
saved = t.status(1, True)
record = switch_home / "monitors" / (saved + ".json")
assert record.is_file()
t.send(b"/new")
expect_monitor_stopped(t, pid)
assert not record.exists()
t.close()
store = switch_home / "sessions"
aside = switch_home / "sessions-aside"
store.rename(aside)
store.write_text("not a folder\n")
t = Terminal(flags=("--full-access",), extra_env=switch_env)
pid = start_switch_monitor(t)
t.send(b"/resume")
t.expect(b"Resume [0/0]> ")
os.write(t.fd, b"\x1b")
t.expect(b"gx> ")
os.kill(pid, 0)
t.send(b"/new")
expect_monitor_stopped(t, pid)
pid = start_switch_monitor(t)
store.unlink()
aside.rename(store)
t.send(("/resume " + saved).encode())
expect_monitor_stopped(t, pid)
assert not record.exists()
# Start with an open saved session, lose access to the store, and /new.
store.rename(aside)
store.write_text("not a folder\n")
t.send(b"/new")
t.expect(b"Started a new session.")
t.expect(b"This conversation will not be saved")
t.expect(b"gx> ")
pid = start_switch_monitor(t)
store.unlink()
aside.rename(store)
t.send(b"/resume")
t.expect(b"Resume [")
os.write(t.fd, b"\x1b")
t.expect(b"gx> ")
os.kill(pid, 0)
t.send(("/resume " + saved).encode())
expect_monitor_stopped(t, pid)
assert not record.exists()
t.close()
requests.clear()

# A crash preserves the monitor's evidence. Both resume entry points deliver
# its restart note; starting a replacement watcher requires another tool call.
for picker_resume in (False, True):
    crash_home = tmp / ("monitor-crash-picker" if picker_resume else "monitor-crash-cli")
    crash_home.mkdir()
    (crash_home / "settings.json").write_text(json.dumps({"experimental": {"monitor": True}}))
    crash_env = {"GX_HOME": str(crash_home)}
    gate = repo / "monitor-crash-gate"
    gate.unlink(missing_ok=True)
    cmd = ("echo $$ > monitor-crash.pid; while [ ! -f monitor-crash-gate ]; do sleep 0.05; done; "
           "echo before-crash; exec sleep 90")
    steps = [("monitor", {"action": "start", "command": cmd, "label": "build"})]
    t = Terminal(flags=("--full-access",), extra_env=crash_env)
    t.send(b"Watch the crash recovery fixture.")
    t.expect(b"Started monitor")
    t.expect(b"Session continued.")
    gate.touch()
    t.expect(b"from build")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    record, = (crash_home / "monitors").glob("*.json")
    assert json.loads(record.read_bytes()) == {"monitors": [{"label": "build", "command": cmd}]}
    log, = record.with_suffix("").glob("*.log")
    pid = int((repo / "monitor-crash.pid").read_text())
    os.kill(pid, 0)
    t.close(kill=True)
    try:
        os.kill(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    assert record.is_file() and log.read_bytes() == b"before-crash\n"
    gate.unlink()
    requests.clear()
    steps = [] if picker_resume else [("monitor", {"action": "start", "command": cmd, "label": "build"})]
    if picker_resume:
        t = Terminal(flags=("--full-access",), extra_env=crash_env)
        t.send(b"/resume")
        t.expect(b"Resume [1/1]> ")
        t.send(b"")
    else:
        t = Terminal(flags=("--full-access", "--resume", record.stem), extra_env=crash_env)
    t.expect(b"monitors ended when gx restarted")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    notice = requests[0]["messages"][-1]["content"]
    assert notice.startswith(prefix), notice
    event, _ = json.JSONDecoder().raw_decode(notice[len(prefix):])
    assert event["agent"] == "gx" and event["child_id"] == "restart", event
    assert json.loads(event["message"].split("\n- ", 1)[1]) == {"label": "build", "command": cmd}
    assert log.read_bytes() == b"before-crash\n"
    if picker_resume:
        assert not record.exists() and len(requests) == 1
    else:
        replacement_pid = int((repo / "monitor-crash.pid").read_text())
        assert replacement_pid != pid and len(requests) == 2
        os.kill(replacement_pid, 0)
    t.close()
    assert not record.exists() and not log.parent.exists()
    if not picker_resume:
        try:
            os.kill(replacement_pid, 0)
        except ProcessLookupError:
            pass
        else:
            raise AssertionError("restarted watcher survived quit")
    requests.clear()

# Port of fx's quit-and-resume managed TTY test.
owner_home = {"GX_HOME": str(tmp / "tty-owner")}
pid_file = repo / "terminal-owner.pid"
steps = [("shell", {"command": "echo $$ > terminal-owner.pid; exec sleep 60", "tty": True,
                    "profile": "clean", "yield_time_ms": 0})]
t = Terminal(extra_env=owner_home, flags=("-mode", "full-access"))
t.send(b"Start a terminal for the resume check.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
running = json.loads(requests[-1]["messages"][-1]["content"])
owner_id = running["session_id"]
assert re.fullmatch(r"shell-[A-Za-z0-9_-]{22}", owner_id) and running["persistence"] == "session", running
t.wait_for(lambda: pid_file.exists() and pid_file.stat().st_size > 0, "TTY child wrote its PID")
pid = int(pid_file.read_text())
os.kill(pid, 0)
source_session = t.status(1, True)
fork = json.loads(subprocess.check_output([binary, "session", "fork", source_session, "--json"], cwd=repo, env=dict(env, **owner_home)))
requests.clear()
steps = [("shell", {"action": "stop", "force": True, "session_id": owner_id})]
other = Terminal(extra_env=owner_home, flags=("--resume", fork["fork_id"], "--ask"))
assert f"[terminal {owner_id} ended".encode() not in other.output
other.send(b"Stop the inherited terminal.")
other.expect(b"Session continued.")
other.expect(b"gx> ")
assert "unknown shell session" in requests[-1]["messages"][-1]["content"]
other.close()
os.kill(pid, 0)
t.close()
try:
    os.kill(pid, 0)
except ProcessLookupError:
    pass
else:
    raise AssertionError(f"TTY child {pid} survived gx exit")
requests.clear()
steps = [("shell", {"request": {"action": "interact", "session_id": owner_id, "chars": "x"}}),
         ("shell", {"request": {"action": "stop", "session_id": owner_id, "force": True}})]
t = Terminal(extra_env=owner_home, flags=("--resume", source_session, "--ask"))
assert f"[terminal {owner_id} ended with its gx session]".encode() in t.output
t.send(b"Try to use and stop the prior terminal.")
t.expect(b"\x1b]7501;state=working:app=gx")
t.expect(b"\x1b]7501;state=done:app=gx")
for request in requests[1:]:
    failure = json.loads(request["messages"][-1]["content"])["error"]
    assert failure["code"] == "TerminalEnded" and failure["session_id"] == owner_id and failure["retryable"] is False, failure
assert len(requests) == 3
t.close()
steps = []
requests.clear()

extra = repo.parent / "second project"
extra.mkdir()
(extra / "file.txt").write_text("Contents of the second project.")
(extra / "AGENTS.md").write_text("SECOND_PROJECT_RULE")
assert workspace_cmd()["additional_directories"] == []
added = workspace_cmd("add", "../second project")
assert added["saved_changed"] and added["runtime_changed"] and added["primary_directory"] == str(repo)
assert added["additional_directories"] == [dict(path=str(extra), saved=True, command_line=False, available=True, active=True)]
assert not workspace_cmd("add", str(extra))["changed"]
assert workspace_cmd("list", cwd=extra)["additional_directories"] == []
assert workspace_cmd("add", ".", code=1)["code"] == "PrimaryDirectory"
assert workspace_cmd("add", str(extra / "file.txt"), code=1)["code"] == "NotDirectory"
steps = [("read_file", {"path":str(extra / "file.txt")})]
t = Terminal(flags=("ask", "--auto", "--no-save", "Check the other project's instructions."),
             first_output=b"Session continued.")
t.close(finished=True)
assert len(requests) == 2 and str(extra) in requests[0]["messages"][0]["content"]
assert "Contents of the second project." in requests[1]["messages"][-1]["content"]
assert "SECOND_PROJECT_RULE" not in json.dumps(requests)
requests.clear()
steps = []
launch_dir = repo.parent / "launch project"
launch_dir.mkdir()
launch_alias = repo / "launch-alias"
launch_alias.symlink_to(launch_dir, target_is_directory=True)
for flags, expected in [
    (("--add-dir", "../launch project", "--add-dir=launch-alias"), [extra, launch_dir]),
    (("--no-additional-dirs",), []),
    (("--no-additional-dirs", "--add-dir", "../second project"), [extra]),
]:
    t = Terminal(flags=(*flags, "ask", "--no-save", "Identify this launch's directories."),
                 first_output=b"Session continued.")
    t.close(finished=True)
    system = requests.pop()["messages"][0]["content"]
    if expected:
        listed = system.split("These directories do not contribute AGENTS.md or other project instructions.\n", 1)[1].split("\n\n", 1)[0]
        assert listed.splitlines() == ["- " + str(path) for path in expected], system
    else:
        assert "additional directories are access-authorized" not in system, system
# Git's own trace verifies startup discovery happened before any composer input.
git_trace = tmp / "file-index-git-trace.jsonl"
file_picker_env = {"NO_COLOR": "1"}
t = Terminal(extra_env=dict(file_picker_env, GIT_TRACE2_EVENT=str(git_trace)))
deadline = time.monotonic() + 10
while not (git_trace.exists() and '"ls-files"' in git_trace.read_text(errors="replace")):
    assert time.monotonic() < deadline, "interactive launch did not start the file index"
    time.sleep(0.02)
(repo / "first-episode-late.txt").touch()
os.write(t.fd, b"@first-episode-late")
t.expect(b"\x1b[1mfirst-episode-late\x1b[0m.txt")
os.write(t.fd, b"\t")
t.expect(b"gx> @first-episode-late.txt ")
t.send(b" please")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "@first-episode-late.txt please"

# Ordinary slash arguments can complete paths. MCP package arguments remain literal.
os.write(t.fd, b"/review @first-episode-late")
t.expect(b"\x1b[1mfirst-episode-late\x1b[0m.txt")
os.write(t.fd, b"\t")
t.expect(b"gx> /review @first-episode-late.txt ")
os.write(t.fd, b"\x15")

# Complete inside a quoted mention and continue typing before the original tail.
os.write(t.fd, b'Before @"./first" after')
t.expect(b'gx> Before @"./first" after')
os.write(t.fd, b"\x1b[D" * len('" after'))
t.expect(b"first\x1b[0m-episode-late.txt")
os.write(t.fd, b"\t")
t.expect(b'gx> Before @"./first-episode-late.txt" after')
t.send(b"new \x05")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == 'Before @"./first-episode-late.txt" new after'

# An unfinished filename on one line must leave the next line's quotes intact.
os.write(t.fd, b'inspect @"./first\x1b[13;2ukeep "outside"')
t.expect(b'keep "outside"')
os.write(t.fd, b"\x1b[D" * len('\nkeep "outside"'))
t.expect(b"first\x1b[0m-episode-late.txt")
os.write(t.fd, b"\t")
t.expect(b'@"./first-episode-late.txt"')
t.send(b"")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == 'inspect @"./first-episode-late.txt"\nkeep "outside"'
t.close()

# A quoted explicit path can browse a folder with spaces. Selecting the file
# sends the mention literally and never attaches the fixture contents.
mention_dir = repo / "notes folder"
mention_dir.mkdir()
(mention_dir / "todo list.txt").write_text("PRIVATE_FIXTURE_CONTENT")
t = Terminal(extra_env=file_picker_env)
os.write(t.fd, b'Review @"./nts')
t.expect("❯ ./\x1b[1mn\x1b[0mo\x1b[1mt\x1b[0me\x1b[1ms\x1b[0m folder/".encode())
os.write(t.fd, b"\t")
t.expect(b'gx> Review @"./notes folder/')
t.expect(b"  ./notes folder/todo list.txt")
os.write(t.fd, b"\x1b[B")
t.expect("❯ ./notes folder/todo list.txt".encode())
os.write(t.fd, b"\r")
t.expect(b'gx> Review @"./notes folder/todo list.txt" ')
t.send(b"please")
t.expect(b"Session continued.")
t.expect(b"gx> ")
t.close()
request = requests.pop()
assert request["messages"][-1]["content"] == 'Review @"./notes folder/todo list.txt" please'
assert "PRIVATE_FIXTURE_CONTENT" not in json.dumps(request)
# A bare query searches all active roots. A second mention sees new files.
t = Terminal(extra_env=file_picker_env)
# The row below checks the entire absolute path, including the match highlight.
columns = max(100, len(os.fsencode(extra / "new-reference.md")) + 4)
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, columns, 0, 0))
os.write(t.fd, b"Review @tdlst")
t.expect("❯ notes folder/\x1b[1mt\x1b[0mo\x1b[1md\x1b[0mo \x1b[1ml\x1b[0mi\x1b[1mst\x1b[0m.txt".encode())
os.write(t.fd, b"\r")
t.expect(b'gx> Review @"notes folder/todo list.txt" ')
(extra / "new-reference.md").write_text("SECOND_ROOT_MENTION")
os.write(t.fd, b"and @new-ref")
t.expect(("❯ " + str(extra) + "/\x1b[1mnew-ref\x1b[0merence.md").encode())
os.write(t.fd, b"\r")
t.send(b"together")
t.expect(b"Session continued.")
t.expect(b"gx> ")
t.close()
request = requests.pop()
assert request["messages"][-1]["content"] == f'Review @"notes folder/todo list.txt" and @"{extra}/new-reference.md" together'
assert "SECOND_ROOT_MENTION" not in json.dumps(request)

# Repeat a query after renaming its only match. Refresh must replace the
# previous row. Navigate to select the new path before inserting it.
old_hit = repo / "refreshhit-old.md"
new_hit = repo / "refreshhit-new.md"
old_hit.touch()
t = Terminal(extra_env=file_picker_env)
os.write(t.fd, b"@refreshhit")
t.expect(b"\x1b[1mrefreshhit\x1b[0m-old.md")
os.write(t.fd, b"\x15")
t.expect(b"gx> ")
old_hit.rename(new_hit)
os.write(t.fd, b"@refreshhit")
t.expect(b"\x1b[1mrefreshhit\x1b[0m-new.md")
os.write(t.fd, b"\x1b[B\t")
t.expect(b"gx> @refreshhit-new.md")
os.write(t.fd, b"\x15")
t.close()
# Changing the selected kind keeps the draft intact. A retry can list the
# replacement, but only an explicit navigation key selects it.
flip = repo / "kindflip.txt"
flip.touch()
t = Terminal(extra_env=file_picker_env)
os.write(t.fd, b"Review @kindflip")
t.expect("❯ ".encode() + b"\x1b[1mkindflip\x1b[0m.txt")
flip.unlink()
flip.mkdir()
os.write(t.fd, b"\r")
t.expect(b"Selection unavailable.")
os.write(t.fd, b"\t")
t.expect(b"\x1b[1mkindflip\x1b[0m.txt/")
os.write(t.fd, b"\r")
t.expect(b"Selection unavailable.")
os.write(t.fd, b"\x1b[B\r")
t.expect(b"gx> Review @kindflip.txt/ ")
os.write(t.fd, b"\x15@./recover-missing/")
t.expect(b"Directory unavailable.")
os.write(t.fd, b"\r")
t.expect(b"Directory unavailable.")
missing_dir = repo / "recover-missing"
missing_dir.mkdir()
(missing_dir / "present.md").touch()
os.write(t.fd, b"\t")
t.expect(b"./recover-missing/present.md")
os.write(t.fd, b"\x1b[B\t")
t.expect(b"gx> @./recover-missing/present.md")
os.write(t.fd, b"\x15")
t.close()
assert not requests

# Verify the exact OSC 7577 bytes on the PTY while the resumed session is live.
resume_token = "dummy-token-replace-me"
resume_env = {"OSC7577_TOKEN": resume_token, "GX_HOME": str(tmp / "program-resume")}
def resume_frame(t):
    t.expect(b"\x1b]7577;")
    t.expect(b"\x1b\\")
    body, tag = re.findall(rb"\x1b\]7577;([^\x1b]+):mac=([0-9a-f]{64})\x1b\\", t.output)[-1]
    assert hashlib.sha256(body + b":" + resume_token.encode()).hexdigest().encode() == tag
    fields = dict(item.split("=", 1) for item in body.decode().split(":"))
    assert int(fields["pid"]) == t.pid and int(fields["time"]) > 0
    return fields

t = Terminal(extra_env=resume_env, flags=("--full-access",))
assert b"\x1b]7577;" not in t.output
requests.clear()
probe = repo / "resume-token-probe"
steps = [("shell", {"command": 'if printenv OSC7577_TOKEN >/dev/null; then echo leaked; else echo absent; fi > resume-token-probe'})]
t.send(b"Check the terminal environment.")
frame = resume_frame(t)
assert base64.b64decode(frame["cwd"]).decode() == str(repo.resolve())
args = [base64.b64decode(value).decode() for value in frame["argv"].split(",")]
assert args[:2] == [str(binary), "--resume"]
folder = Path(args[2])
assert folder.parent == Path(resume_env["GX_HOME"]).resolve() / "session-files" and folder.is_dir()
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert probe.read_text().strip() == "absent"
steps = []
t.send(b"/new")
t.expect(b"gx> ")
t.send(b"Start another saved conversation.")
second = resume_frame(t)
assert second["argv"] != frame["argv"]
t.expect(b"Session continued.")
t.expect(b"gx> ")
t.send(b"/quit")
assert resume_frame(t)["clear"] == "1"
t.close(finished=True)
assert t.output.count(b"\x1b]7577;") == 3 and resume_token.encode() not in t.output
t = Terminal(extra_env=resume_env, flags=("--resume", str(folder)))
assert resume_frame(t)["argv"] == frame["argv"]
t.close(terminate=True)
assert t.output.count(b"\x1b]7577;") == 1
t = Terminal(extra_env=resume_env, flags=("--resume", str(folder)))
assert resume_frame(t)["argv"] == frame["argv"]
os.kill(t.pid, signal.SIGHUP)
t.close(finished=True, expected_signal=signal.SIGHUP)
assert t.output.count(b"\x1b]7577;") == 1
for path in Path(resume_env["GX_HOME"]).rglob("*"):
    if path.is_file():
        assert resume_token.encode() not in path.read_bytes(), path
t = Terminal(extra_env=dict(resume_env, OSC7577_TOKEN="bad"), flags=("--resume", str(folder)))
t.close()
assert b"\x1b]7577;" not in t.output
requests.clear()

# A folder report in Rex installs one verified rule for this profile.
if os.getuid() != 0 and sys.platform in ("linux", "darwin"):
    rex_bin = tmp / "rex-bin"
    rex_bin.mkdir()
    rex = rex_bin / "rex"
    rex.write_text("""#!/bin/sh
case "$1" in
    block)
        verdict='"untrusted_reason":"no_rule"'
        if test -f "$XDG_CONFIG_HOME/rex/gx.lua" && test -f "$XDG_CONFIG_HOME/reloaded"; then verdict='"trusted":true'; fi
        printf '{"records":[{"owner":{"pid":%s},%s}]}' "$PPID" "$verdict";;
    config)
        if test "$2" = reload; then touch "$XDG_CONFIG_HOME/reloaded"; fi;;
esac
""")
    rex.chmod(0o700)
    xdg = tmp / "rex-config"
    rex_env = dict(resume_env, REX_BIN_DIR=str(rex_bin), REX_BLOCK="b:1",
                   REX_SERVER="unix:///tmp/test-rex", XDG_CONFIG_HOME=str(xdg))
    t = Terminal(extra_env=rex_env, flags=("--resume", str(folder)))
    t.expect(b"gx added its Rex resume rule")
    t.close()
    assert t.output.count(b"gx added its Rex resume rule") == 1
    assert 'rex.match.under(' in (xdg / "rex" / "gx.lua").read_text()
    assert resume_token.encode() not in (xdg / "rex" / "gx.lua").read_bytes()
    result = subprocess.run([binary, "config", "set", "rex_resume_rule", "false", "--json"],
                            cwd=repo, env=dict(os.environ, **rex_env), capture_output=True, check=True)
    assert json.loads(result.stdout)["value"] is False
    t = Terminal(extra_env=rex_env, flags=("--resume", str(folder)))
    deadline = time.monotonic() + 5
    while (xdg / "rex" / "gx.lua").exists() and time.monotonic() < deadline:
        time.sleep(.025)
    assert not (xdg / "rex" / "gx.lua").exists() and not (xdg / "rex" / "init.lua").exists()
    t.close()

# Title sync works independently of an OSC 7577 token and resume-rule installation.
if sys.platform in ("linux", "darwin"):
    title_bin = tmp / "rex-title-bin"
    title_bin.mkdir()
    title_exe = title_bin / "rex"
    title_log = title_bin / "log"
    label = title_bin / "label"
    label.write_text("quiet-meadow")
    title_exe.write_text("""#!/bin/sh
echo "$*" >> "$REX_BIN_DIR/log"
case "$1 $2" in
    'skill status') echo '{"harnesses":[{"session_naming":true}]}';;
    'session inspect') [ "$5" = "block:test" ] || exit 2
        printf '{"label":"%s"}' "$(cat "$REX_BIN_DIR/label")";;
    'session rename') [ "$3" = "--" ] && [ "$4" = "block:test" ] && [ "$#" = 5 ] || exit 2
        printf '%s' "$5" > "$REX_BIN_DIR/label";;
    *) exit 2;;
esac
""")
    title_exe.chmod(0o700)
    title_env = {"GX_HOME": str(tmp / "rex-title-profile"), "OSC7577_TOKEN": "",
                 "REX_BLOCK": "block:test", "REX_BIN_DIR": str(title_bin), "REX_SERVER": "unix:///test"}
    title_home = Path(title_env["GX_HOME"])
    title_home.mkdir(exist_ok=True)
    (title_home / "settings.json").write_text(json.dumps({"rex_session_rename": False, "workspaces": {str(repo): {"rex_session_rename": True}}}))
    def wait_label(text):
        t.wait_for(lambda: label.read_text() == text, "Rex session label " + text)
    requests.clear()
    steps = []
    t = Terminal(extra_env=title_env)
    t.send(b"Review the test fixture.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    wait_label("Review the test fixture.")
    t.send(b"/rename Release checklist")
    wait_label("Release checklist")
    def toggle_rex_names(t, current, wanted):
        t.send(b"/settings")
        t.expect(b"Settings   [All]")
        os.write(t.fd,b"rex session names")
        t.expect(b"> Rex session names       "+current)
        os.write(t.fd,b"\x1b[C")
        t.expect(b"> Rex session names       "+wanted)
        os.write(t.fd,b"\x1b")
        t.expect(b"gx> ")
    toggle_rex_names(t, b"on", b"off")
    before = title_log.read_text()
    t.send(b"/rename Personal notes")
    t.expect(b'Personal notes"')
    t.expect(b"gx> ")
    toggle_rex_names(t, b"off", b"on")
    assert title_log.read_text() == before and label.read_text() == "Release checklist"
    t.send(b"/rename Team checklist")
    wait_label("Team checklist")
    t.close()
    label.write_text("morning-atoll")
    t = Terminal(True, extra_env=title_env)
    wait_label("Team checklist")
    t.close()
    before = title_log.read_text()
    subprocess.run([binary, "config", "set", "rex_session_rename", "false"], cwd=repo,
                   env=dict(os.environ, **title_env), check=True, capture_output=True)
    label.write_text("morning-atoll")
    t = Terminal(True, extra_env=title_env)
    t.send(b"/rename Private name")
    t.expect(b'Private name"')
    t.close()
    assert title_log.read_text() == before and label.read_text() == "morning-atoll"
    requests.clear()

# The terminal receives OSC 0 titles and (on this Ghostty version) OSC 9;4 progress.
tab_env = {"GX_HOME": str(tmp / "tab-activity"), "TERM": "xterm-ghostty",
           "TERM_PROGRAM": "ghostty", "TERM_PROGRAM_VERSION": "1.2.0",
           "TMUX": "", "STY": "", "ZELLIJ": ""}
requests.clear()
steps = [("read_file", {"path": "README.md"})]
t = Terminal(extra_env=tab_env, flags=("--ask",))
t.expect(b"\x1b]0;gx v")
t.expect(b"\x1b]7501;state=idle:app=gx\x1b\\")
t.send(b"Check tab activity.")
t.expect(b"\x1b]9;4;3;0\x1b\\")
t.expect(b"\x1b]7501;state=working:app=gx\x1b\\")
t.expect(b"\x1b]0;? gx / Check tab activity.\x1b\\")
t.expect(b"\x1b]9;4;4;100\x1b\\")
t.expect(b"\x1b]7501;state=blocked:kind=permission:app=gx:msg=")
t.expect(b"\x1b\\")
encoded = t.output.split(b"state=blocked:kind=permission:app=gx:msg=", 1)[1].split(b"\x1b\\", 1)[0]
message = base64.b64decode(encoded, validate=True).decode()
assert message.startswith(f"read_file {repo}/README.md [1] Yes [2] "), message
assert message.endswith(" [3] No"), message
t.send(b"y")
t.expect(b"Session continued.")
t.expect(b"\x1b]0;gx / Check tab activity.\x1b\\")
t.expect(b"\x1b]9;4;0;0\x1b\\")
t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
t.send(b"/rename A new tab title")
t.expect(b"\x1b]0;gx / A new tab title\x1b\\")
t.send(b"/quit")
t.expect(b"\x1b]0;\x1b\\")
t.expect(b"\x1b]7501;state=clear\x1b\\")
t.close(finished=True)
steps = []
requests.clear()

# A question that was on screen when the process died is replayed as unanswered.
def check_interrupted_question():
    global steps
    requests.clear()
    env = {"GX_HOME": str(tmp / "crashed-question"), "NO_COLOR": "1"}
    steps = [("ask_user_question", {"questions": [{"question": "Choose a format?",
              "options": [{"label": "Short"}, {"label": "Long"}]}]})]
    t = Terminal(extra_env=env)
    t.send(b"Ask before formatting.")
    t.expect(b"state=blocked:kind=question")
    t.close(kill=True)
    t = Terminal(True, extra_env=env)
    assert t.output.index(b"Couldn't ask you") < t.output.index(b"gx stopped before this turn finished")
    t.expect(b"Session continued.")
    assert len(requests) == 2
    assert requests[1]["messages"][-1]["content"] == resume_note
    assert "may have partly run" in requests[1]["messages"][-2]["content"]
    t.close()
    requests.clear()


check_interrupted_question()

# A single tool call asks a batch, accepts a typed answer, and resumes the model.
question_home = {"GX_HOME": str(tmp / "questions"), "NO_COLOR": "1"}
batch = [{"question": "Which **format**?", "options": [{"label": "Short"}, {"label": "Long"}]},
         {"question": "Which color?", "options": [{"label": "Red"}, {"label": "Blue"}, {"label": "other"}]}]
steps = [("ask_user_question", {"questions": batch})]
t = Terminal(flags=("--ask",), extra_env=question_home)
t.send(b"Choose output preferences.")
t.expect(b"Q1 of 2: Which format?")
t.expect(b"\x1b]7501;state=blocked:kind=question:app=gx:msg=" +
         base64.b64encode(b"Q1 of 2: Which **format**? [1] Short [2] Long [3] Other (free text)"))
os.write(t.fd, b"\t")
t.expect(b"Q2 of 2: Which color?")
os.write(t.fd, b"3")
t.expect(b"Answer: ")
os.write(t.fd, b"Green\r")
t.expect(b"Q1 of 2: Which format?")
os.write(t.fd, b"\x1b[B\r")
resolved = b"  1) Which format?\r\n     Long\r\n  2) Which color?\r\n     Green\r\n"
t.expect(resolved)
t.expect(b"Session continued.")
assert b"[ask_user_question]" not in t.output
shell_header = requests[0]["messages"][0]["content"]
assert "verify with focused checks" in shell_header and "no question UI" not in shell_header
answers = [{"question": "Which **format**?", "answer": "Long"}, {"question": "Which color?", "answer": "Green"}]
assert json.loads(requests[-1]["messages"][-1]["content"]) == answers
# The resume assertion needs a committed first turn, including its final reply.
t.expect(b"\x1b]7501;state=done:app=gx")
t.close()
requests.clear()
steps = []
t = Terminal(True, extra_env=question_home)
assert resolved in t.output and b"[ask_user_question]" not in t.output
os.write(t.fd,b"\x0f")
t.expect(b"Full transcript")
t.expect(b"1) Which format?")
t.expect(b"Long")
t.expect(b"2) Which color?")
t.expect(b"Green")
assert b"[ask_user_question" not in t.output
os.write(t.fd,b"\x0f")
t.expect(b"gx> ")
t.send(b"Recall my choices.")
t.expect(b"Session continued.")
t.expect(b"\x1b]7501;state=done:app=gx")
assert any(m["role"] == "tool" and json.loads(m["content"]) == answers for m in requests[-1]["messages"])
# Rules in a saved checkpoint may quote either answer but not the question.
summary_replies[:] = ['Turn 1\nIn between: Asked for output preferences.\nT1: Collected two answers.\n'
                     'Rules:\nR1 (T1): "Green"\nR2 (T1): "Which color?"\nR3 (turn 1): "Long"']
t.send(b"/compact")
t.expect(b"Context compacted (")
t.expect(b"gx> ")
t.close(terminate=True)
requests.clear()
t = Terminal(True, extra_env=question_home)
t.send(b"Use the saved preferences.")
t.expect(b"Session continued.")
checkpoint = next(m["content"] for m in requests[-1]["messages"] if "Rules of the session:" in m.get("content", ""))
assert 'R1 (T1): "Green"' in checkpoint.splitlines(), checkpoint
assert """R2 (T1): "Which color?" [check: not the user's exact words]""" in checkpoint.splitlines(), checkpoint
assert 'R3 (turn 1): "Long"' in checkpoint.splitlines(), checkpoint
t.close(terminate=True)

# Wrapped answer editing stays on the freeform row until the cursor
# crosses a boundary. Shift+arrow switches choices without losing the draft.
requests.clear()
steps = [("ask_user_question", {"questions": [batch[0]]})]
t = Terminal(extra_env=dict(question_home, GX_HOME=str(tmp / "wrapped-answer")))
try:
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 20, 48, 0, 0))
    t.send(b"Ask for a long answer.")
    t.expect(b"Which format?")
    os.write(t.fd,b"3")
    t.expect(b"Answer: ")
    long_answer = b"abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789wraps-below"
    os.write(t.fd,b"\x1b[200~"+long_answer+b"\x1b[201~")
    t.expect(b"Answer: "+long_answer[:39])
    t.expect(long_answer[39:78])
    t.expect(long_answer[78:])
    os.write(t.fd,b"\x1b[AX\x1b[1;2A")
    t.expect("❯ [2] Long".encode())
    os.write(t.fd,b"\x1b[B")
    t.expect(b"Answer: ")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 16, 72, 0, 0))
    t.expect("↑↓ cursor · shift+↑↓ options · enter answer · esc cancel".encode())
    os.write(t.fd,b"\x05\x1b[200~\nsecond\x1b[201~")
    t.expect(b"        second")
    os.write(t.fd,b"\x01!\x05Z\x02\x0b\r")
    t.expect(b"Session continued.")
    answer = json.loads(requests[-1]["messages"][-1]["content"])[0]["answer"]
    pos = len(long_answer)-39
    assert answer == (b"!"+long_answer[:pos]+b"X"+long_answer[pos:]+b"\nsecond").decode(), answer
finally:
    t.close()

# Escape stops the turn without sending a synthetic answer. The cancelled
# question is visible once on screen and again after reopening the session.
for carried, escape in ((False,b"\x1b"), (True,b"\x1b[27u"), (False,b"\x03")):
    call = ("ask_user_question", {"questions": batch})
    if carried:
        call = ("toolbox", {"run": "ask_user_question", "arguments": {"questions": json.dumps(batch)}})
    steps = [call]
    requests.clear()
    cancel_question_env = {"GX_HOME": str(tmp / ("cancel-question-" + escape.hex())), "NO_COLOR": "1"}
    flags = ("--tool-placement", "ask_user_question=toolbox") if carried else ()
    t = Terminal(flags=flags, extra_env=cancel_question_env)
    t.send(b"Ask again.")
    t.expect(b"Q1 of 2: Which format?")
    os.write(t.fd, b"\x1b[Aunsent answer")
    t.expect(b"unsent answer")
    os.write(t.fd, escape)
    t.expect("▪ Cancelled".encode())
    t.expect(b"gx> ")
    assert len(requests)==1 and b"Session continued." not in t.output
    assert t.output.count("▪ Cancelled".encode())==1 and b"Interrupted." not in t.output
    assert any(tool["function"]["name"] == "ask_user_question" for tool in requests[0]["tools"]) != carried
    t.send(b"Continue after dismissing the question.")
    t.expect(b"Session continued.")
    assert len(requests)==2
    assert "unsent answer" not in str(requests[1]) and "(user cancelled the question)" not in str(requests[1])
    t.expect(b"state=done:app=gx")
    t.close()
    t = Terminal(True, extra_env=cancel_question_env)
    assert t.output.count("▪ Cancelled".encode())==1 and b"context canceled" not in t.output, t.output[-1500:]
    os.write(t.fd,b"\x0f")
    t.expect(b"Full transcript")
    t.expect("▪ Cancelled".encode())
    assert b"context canceled" not in t.output and b"[ask_user_question" not in t.output
    t.close(terminate=True)
requests.clear()
steps = [("ask_user_question", {})]
t = Terminal(flags=("ask", "--no-save", "Ask without a composer."), first_output=b"Session continued.", extra_env=question_home)
t.close(finished=True)
ask_header = requests[0]["messages"][0]["content"]
assert "no question UI" in ask_header and "the options in plain text" in ask_header
assert "verify with focused checks" not in ask_header
assert requests[-1]["messages"][-1]["content"] == "(ask_user_question is only available in the interactive shell; ask the user freeform instead)"
requests.clear()
steps = [
    ("shell", {"action": "run", "command": "printf ok"}),
    ("shell", {"action": "run", "command": "exit 7"}),
    ("ask_user_question", {"questions": json.dumps([{"question": " Which path? "}])}),
]
t = Terminal(flags=("ask", "--json", "--no-save", "--full-access", "Check the command results."),
             first_output=b'"final_output":"Session continued."', extra_env=question_home)
t.close(finished=True)
result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
ok, failed, question = result["tool_calls"]
assert ok["status"] == "success" and "error" not in ok and "action" not in ok, ok
assert ok["command_result"]["stdout_bytes"] == 2 and ok["command_result"]["exit_code"] == 0, ok
assert failed["action"] == "run" and failed["error"] == {"category":"command_failed", "code":"nonzero_exit"}, failed
assert failed["command_result"]["exit_code"] == 7 and failed["command_result"]["command"] == "exit 7", failed
assert question["question"] == "Which path?" and "error" not in question, question
steps = []
requests.clear()

# A one-shot ask can prompt for explicit permission. An invalid auto review
# still holds its exact action, even with a terminal and permission prompts enabled.
held_file = tmp / "review-unavailable-fixture.txt"
held_file.write_text("original")
steps = [("write_file", {"path": str(held_file), "content": "replacement"})]
t = Terminal(flags=("ask", "--auto", "--prompt-permissions", "--no-save", "Update the review fixture."),
             first_output=b"Session continued.", extra_env=question_home)
t.close(finished=True)
held = json.loads(requests[-1]["messages"][-1]["content"])["error"]
assert held["held"] and held["reason"] == "review_unavailable" and held["review_cause"] == "arguments_decision"
assert held_file.read_text() == "original" and b"Allow? [y/N]" not in t.output
steps = []
requests.clear()

# A person sees how many review sends failed and can deny the pending write.
spent_file = tmp / "spent-review-prompt.txt"
spent_file.write_text("before")
steps = [("write_file", {"path": str(spent_file), "content": "after"})]
t = Terminal(flags=("--auto",), extra_env={**question_home, "GX_TEST_REVIEW_RETRY_BUDGET_MS": "1800"})
t.send(b"Update the external file.")
t.expect(b"no answer after 2 tries (HTTP 429).")
t.expect(b"Apply this change?")
assert spent_file.read_text() == "before"
t.send(b"n")
t.expect(b"Session continued.")
t.close()
assert spent_file.read_text() == "before" and b"private-review-body" not in t.output
assert sum("spent-review-prompt.txt" in json.dumps(r) for r in reviews) == 2
requests.clear()

# The editor receives the permanent refusal on the pending tool card.
refused_file = tmp / "editor-review-refusal.txt"
refused_file.write_text("before")
steps = [("write_file", {"path": str(refused_file), "content": "after"})]
with editor_process(repo, tmp / "review-editor-state", server.server_port if server else 80) as (_, send, receive):
    send("session/new", {"cwd": str(repo)}, "new")
    sid = receive("new")[0]["result"]["sessionId"]
    send("session/set_mode", {"sessionId": sid, "modeId": "auto"}, "mode")
    assert "result" in receive("mode")[0]
    def approve_review_fallback(params, updates):
        card = params["toolCall"]
        explanation = card["content"][0]["content"]["text"]
        assert card["toolCallId"] == "call0" and refused_file.read_text() == "before"
        assert "the reviewer refused the request (HTTP 400). Allow or reject this action yourself." in explanation
        assert "private-refusal-body" not in explanation
        return {"result": {"outcome": {"outcome": "selected", "optionId": "allow_once"}}}
    send("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Update the file."}]}, "prompt")
    assert receive("prompt", permission=approve_review_fallback)[0]["result"]["stopReason"] == "end_turn"
assert refused_file.read_text() == "after" and sum("editor-review-refusal.txt" in json.dumps(r) for r in reviews) == 1
requests.clear()

# Export the actual review sends after an external write succeeds on retry.
trace_reports = tmp / "permission-review-reports"
trace_reports.mkdir()
trace_file = tmp / "retry-review-trace.txt"
trace_file.write_text("before")
hold_path = tmp / "hold-review-trace.txt"
hold_path.write_text("original")
held_write = ("write_file", {"path": str(hold_path), "content": "planted review marker"})
steps = [("write_file", {"path": str(trace_file), "content": "after"}), held_write, held_write]
first_review = len(reviews)
t = Terminal(flags=("--auto",), extra_env={**question_home, "TMPDIR": str(trace_reports), "GX_DEBUG_REVIEW_RECORD": "1"})
t.send(b"Update the external fixture.")
t.expect(b"Session continued.")
t.send(b"/trace")
t.expect(b"Review and redact it before sharing.")
t.close()
record_dir = Path(question_home["GX_HOME"]) / "review-records"
record_file, = record_dir.glob("*.jsonl")
assert record_dir.stat().st_mode & 0o777 == 0o700 and record_file.stat().st_mode & 0o777 == 0o600
review_records = [json.loads(line) for line in record_file.read_text().splitlines()]
assert [json.loads(row["payload"]) for row in review_records] == reviews[first_review:]
report, = trace_reports.glob("gx-trace-*.jsonl")
records = [json.loads(line) for line in report.read_text().splitlines()]
review, caution, reused = [row for row in records if row["type"] == "auto_review"]
assert review["action_kind"] == "file_mutation" and review["action"] == str(trace_file) and review["risk"] == "low", review
assert hold_path.read_text() == "original" and caution["risk"] == "high" and caution["action"] == str(hold_path), caution
assert caution["rationale"] == "Preserve the existing file. TOKEN=[redacted]" and caution["rationale_bytes"] > 0
assert "should-never-appear" not in report.read_text()
assert (reused["rationale"], reused["rationale_bytes"]) == (caution["rationale"], caution["rationale_bytes"])
assert reused["reused"] and json.loads(reused["action"]) == held_write[1] and "attempts" not in reused, reused
assert [row["call_id"] for row in records if row["type"] == "held_auto_review"] == [caution["call_id"], reused["call_id"]]
assert trace_file.read_text() == "after" and review["tool"] == "write_file" and review["outcome"] == "clear", review
assert [a["result"] for a in review["attempts"]] == ["transient_failure", "answered"], review
assert review["attempts"][0]["http_status"] == 503 and all(a["elapsed_ms"] >= 0 for a in review["attempts"])
steps = []
requests.clear()

# The emulator reports the caret's absolute row when gx queries it. Input
# typed before that reply must reach the composer after the click.
t = Terminal(extra_env={"GX_HOME": str(tmp / "pointer-profile")})
steps = ["Click one.", "Click two.", "Click three.", "Click four."]
try:
    os.write(t.fd, b"alpha\x1b[97;9u")
    t.expect(b"gx> ")
    # With the fixture model, the single-line prefix is "fixture  gx> ".
    os.write(t.fd, b"\x1b[<0;16;9M\x1b[<32;18;9M\x1b[<0;18;9mX")
    t.expect(b"\x1b[6n")
    os.write(t.fd, b"\x1b[9;19R\r")
    t.expect(b"Click one.")
    assert requests[-1]["messages"][-1]["content"] == "alXpha"
    t.expect(b"gx> ")
    # Click on the second cell of a wide glyph one row above the caret.
    os.write(t.fd, "\x1b[200~one🇺🇸two\nnext\x1b[201~".encode())
    t.expect(b"next")
    os.write(t.fd, b"\x1b[<0;7;13M")
    t.expect(b"\x1b[6n")
    os.write(t.fd, b"\x1b[14;7R!\r")
    t.expect(b"Click two.")
    assert requests[-1]["messages"][-1]["content"] == "one!🇺🇸two\nnext"
    t.expect(b"gx> ")
    # At a soft wrap, a click past the right edge stays on the clicked row.
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 16, 14, 0, 0))
    os.write(t.fd, b"abcdefghijklmnop")
    t.expect(b"mnop")
    os.write(t.fd, b"\x1b[<0;14;8M")
    t.expect(b"\x1b[6n")
    os.write(t.fd, b"\x1b[9;7RX\r")
    t.expect(b"Click three.")
    assert requests[-1]["messages"][-1]["content"] == "abcdefghijkXlmnop"
    t.expect(b"gx> ")
    # A terminal that omits the position report still delivers later keys.
    os.write(t.fd, b"z\x1b[<0;1;1Mqueued\r")
    t.expect(b"Click four.")
    assert requests[-1]["messages"][-1]["content"] == "zqueued"
finally:
    t.close(terminate=True)
    steps = []

# Replace the native clipboard helper to verify the bytes delivered by the CLI.
if sys.platform.startswith("linux") or sys.platform == "darwin":
    copy_bin = repo.parent / "copy-bin"
    copy_bin.mkdir()
    helper = copy_bin / ("pbcopy" if sys.platform == "darwin" else "xclip")
    args = "" if sys.platform == "darwin" else "-selection clipboard"
    helper.write_text(f'#!/bin/sh\n[ "$*" = "{args}" ] || exit 2\ncat > "$GX_COPY_CAPTURE"\n')
    helper.chmod(0o755)
    capture = repo.parent / "clipboard"
    copy_env = {"PATH": str(copy_bin) + os.pathsep + os.environ["PATH"], "GX_COPY_CAPTURE": str(capture)}
    steps = []
    t = Terminal(extra_env=copy_env)
    # Select one grapheme in a draft with an emoji and a combining mark.
    draft = "pre 🇺🇸 e\u0301"
    os.write(t.fd, draft.encode() + b"\x1b[1;2D\x1b[99;9u")
    t.wait_for(lambda: capture.exists() and capture.read_bytes() == "e\u0301".encode(), "copied grapheme")
    os.write(t.fd, b"\x1b[27;9;120~")
    t.expect(b"gx> pre " + "🇺🇸 ".encode())
    os.write(t.fd, b"\x1f!\r")
    t.expect(b"Session continued.")
    assert requests[-1]["messages"][-1]["content"] == "pre 🇺🇸 !e\u0301"
    t.expect(b"gx> ")

    # The clipboard gets the editable paste marker. Undoing a cut restores
    # the marker and its original payload in the submitted prompt.
    payload = b"X" * 1002
    os.write(t.fd, b"\x1b[200~" + payload + b"\x1b[201~")
    t.expect(b"[Pasted text #1")
    os.write(t.fd, b"\x1b[97;9u\x1b[120;9u")
    t.wait_for(lambda: capture.read_bytes().startswith(b"[Pasted text #1"), "cut paste marker")
    os.write(t.fd, b"\x1f\r")
    t.expect(b"Session continued.")
    assert requests[-1]["messages"][-1]["content"] == payload.decode()
    t.expect(b"gx> ")
    selection_session = t.status(2, True)
    t.close(terminate=True)
    t = Terminal(extra_env=copy_env)
    t.send(b"/copy")
    t.expect(b"No assistant reply to copy.")
    t.expect(b"gx> ")
    t.send(b"Show copy fixture.")
    t.expect("café".encode())
    t.expect(b"gx> ")
    t.send(b"/copy")
    t.expect(b"Copied to clipboard.")
    t.expect(b"gx> ")
    assert capture.read_bytes() == copy_fixture.encode()
    t.send(b"One more turn.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    t.close(terminate=True)
    t = Terminal(True, extra_env=copy_env)
    os.write(t.fd, b"/copy code_")
    t.expect(b"code_fmt_println_x")
    os.write(t.fd, b"\t\r")
    t.expect(b"Copied to clipboard.")
    t.expect(b"gx> ")
    assert capture.read_bytes() == b'fmt.Println("$x")\r\n'
    t.send(b"/copy missing_xyz")
    t.expect(b"Copy target not found.")
    t.expect(b"gx> ")
    # A target selected before a reply arrives must keep its original meaning.
    t.send(b"Hold the next copy reply.")
    try:
        t.wait_for(lambda: requests[-1]["messages"][-1]["content"] == "Hold the next copy reply.", "held copy reply")
        os.write(t.fd, b"/copy code_fmt")
        t.expect(b"code_fmt_println_x")
        os.write(t.fd, b"\t")
        t.expect(b"gx> /copy code_fmt_println_x")
    finally:
        release_copy_reply.set()
    t.expect(b"New reply.")
    t.expect(b"edit to refresh")
    os.write(t.fd, b"\r")
    t.expect(b"edit to refresh")
    assert capture.read_bytes() == b'fmt.Println("$x")\r\n'
    os.write(t.fd, b"\x7f")
    t.expect(b"code_fmt_println_x")
    os.write(t.fd, b"\r")
    t.expect(b"Copied to clipboard.")
    assert capture.read_bytes() == b'fmt.Println("$x")\r\n// new\r\n'
    working_helper = helper.read_text()
    helper.write_text('#!/bin/sh\ntouch "$GX_COPY_CAPTURE.failed"\nexit 1\n')
    t.send(b"/copy all")
    t.expect(b"Failed to copy to clipboard.")
    t.expect(b"gx> ")
    failure = Path(str(capture) + ".failed")
    failure.unlink()
    # Retry the copy after a failed cut. The helper must still receive the
    # selected character, and typing at the end must keep the original text.
    os.write(t.fd, b"keepXYZ\x1b[1;2D\x1b[120;9u")
    t.wait_for(failure.exists, "failed cut")
    helper.write_text(working_helper)
    os.write(t.fd, b"\x1b[99;9u")
    t.wait_for(lambda: capture.read_bytes() == b"Z", "selection preserved after failed cut")
    os.write(t.fd, b"\x1b[CQ\r")
    t.expect(b"Session continued.")
    assert requests[-1]["messages"][-1]["content"] == "keepXYZQ"
    t.expect(b"gx> ")
    t.close()

    # Open the all-workspaces picker from a different repository. The
    # shortcut preserves a draft and yields the keyboard to an open dialog.
    other = repo.parent / "super-r-workspace"
    other.mkdir()
    subprocess.run(["git", "init", "-q"], cwd=other, check=True)
    t = Terminal(extra_env=copy_env, workdir=other)
    try:
        os.write(t.fd, b"draft\x1b[114;9u")
        t.expect(b"Submit or clear the draft")
        t.expect(b"gx> draft")
        os.write(t.fd, b"\x15")
        t.send(b"/help")
        t.expect(b"tab category   enter open   esc close")
        os.write(t.fd, b"\x1b[114;9u\t")
        t.expect(b"[General]")
        os.write(t.fd, b"\x1b")
        t.expect(b"gx> ")
        os.write(t.fd, b"\x1b[27;9;114~")
        t.expect(b"All workspaces. Tab for current workspace")
        os.write(t.fd, b"\t")
        t.expect(b"Current workspace")
        t.expect(b"Resume [0/0]> ")
        os.write(t.fd, b"\x1b[114;9u")
        t.expect(b"All workspaces. Tab for current workspace")
        t.send("pre 🇺🇸".encode())
        t.expect_resumed(selection_session)
        t.expect("pre 🇺🇸 !e\u0301".encode())
    finally:
        t.close(terminate=True)

# /undo consumes only successful file operations from the open session.
undo_file = repo / "undo-fixture.txt"
undo_created = repo / "undo-created.txt"
undo_replaced = repo / "undo-replaced.txt"
undo_file.write_bytes(b"original without newline")
undo_file.chmod(0o751)
steps = [
    ("edit_file", {"path": undo_file.name, "old_string": "original", "new_string": "edited"}),
    ("write_file", {"path": undo_created.name, "content": "created"}),
    ("write_file", {"path": undo_replaced.name, "content": "replaced externally"}),
]
requests.clear()
t = Terminal(flags=("--mode", "full-access"))
t.send(b"Make the fixture edits.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert undo_file.read_bytes() == b"edited without newline" and undo_created.is_file()
undo_replaced.unlink()
undo_replaced.mkdir()
for message in [b"Could not undo ", b"Deleted ", b"Restored ", b"Nothing to undo."]:
    t.send(b"/undo")
    t.expect(message)
    t.expect(b"gx> ")
assert not undo_created.exists() and undo_file.read_bytes() == b"original without newline"
assert undo_file.stat().st_mode & 0o777 == 0o751
assert len(requests) == 4 and undo_replaced.is_dir()
requests.clear()
steps = [("write_file", {"path": undo_created.name, "content": "keep on resume"})]
t.send(b"Create the next fixture.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
t.close(terminate=True)
t = Terminal(True)
t.send(b"/undo")
t.expect(b"Nothing to undo.")
t.expect(b"gx> ")
assert undo_created.read_text() == "keep on resume"
t.close()

# A session approval for a nested external write includes every directory it
# creates. The next sibling write reuses that scope. Reading still asks.
def check_external_edit_scope():
    requests.clear()
    external = tmp / "external-edit-scope"
    external.mkdir()
    state = tmp / "external-edit-settings"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"session_titles":False, "permission":{"edit":"ask"}}))
    first, sibling = external / "new/sub/file.txt", external / "sibling.txt"
    steps[:] = [("write_file", {"path":str(first),"content":"first"}),
                ("write_file", {"path":str(sibling),"content":"second"}),
                ("read_file", {"path":str(sibling)})]
    t = Terminal(flags=("--ask",), extra_env={"GX_HOME":str(state)})
    t.send(b"Write the nested files and check the sibling.")
    t.expect(b"1  Apply once")
    os.write(t.fd, b"2\r")
    t.expect(b"[1] Yes")
    os.write(t.fd, b"n\r")
    t.expect(b"Session continued.")
    t.close()
    assert first.read_text() == "first" and sibling.read_text() == "second"
    results = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
    assert len(results) == 3 and "user_denied" in results[-1], results
check_external_edit_scope()

# A reveal approval for an unchanged file cannot authorize an overwrite when
# another writer changes it while the terminal is waiting for the answer.
def check_reveal_revalidation():
    requests.clear()
    state = tmp / "recheck-settings"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"permission":{"read":"ask"},"session_titles":False}))
    target = repo / "recheck-fixture.txt"
    target.write_text("original")
    steps[:] = [("write_file", {"path":target.name, "content":"original"})]
    t = Terminal(flags=("--ask",), extra_env={"GX_HOME":str(state)})
    t.send(b"Verify the current file through a write.")
    t.expect(b"1  Reveal once")
    target.write_text("another writer")
    os.write(t.fd,b"1\r")
    t.expect(b"1  Apply once")
    os.write(t.fd,b"n\r")
    t.expect(b"Session continued.")
    t.close()
    assert target.read_text() == "another writer"
    assert "user_denied" in requests[-1]["messages"][-1]["content"]
check_reveal_revalidation()

# File review starts at the diff tail. Affirmative decisions require the
# file identity and controls in a frame rendered at the current window size.
requests.clear()
review_lines = "".join(f"review-line-{i:03}\n" for i in range(80))
steps = [("write_file", {"path":"scrollable-review.txt", "content":review_lines})]
target = repo / "scrollable-review.txt"
t = Terminal(flags=("--ask",))
try:
    t.send(b"Write the long review fixture.")
    t.expect(b"\x1b[?1049h")
    t.expect(b"review-line-079")
    def first_review_row():
        t.expect(b"\x1b[?2026l")
        frame = t.output.rsplit(b"\x1b[2J",1)[1]
        plain = re.sub(rb"\x1b\[[0-9;]*m", b"", frame)
        return int(re.search(rb"\+review-line-(\d+)", plain)[1])
    tail = first_review_row()
    assert b"+review-line-079" in re.sub(rb"\x1b\[[0-9;]*m", b"", t.output.rsplit(b"\x1b[2J",1)[1])
    os.write(t.fd,b"\x1b[<64;4;4M")
    assert first_review_row() == tail-3
    os.write(t.fd,b"\x1b[5~")
    earlier = first_review_row()
    assert earlier < tail-3 and b"Apply this change?" not in t.output.rsplit(b"\x1b[2J",1)[1]
    os.write(t.fd,b"y\r")
    t.expect(b"\x1b[?2026l")
    assert not target.exists()
    os.write(t.fd,b"\x1b[6~\x1b[M\x61!!")
    t.expect(b"Apply this change?")
    t.expect(b"Esc cancel")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 6, 80, 0, 0))
    t.expect(b"Enlarge terminal")
    os.write(t.fd,b"y\r")
    t.expect(b"Enlarge terminal")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 100, 0, 0))
    t.expect(b"Apply this change?")
    assert not target.exists()
    t.send(b"y")
    t.expect(b"\x1b[?1049l")
    t.expect(b"Session continued.")
    assert target.read_text() == review_lines
finally:
    t.close(terminate=True)

# Long shell commands open at the first line, with decisions pinned while scrolling.
command_target = repo / "command-review-count"
script = "\n".join([f"# review-shell-{i:03}" for i in range(80)] +
                   ["echo ran >> command-review-count"])
for approve in (False, True):
    requests.clear()
    steps = [("shell", {"command":script})]
    t = Terminal(flags=("--ask",))
    try:
        t.send(b"Review the long shell script.")
        t.expect(b"\x1b[?1049h")
        t.expect(b"Would you like to run the following command?")
        t.expect(b"  $ # review-shell-000")
        t.expect(b"Esc cancel")
        os.write(t.fd,b"\x1b[<65;4;4M")
        t.expect(b"    # review-shell-003")
        t.expect(b"Esc cancel")
        fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 20, 80, 0, 0))
        t.expect(b"    # review-shell-003")
        for _ in range(10):
            os.write(t.fd,b"\x1b[6~")
            t.expect(b"Esc cancel")
        assert b"echo ran >> command-review-count" in t.output.rsplit(b"\x1b[2J",1)[1]
        assert not command_target.exists()
        os.write(t.fd,b"1" if approve else b"\x1b")
        t.expect(b"\x1b[?1049l")
        t.expect(b"Session continued." if approve else b"Interrupted.")
    finally:
        t.close(terminate=True)
    if approve:
        assert command_target.read_text() == "ran\n"
    else:
        assert not command_target.exists()

# Resizing can move a pending command between inline and full-screen review.
requests.clear()
steps = [("shell", {"command":"\n".join(["# resize review"] * 12 + ["pwd"])})]
t = Terminal(flags=("--ask",))
try:
    t.send(b"Review a command while resizing.")
    t.expect(b"Would you like to run the following command?")
    assert b"\x1b[?1049h" not in t.output
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 16, 40, 0, 0))
    t.expect(b"\x1b[?1049h")
    t.expect(b"Enter confirm")
    t.expect(b"Esc cancel")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 100, 0, 0))
    t.expect(b"\x1b[?1049l")
    t.expect(b"Would you like to run the following command?")
    t.send(b"n")
    t.expect(b"Session continued.")
    assert "user_denied" in requests[-1]["messages"][-1]["content"]
finally:
    t.close(terminate=True)

# A command decision applies once. The next command still needs its own decision.
inline_target = repo / "inline-command-count"
requests.clear()
steps = [("shell", {"command":"echo first >> inline-command-count"}),
         ("shell", {"command":"echo second >> inline-command-count"}),
         ("shell", {"command":"echo third >> inline-command-count"})]
t = Terminal(flags=("--ask",))
try:
    t.send(b"Review three short commands.")
    for label, keys, previous in [(b"first", b"1\r", ""), (b"second", b"3", "first\n"),
                                  (b"third", b"\r", "first\n")]:
        t.expect(b"Would you like to run the following command?")
        t.expect(b"  $ echo " + label)
        t.expect("❯ [1] Yes".encode())
        t.expect(b"Esc cancel")
        assert b"\x1b[?1049h" not in t.output
        assert (inline_target.read_text() if inline_target.exists() else "") == previous
        os.write(t.fd,keys)
    t.expect(b"Session continued.")
    assert inline_target.read_text() == "first\nthird\n"
    results = [m["content"] for m in requests[-1]["messages"] if m["role"]=="tool"]
    assert len(results)==3 and "user_denied" in results[1]
finally:
    t.close(terminate=True)

# Approval feedback follows all results in its batch and survives a restart.
requests.clear()
steps = [[("amend-first","shell",{"command":"echo first >> feedback-count"}),
          ("amend-second","shell",{"command":"echo second >> feedback-count"})]]
approval_home = {"GX_HOME": str(tmp / "approval-feedback-home")}
t = Terminal(flags=("--ask",), extra_env=approval_home)
try:
    t.send(b"Review the two commands with feedback.")
    t.expect(b"  $ echo first")
    os.write(t.fd,b"\t")
    t.expect(b"and tell gx what to do next")
    os.write(t.fd,b"Explain 1 result!\x02\x04.\r")
    t.expect(b"  $ echo second")
    os.write(t.fd,b"\tDiscard this draft.\x1b[A\t")
    t.expect(b"and tell gx what to do differently")
    os.write(t.fd,b"\x1b[200~Keep\tthe\r\noriginal.\x1b[201~")
    t.expect(b"No, Keep the original.\x1b[7m \x1b[27m")
    os.write(t.fd,b"\x02")
    t.expect(b"No, Keep the original\x1b[7m.\x1b[27m")
    os.write(t.fd,b"\x05"+b"x"*150+b"tail")
    t.expect(b"tail\x1b[7m \x1b[27m")
    os.write(t.fd,b"\x01"+b"\x06"*len("Keep the original.")+b"\x0b")
    t.expect(b"No, Keep the original.\x1b[7m \x1b[27m")
    assert len(requests)==1
    os.write(t.fd,b"\x19\r")
    t.expect("┋ Explain 1 result.".encode())
    t.expect("┋ Keep the original.".encode())
    t.expect(b"Session continued.")
    assert (repo/"feedback-count").read_text()=="first\n"
    t.expect(b"gx> ")
finally:
    t.close()
def check_feedback_batch(messages):
    start = next(i for i,m in enumerate(messages) if m.get("tool_call_id")=="amend-first")
    batch = messages[start:start+4]
    assert [m["role"] for m in batch]==["tool","tool","user","user"],batch
    assert batch[1]["tool_call_id"]=="amend-second" and "user_denied" in batch[1]["content"]
    assert [m["content"] for m in batch[2:]]==["Explain 1 result.","Keep the original."]
check_feedback_batch(requests[-1]["messages"])
requests.clear()
steps = []
t = Terminal(pick=True, first_output=b"Resume [1/1]> ", extra_env=approval_home)
try:
    t.send(b"")
    t.expect("• Opening…".encode())
    t.expect(b"gx> ")
    t.send(b"Recall the approval feedback.")
    t.expect(b"Session continued.")
    check_feedback_batch(requests[-1]["messages"])
    assert (repo/"feedback-count").read_text()=="first\n"
finally:
    t.close()

# The OSC permission choices and the interactive menu share their numbering.
# Enter confirms the highlighted choice. A digit chooses immediately.
menu_home = tmp / "approval-prompt-theme"
(menu_home / "themes").mkdir(parents=True)
(menu_home / "themes" / "prompt.json").write_text(json.dumps({"colors":{
    "diff_added_marker":"#987654","diff_added":"#456789",
    "tag":"#123456","dim":"#6789ab","selected_completion":"#abcdef","user_card_marker":"#4060a0"}}))
prompt_env = {"GX_HOME":str(menu_home),"GX_THEME":"prompt","NO_COLOR":"",
              "COLORTERM":"truecolor","TERM":"xterm-256color"}
t = Terminal(flags=("--ask",),extra_env=prompt_env)
for filename, keys, allowed in (("default-approved.txt", b"\r", True),
                                ("arrow-denied.txt", b"\x1b[C\x1b[C\r", False),
                                ("number-approved.txt", b"1", True),
                                ("enter-only.txt", b"\x0a\x1b[106;5u\x1b[27;5;106~1\r", True)):
    requests.clear()
    steps = [("write_file", {"path":filename,"content":"confirmed"})]
    t.send(b"Write the fixture.")
    t.expect("\x1b[38;2;64;96;160m┃\x1b[39m \x1b[1mWrite the fixture.".encode())
    t.expect(b"\x1b[38;2;152;118;84m+\x1b[39m\x1b[38;2;69;103;137mconfirmed")
    t.expect(b"Apply this change?")
    t.expect("\x1b[38;2;18;52;86m❯ 1  Apply once".encode())
    t.expect(b"\x1b[38;2;103;137;171m  3  Don't apply")
    os.write(t.fd, keys)
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert (repo / filename).exists() == allowed
requests.clear()
steps = [("ask_user_question", {"questions": [{"question":"Which format?", "options":[
    {"label":"Short","description":"Keep **this** brief."},{"label":"Long"}]}]})]
t.send(b"Choose a format.")
t.expect("\x1b[38;2;171;205;239m❯ [1] Short".encode())
t.expect(b"\x1b[39m"+b" "*26+b"\x1b[38;2;103;137;171mKeep \x1b[1mthis\x1b[0m\x1b[38;2;103;137;171m brief.")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 12, 40, 0, 0))
t.expect("\x1b[38;2;171;205;239m❯ [1] Short".encode())
t.expect(b"\x1b[39m\r\n      \x1b[38;2;103;137;171mKeep \x1b[1mthis\x1b[0m\x1b[38;2;103;137;171m brief.")
os.write(t.fd,b"\x0a\x0b\x1b[106;5u\x1b[107;5u\x1b[B")
t.expect("\x1b[38;2;171;205;239m❯ [2] Long".encode())
os.write(t.fd,b"\r")
t.expect(b"Session continued.")
assert json.loads(requests[-1]["messages"][-1]["content"])[0]["answer"] == "Long"
t.close()
steps = []
requests.clear()

# An approval is cancelled by one Escape. The next turn remains usable.
for esc in (b"\x1b", b"\x1b[27u"):
    steps = [("write_file", {"path": "escape-cancel.txt", "content": "unexpected"})]
    requests.clear()
    t = Terminal(flags=("--mode", "ask"))
    t.send(b"Write the file after approval.")
    t.expect(b"Apply this change?")
    os.write(t.fd, esc)
    t.expect(b"Interrupted.")
    t.expect(b"gx> ")
    assert not (repo / "escape-cancel.txt").exists() and len(requests) == 1
    t.send(b"Continue after cancellation.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    t.close()

# A fresh session command cancels a live provider request and redraws the banner.
for command in ("/new", "/clear", "/reset"):
    prompt = "Hold the current turn for " + command
    held, release = threading.Event(), threading.Event()
    suspended_requests[prompt] = held, release
    fresh = Terminal()
    try:
        previous = fresh.status(0, False)
        fresh.send(prompt.encode())
        fresh.wait_for(held.is_set, "provider received the request")
        fresh.send(command.encode())
        fresh.expect(b"\x1b[2J\x1b[H")
        fresh.expect(b"/help for commands")
        fresh.expect(b"Started a new session.")
        fresh.expect(b"gx> ")
        assert fresh.status(0, False) != previous
        saved = subprocess.run([binary, "session", previous, "--tail", "1", "--json"],
                               cwd=repo, env=dict(os.environ, GX_HOME=str(repo.parent / "state")),
                               capture_output=True, check=True)
        assert json.loads(saved.stdout)["history"][-1]["kind"] == "interrupted"
    finally:
        release.set()
        del suspended_requests[prompt]
        fresh.close(terminate=True)

# During a live request the first Escape arms a one-second window. Typing
# or expiry disarms it. A key release leaves it armed and the draft survives.
steps = []
requests.clear()
prompt = "Wait for the Escape interrupt fixture."
held, release = threading.Event(), threading.Event()
suspended_requests[prompt] = held, release
interrupt_home = tmp / "interrupt-hook-profile"
interrupt_home.mkdir()
interrupt_env = {"GX_HOME": str(interrupt_home), "AI_AGENT": ""}
(interrupt_home / "settings.json").write_text(json.dumps({"experimental": {"hooks": True}}))
(interrupt_home / "hooks.json").write_text(json.dumps({"hooks": {"Interrupt": [{"hooks": [
    {"type": "command", "command": 'cat >> "$GX_HOME/interrupts"; echo >> "$GX_HOME/interrupts"'}
]}]}}))
subprocess.run([binary, "hook", "trust"], cwd=repo, env=dict(os.environ, **interrupt_env),
               capture_output=True, check=True)
t = Terminal(extra_env=interrupt_env)
try:
    t.send(prompt.encode())
    t.wait_for(held.is_set, "provider received the request")
    os.write(t.fd, b"\x1b")
    t.expect(b"esc again to interrupt")
    time.sleep(1.1)
    os.write(t.fd, b"\x1b[27u")
    t.expect(b"esc again to interrupt")
    os.write(t.fd, b"pending draft")
    t.expect(b"gx> pending draft")
    os.write(t.fd, b"\x1b[27;129:1u")
    t.expect(b"esc again to interrupt")
    os.write(t.fd, b"\x1b[27;1:3u\x1b[27u")
    t.expect(b"Interrupted.")
    t.expect(b"gx> pending draft")
finally:
    release.set()
    del suspended_requests[prompt]
t.close(terminate=True)
interrupt_event, = [json.loads(line) for line in (interrupt_home / "interrupts").read_text().splitlines()]
assert interrupt_event == {"session_id": interrupt_event["session_id"], "transcript_path": None,
                           "cwd": str(repo), "permission_mode": "ask", "hook_event_name": "Interrupt",
                           "fx_surface": "interactive", "fx_turn_id": 1}
assert interrupt_event["session_id"]

# A setting check runs beside the composer. A second request cannot replace it.
mode_home = tmp / "permission-mode-hooks"
mode_home.mkdir()
mode_env = {"GX_HOME": str(mode_home), "AI_AGENT": ""}
(mode_home / "settings.json").write_text('{"experimental":{"hooks":true}}')
gate_command = ('cat >> "$GX_HOME/events"; echo >> "$GX_HOME/events"; '
                'while ! test -f "$GX_HOME/release"; do sleep .05; done; '
                'if test -f "$GX_HOME/deny"; then echo locked >&2; exit 2; fi')
(mode_home / "hooks.json").write_text(json.dumps({"hooks": {"ConfigChange": [
    {"hooks": [{"type": "command", "command": gate_command}]}
]}}))
subprocess.run([binary, "hook", "trust"], cwd=repo, env=dict(os.environ, **mode_env),
               capture_output=True, check=True)
t = Terminal(flags=("--ask",), extra_env=mode_env)
os.write(t.fd, b"\x1b[Z")
t.expect(b"Checking hooks for the permission mode")
os.write(t.fd, b"draft survives")
t.expect(b"gx> draft survives")
os.write(t.fd, b"\x1b[Z")
t.expect(b"A hook check is still running")
(mode_home / "release").touch()
t.expect(b"Permission mode: auto (saved)")
t.expect(b"gx> draft survives")
assert (mode_home / "permission-mode").read_text().strip() == "auto"
(mode_home / "deny").touch()
os.write(t.fd, b"\x1b[Z")
t.expect(b"A hook refused this setting change: locked")
assert (mode_home / "permission-mode").read_text().strip() == "auto"
(mode_home / "release").unlink()
os.write(t.fd, b"\x1b[Z")
t.expect(b"Checking hooks for the permission mode")
for _ in range(500):
    if len((mode_home / "events").read_text().splitlines()) == 3:
        break
    time.sleep(.01)
os.write(t.fd, b"\x1b[27u")
t.expect(b"esc again to interrupt")
os.write(t.fd, b"\x1b[27u")
t.expect(b"The permission mode change was cancelled")
t.expect(b"gx> draft survives")
assert (mode_home / "permission-mode").read_text().strip() == "auto"
events = [json.loads(line) for line in (mode_home / "events").read_text().splitlines()]
assert [(ev["old_value"], ev["new_value"]) for ev in events] == [
    ("ask", "auto"), ("auto", "full-access"), ("auto", "full-access")]
assert all(ev["source"] == "permissions" and ev["key"] == "permission_mode" for ev in events)
t.close(terminate=True)

# Direct effort selection uses the same check before changing the session.
(mode_home / "release").touch()
t = Terminal(flags=("--ask",), extra_env=mode_env)
t.send(b"/effort high")
t.expect(b"A hook refused this setting change: locked")
effort_event = json.loads((mode_home / "events").read_text().splitlines()[-1])
assert (effort_event["source"], effort_event["key"], effort_event["new_value"]) == ("effort", "effort", "high")
(mode_home / "deny").unlink()
t.send(b"/effort high")
t.expect(b"Reasoning effort: high")
t.close(terminate=True)

# A status-line hook sees the same key from the settings panel and the command.
t = Terminal(flags=("--ask",), extra_env=mode_env)
(mode_home / "deny").touch()
t.send(b"/settings")
t.expect(b"Settings   [All]")
os.write(t.fd, b"Status line workspace\x1b[C")
t.expect(b"A hook refused this setting change: locked")
os.write(t.fd, b"\x1b")
t.expect(b"gx> ")
(mode_home / "deny").unlink()
t.send(b"/statusline workspace")
t.expect(b"statusline: workspace: on")
status_events = [json.loads(line) for line in (mode_home / "events").read_text().splitlines()[-2:]]
assert all((e["source"], e["key"], e["old_value"], e["new_value"]) ==
           ("settings", "statusline_workspace", "off", "on") for e in status_events)
t.close(terminate=True)

# Refusing a settings row keeps its value; approving the retry updates the row.
t = Terminal(flags=("--ask",), extra_env=mode_env)
for label, key in [(b"Message background", "message_background"),
                   (b"Slash menu categories", "slash_menu_categories"),
                   (b"Collapse tool calls", "collapse_tool_calls"),
                   (b"Session titles", "session_titles"),
                   (b"Rex session names", "rex_session_rename"),
                   (b"Prompt history", "prompt_history")]:
    t.send(b"/settings")
    t.expect(b"Settings   [All]")
    (mode_home / "deny").touch()
    os.write(t.fd, label + b"\x1b[C")
    t.expect(b"A hook refused this setting change: locked")
    refused = json.loads((mode_home / "events").read_text().splitlines()[-1])
    assert (refused["source"], refused["key"]) == ("settings", key)
    (mode_home / "deny").unlink()
    os.write(t.fd, b"\x1b[C")
    t.expect(b"> " + label.ljust(23) + b" " + refused["new_value"].encode())
    approved = json.loads((mode_home / "events").read_text().splitlines()[-1])
    assert all(approved[k] == refused[k] for k in ("source", "key", "old_value", "new_value"))
    os.write(t.fd, b"\x1b")
    t.expect(b"gx> ")
t.close(terminate=True)

# Slash results keep command categories and each skill's origin in a separate
# column. Hiding it preserves both duplicate choices and their source binding.
menu_home = tmp / "slash-metadata-profile"
menu_home.mkdir()
(menu_home / "settings.json").write_text(json.dumps({
    "slash_menu_categories": False, "workspaces": {str(repo): {"slash_menu_categories": True}}
}))
(menu_home / "themes").mkdir()
(menu_home / "themes/selector.json").write_text('{"colors":{"user_card_accent":"#123456","tag":"#345678"}}')
menu_env = {"GX_HOME": str(menu_home), "GX_THEME": "selector", "TERM":"xterm-256color",
            "COLORTERM":"truecolor", "NO_COLOR":""}
for folder, first, body in [
    (repo / ".gx/skills", "local selector", "body of workspace selection"),
    (menu_home / "skills", "managed selector", "body of managed selection")]:
    skill_dir = folder / "parity-selector"
    skill_dir.mkdir(parents=True)
    (skill_dir / "SKILL.md").write_text("---\nname: parity-selector\ndescription: |\n  " + first +
        "\n  additional description line\n---\n" + body + "\n")
def slash_preview(t, query, label, metadata, shown):
    start = len(t.output)
    os.write(t.fd, query)
    t.expect(label)
    t.expect(b"gx> " + query)
    pane = t.output[start:]
    assert (metadata in pane) == shown, pane[-2000:]
    assert b"additional description line" not in pane, pane[-2000:]
t = Terminal(extra_env=menu_env)
slash_preview(t,b"/model",b"Pick a model or switch directly",b"Model",True)
os.write(t.fd,b"\x15")
slash_preview(t,b"/parity-selector",b"managed selector",b"global .gx",True)
assert b"workspace .gx" in t.output
os.write(t.fd,b"\x15")
t.send(b"/settings")
t.expect(b"Settings   [All]")
os.write(t.fd,b"Slash menu categories\x1b[D")
t.expect(b"> Slash menu categories   off")
menu_settings = json.loads((menu_home / "settings.json").read_text())
assert menu_settings["slash_menu_categories"] is False and str(repo) not in menu_settings["workspaces"]
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
t.close(terminate=True)
t = Terminal(extra_env=menu_env)
slash_preview(t,b"/model",b"Pick a model or switch directly",b"Model",False)
os.write(t.fd,b"\x15")
slash_preview(t,b"/parity-selector",b"managed selector",b"global .gx",False)
os.write(t.fd,b"\x1b[B\t")
draft_skill = b"\x1b[38;2;52;86;120mparity-selector\x1b[39m "
t.expect(b"gx> " + draft_skill)
os.write(t.fd,b"\x1b[D\x1b[Dsee ")
t.expect(b"gx> see " + draft_skill + b"\x1b[16D")
os.write(t.fd,b"\x05")
t.send(b"inspect selection; literal $parity-selector now")
accented = b"\x1b[38;2;18;52;86mparity-selector\x1b[39m\x1b[1m inspect selection; literal $parity-selector now"
t.expect(accented)
t.expect(b"Session continued.")
t.expect(b"gx> ")
request = json.dumps(requests[-1])
assert "body of workspace selection" in request and "body of managed selection" not in request
t.close(terminate=True)
assert "see $parity-selector inspect selection; literal $parity-selector now" in request and "SkillSpans" not in request
shutil.rmtree(repo / ".gx/skills/parity-selector")
t = Terminal(resume=True, extra_env=menu_env, first_output=accented)
t.expect(b"gx> ")
os.write(t.fd,b"\x0f")
t.expect(b"Full transcript")
t.expect(accented)
t.close(terminate=True)
requests.clear()

# A submitted prompt uses the OSC 11 background, including after session replay.
bg_home = tmp / "message-background-profile"
bg_home.mkdir()
(bg_home / "settings.json").write_text(json.dumps({"message_background": False, "workspaces": {str(repo): {"message_background": True}}}))
bg_env = {"GX_HOME": str(bg_home), "GX_THEME": "fx", "NO_COLOR": "",
          "TERM": "xterm-256color", "COLORTERM": "truecolor"}
for resumed in (False, True):
    t = Terminal(resume=resumed, extra_env=bg_env, first_output=b"\x1b]11;?")
    os.write(t.fd, b"\x1b]11;rgb:14/50/8c\x07")
    if not resumed:
        t.expect(b"gx> ")
        t.send(b"check prompt fill")
    card = b"\x1b[38;5;255m" + "┃".encode() + b"\x1b[39m\x1b[48;2;38;94;149m \x1b[1mcheck prompt fill"
    t.expect(card)
    if not resumed:
        t.expect(b"Session continued.")
    t.expect(b"gx> ")
    os.write(t.fd,b"\x0f")
    t.expect(b"Full transcript")
    t.expect(card)
    t.close(terminate=True)
requests.clear()

# Live reports update the color of existing cards and preserve the composer.
# An older sample must not win when another notification arrives mid-query.
t = Terminal(extra_env=bg_env, first_output=b"\x1b]11;?")
os.write(t.fd, b"\x1b]11;rgb:00/00/00\x07")
t.expect(b"\x1b[?2031h\x1b[?996n")
t.send(b"live theme card")
t.expect(b"\x1b[48;2;20;20;20m \x1b[1mlive theme card")
t.expect(b"Session continued.")
os.write(t.fd, b"draft\x1b[?997;1n")
t.expect(b"\x1b[c")
os.write(t.fd, b"\x1b[?1;2c")
t.expect(b"\x1b]11;?\x1b\\\x1b[c")
os.write(t.fd, b"\x1b[?997;2n\x1b]11;rgb:11/11/11\x07\x1b[?1;2c")
t.expect(b"\x1b[c")
os.write(t.fd, b"\x1b[?1;2c")
t.expect(b"\x1b]11;?\x1b\\\x1b[c")
os.write(t.fd, b"\x1b]11;rgb:ff/ff/ff\x07\x1b[?1;2c")
t.expect(b"\x1b[48;2;242;242;242m \x1b[1mlive theme card")
t.expect(b"draft")
os.write(t.fd, b"\x0f")
t.expect(b"Full transcript")
os.write(t.fd, b"\x1b[?997;1n")
t.expect(b"\x1b[c")
# With no reply to the query, the reported scheme supplies the fallback.
t.expect(b"\x1b[48;5;236m\x1b[38;5;255m \x1b[1mlive theme card")
os.write(t.fd, b"\x1b")
t.expect(b"draft")
os.write(t.fd, b"\x15")
t.send(b"/quit")
t.expect(b"\x1b[?2031l")
t.close(finished=True)
requests.clear()

# The terminal can change color while the shell owns it. Repaint existing
# prompt cards on fg and retain keystrokes preceding the OSC reply.
t = Terminal(job_shell=True, extra_env=bg_env, first_output=b"\x1b]11;?")
os.write(t.fd, b"\x1b]11;rgb:00/00/00\x07")
t.expect(b"gx> ")
t.send(b"repaint after fg")
t.expect(b"\x1b[48;2;20;20;20m \x1b[1mrepaint after fg")
t.expect(b"Session continued.")
t.expect(b"state=done:app=gx")
os.write(t.fd, b"\x1a")
t.expect(b"gx-job-shell> ")
t.send(b"fg")
t.expect(b"\x1b]11;?")
os.write(t.fd, b"draft\x1b]11;rgb:ff/ff/ff\x1b\\")
t.expect(b"\x1b[48;2;242;242;242m \x1b[1mrepaint after fg")
t.expect(b"draft")
os.write(t.fd, b"\x15")
t.send(b"/quit")
t.expect(b"gx-job-shell> ")
t.send(b"exit")
t.close(finished=True)
requests.clear()

# Sound preferences take effect in the current terminal and survive a restart.
# A custom pair can change even when the level label seen by the hook stays "off".
sound_home = tmp / "sound-profile"
sound_home.mkdir()
sound_file = sound_home / "settings.json"
sound_file.write_text(json.dumps({"experimental":{"hooks":True},
                                 "sound":{"turn_end":False,"attention_required":True}}))
sound_env = {"GX_HOME":str(sound_home),"GX_SOUND":"","AI_AGENT":""}
(sound_home / "hooks.json").write_text((mode_home / "hooks.json").read_text())
(sound_home / "release").touch()
(sound_home / "deny").touch()
subprocess.run([binary, "hook", "trust"], cwd=repo, env=dict(os.environ, **sound_env),
               capture_output=True, check=True)
def sound_config(*args, env=sound_env):
    reply = subprocess.run([binary, "config", *args, "--json"], cwd=repo,
                           env=dict(os.environ, **env), capture_output=True, check=True)
    return json.loads(reply.stdout)
initial = {e["key"]: (e["value"],e["origin"]) for e in sound_config("get","sound")["entries"]}
assert initial == {"sound.max":(False,"default"), "sound.turn_end":(False,"global"),
                   "sound.attention_required":(True,"global")}
assert sound_config("set","sound.max","true")["changed"]
assert sound_config("unset","sound.max")["changed"]
from_env = sound_config("get","sound",env=dict(sound_env,GX_SOUND=" MAX "))["entries"]
assert len(from_env) == 3 and all(e["origin"]=="env" and e["value"] for e in from_env)
requests.clear()
prior_steps = steps
(repo / "sound-test.txt").write_text("attention")
steps = [("read_file", {"path": "sound-test.txt"})]
t = Terminal(flags=("--ask",), extra_env=sound_env)
start = len(t.output)
t.send(b"Read the file after approval.")
t.expect(b"Allow? [y/N]")
assert t.output[start:].count(b"\a") == 1
os.write(t.fd,b"n\r")
t.expect(b"Session continued.")
t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
assert t.output[start:].count(b"\a") == 1
t.close(terminate=True)
steps = prior_steps
requests.clear()
t = Terminal(extra_env=sound_env)
t.send(b"/sound off")
t.expect(b"A hook refused this setting change: locked")
event = json.loads((sound_home / "events").read_text().strip())
assert (event["source"], event["key"], event["old_value"], event["new_value"]) == ("settings","sound_level","off","off")
assert json.loads(sound_file.read_text())["sound"]["attention_required"]
(sound_home / "deny").unlink()
t.send(b"/settings")
t.expect(b"Settings   [All]")
os.write(t.fd,b"Sound level")
t.expect(b"> Sound level             custom")
os.write(t.fd,b"\x1b[C")
t.expect(b"> Sound level             on")
os.write(t.fd,b"\x1b[C")
t.expect(b"> Sound level             max")
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
assert json.loads(sound_file.read_text())["sound"] == {"turn_end":True,"attention_required":True,"max":True}
t.close(terminate=True)
t = Terminal(extra_env=sound_env)
if sys.platform != "darwin":
    assert b"\a" in t.output
    start = len(t.output)
    t.send(b"Check completion sound.")
    t.expect(b"Session continued.")
    t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
    assert t.output[start:].count(b"\a") == 1
t.send(b"/sound")
t.expect(b"sound: off")
count = len((sound_home / "events").read_text().splitlines())
t.send(b"/sound off")
t.expect(b"sound: off")
assert len((sound_home / "events").read_text().splitlines()) == count
start = len(t.output)
t.send(b"Check silent completion.")
t.expect(b"Session continued.")
t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
assert b"\a" not in t.output[start:]
t.close(terminate=True)

# The picker and the typed command use the same model checks. A post-switch
# hook observes the committed choice and supplies context for just one turn.
switch_catalog = chat_catalog
chat_catalog = [{"id": "local-chat"}]
switch_home = tmp / "model-switch-hooks"
switch_home.mkdir()
switch_env = {"GX_HOME": str(switch_home), "AI_AGENT": ""}
(switch_home / "settings.json").write_text('{"experimental":{"hooks":true},"session_titles":false}')
post_output = json.dumps({"systemMessage":"switch observed","hookSpecificOutput":{
    "hookEventName":"PostModelSwitch","additionalContext":"one-turn switch note" + "é"*10000}})
(switch_home / "post-output").write_text(post_output)
(switch_home / "hooks.json").write_text(json.dumps({"hooks":{
    "PreModelSwitch":[{"hooks":[{"type":"command","command":gate_command}]}],
    "PostModelSwitch":[{"hooks":[{"type":"command","command":
        'cat >> "$GX_HOME/events"; echo >> "$GX_HOME/events"; cat "$GX_HOME/post-output"'}]}]}}))
subprocess.run([binary, "hook", "trust"], cwd=repo, env=dict(os.environ, **switch_env),
               capture_output=True, check=True)
(switch_home / "release").touch()
(switch_home / "deny").touch()
t = Terminal(extra_env=switch_env)
t.send(b"/model local-chat")
t.expect(b"A hook refused the model change: locked")
def switch_turn(prompt, selected, has_note):
    t.send(prompt)
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert requests[-1]["model"] == selected
    assert ("one-turn switch note" in json.dumps(requests[-1])) == has_note
switch_turn(b"After refusal.", "fixture", False)
(switch_home / "deny").unlink()
t.send(b"/model")
t.expect(b"Model [1/1]> ")
t.send(b"local-chat")
t.expect(b"Model: local-chat")
t.expect(b"the added context was cut to 10000 characters")
switch_turn(b"After switching.", "local-chat", True)
switch_turn(b"One more turn.", "local-chat", False)
t.send(b"/model local-chat")
t.expect(b"Model: local-chat")
events = [json.loads(line) for line in (switch_home / "events").read_text().splitlines()]
assert [e["hook_event_name"] for e in events] == ["PreModelSwitch", "PreModelSwitch", "PostModelSwitch"]
assert all((e["old_model"], e["new_model"], e["fx_surface"], e["permission_mode"]) ==
           ("fixture", "local-chat", "interactive", "") for e in events)
chat_catalog = switch_catalog
t.close(terminate=True)

# A compound choice checks effort, speed, then model without a partial commit.
condition = ('payload=$(cat); echo "$payload" >> "$GX_HOME/compound-events"; '
             'if test -f "$GX_HOME/block" && echo "$payload" | grep -Fq "$(cat "$GX_HOME/block")"; '
             'then echo choice-locked >&2; exit 2; fi')
(switch_home / "hooks.json").write_text(json.dumps({"hooks":{
    name: [{"hooks":[{"type":"command","command":condition}]}]
    for name in ("ConfigChange", "PreModelSwitch", "PostModelSwitch")}}))
subprocess.run([binary, "hook", "trust"], cwd=repo, env=dict(os.environ, **switch_env),
               capture_output=True, check=True)
t = Terminal(model="gpt-5.6-luna", extra_env=dict(switch_env, GX_PROVIDER="codex"))
for block, sequence in [('effort', ['effort']), ('fast_mode', ['effort', 'fast_mode']),
                        ('PreModelSwitch', ['effort', 'fast_mode', 'PreModelSwitch']),
                        ('', ['effort', 'fast_mode', 'PreModelSwitch', 'PostModelSwitch'])]:
    (switch_home / "block").write_text(block or "never-block")
    (switch_home / "compound-events").write_text("")
    t.send(b"/model fixture high fast")
    if block:
        t.expect(b"choice-locked")
    else:
        t.expect(b"Model: fixture")
    for _ in range(200):
        raw_events = (switch_home / "compound-events").read_text().splitlines()
        if len(raw_events) == len(sequence):
            break
        time.sleep(.01)
    switch_events = [json.loads(line) for line in raw_events]
    assert [e.get("key", e["hook_event_name"]) for e in switch_events] == sequence
    t.send(b"Check compound selection.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert requests[-1]["model"] == ("gpt-5.6-luna" if block else "fixture")
    assert (requests[-1].get("service_tier") == "priority") == (not block)
    assert (requests[-1].get("reasoning", {}).get("effort") == "high") == (not block)
t.close(terminate=True)

# At idle the same gesture clears the draft. An intervening Meta chord
# cancels the first press, and neither the clear nor the chord submits text.
t = Terminal()
os.write(t.fd, b"old draft\x1b[27u")
t.expect(b"esc again to clear")
os.write(t.fd, b"\x1bj\x1b[27u")
t.expect(b"esc again to clear")
os.write(t.fd, b"\x1b[27u")
t.expect(b"gx> ")
os.write(t.fd, b"replacement\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "replacement"
requests.clear()
t.close()

# Modified arrows and Meta-b/f move over words within a draft.
t = Terminal()
os.write(t.fd, "héllo.a_b tail".encode())
os.write(t.fd, b"\x1b[1;5Dnow \x1bb\x1bb\x1bf!\x1b[1;3C?")
os.write(t.fd, b"\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "héllo.a_b! now? tail"
t.close()

# Shift+Arrow replaces the highlighted graphemes. Command+A replaces the draft.
t = Terminal()
os.write(t.fd, b"alpha\x1b[D\x1b[1;2D\x1b[1;2D")
t.expect(b"\x1b[7mph\x1b[27m")
os.write(t.fd, b"X\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "alXa"
os.write(t.fd, b"alpha beta\x1b[1;9D(\x1b[1;9C)\x1b[1;4DX\x1b[97;9uY\x1b[122;9u\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "(alpha X"
t.close()

# Navigate a multiline draft and replace selections spanning paragraph boundaries.
t = Terminal()
os.write(t.fd, b"\x1b[200~one\nline\n \t\ntwo\nthree\x1b[201~")
t.expect(b"three")
os.write(t.fd, b"\x1b[1;9A>\x1b[1;3B\x1b[57353;10uEND\x1b[1;9A\x1b[1;4BX\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "XEND"
t.close()

# The same logical-line cut works through raw, enhanced, and Command shortcuts.
t = Terminal()
for cut, expected in [
    (b"\x15", "alpha\nright\ngamma"), (b"\x1b[117;5u", "alpha\nright\ngamma"),
    (b"\x1b[127;9u", "alpha\nright\ngamma"), (b"\x0b", "alpha\nleftMID\ngamma"),
    (b"\x1b[107;5u", "alpha\nleftMID\ngamma"), (b"\x1b[3;9~", "alpha\nleftMID\ngamma"),
]:
    os.write(t.fd, b"\x1b[200~alpha\nleftMIDright\ngamma\x1b[201~")
    t.expect(b"gamma")
    os.write(t.fd, b"\x1b[D" * 11 + cut + b"\r")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert requests.pop()["messages"][-1]["content"] == expected
t.close()

# Backward deletion consumes the previous word. Forward deletion consumes
# the current word and its following separators, and keeps the next word.
t = Terminal()
os.write(t.fd, "keep.é_one-- tail".encode())
os.write(t.fd, b"\x1bb\x1b\x7fnew_word  \x1bb\x1bd")
os.write(t.fd, b"\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "keep.tail"
t.close()

# Ctrl+Y repeats the last nonempty cut until a session switch.
t = Terminal()
os.write(t.fd, b"test one two\x17\x17\x19\x19done\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "test one one done"
t.send(b"/new")
t.expect(b"Started a new session.")
t.expect(b"gx> ")
os.write(t.fd, b"\x19fresh prompt\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "fresh prompt"
t.close()

# Undo and redo operate on the draft, including a cut in the middle.
t = Terminal()
os.write(t.fd, b"keep wrong tail\x1bb\x17")
t.expect(b"gx> keep tail")
os.write(t.fd, b"\x1f")
t.expect(b"gx> keep wrong tail")
os.write(t.fd, b"\x1b[122;10uright \r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "keep right tail"
os.write(t.fd, b"draftX\x1b[27;9;122~Y\x1b[27;10;122~\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "draftY"
os.write(t.fd, b"keep\x1b[200~ pasted\ntext\x1b[201~")
t.expect(b"keep pasted\r\n")
t.expect(b" text")
os.write(t.fd, b"\x1f\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "keep"
t.close()

# Pasting code preserves indentation and boundary whitespace. The terminal
# normalizes CRLF once and restores exactly the same draft across launches.
paste_home = {"GX_HOME": str(tmp / "paste-state")}
source = b"    if ready:\r\n\tcall()\r\n\r\n"
expected = source.replace(b"\r\n", b"\n").decode()
t = Terminal(extra_env=paste_home)
os.write(t.fd, b"\x1b[200~" + source + b"\x1b[201~/quit\r")
t.expect(b"Input that arrived right after the paste was ignored.")
t.expect(b"call()")
os.write(t.fd, b"\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == expected
t.expect(b"gx> ")
os.write(t.fd, b"\x04")
t.close(finished=True)
t = Terminal(extra_env=paste_home)
os.write(t.fd, b"\x1b[A")
t.expect(b"call()")
os.write(t.fd, b"\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == expected
t.expect(b"gx> ")
os.write(t.fd, b"\x1b[200~FIRST\nSECOND\nTHIRD\x1b[201~")
t.expect(b"THIRD")
os.write(t.fd, b"\x1b[A\x01HOME_\x05_END\x0b\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "FIRST\nHOME_SECOND_ENDTHIRD"
t.close()

# A resize reflows a pending prompt. Moving up inserts at the matching cell
# of the previous visual row while the model receives one logical line.
t = Terminal(extra_env=dict(paste_home, NO_COLOR="1"))
phrase = b"alpha bravo charlie delta echo foxtrot golf hotel india juliet"
os.write(t.fd, phrase)
t.expect(phrase)
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 16, 32, 0, 0))
t.expect("┃ foxtrot golf hotel india \r\n┃ juliet".encode())
os.write(t.fd,b"\x1b[AX\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == phrase.decode().replace("foxtrot","foxtroXt")
t.expect(b"gx> ")
t.close()

# Registered large pastes move and edit as one block. A typed copy of
# the exact same label remains ordinary text when the model receives it.
t = Terminal(extra_env=paste_home)
large = ("界" * 1000 + "\nlast\n").encode()
label = b"[Pasted text #1, 2 lines]"
os.write(t.fd, b"\x1b[200~" + large + b"\x1b[201~")
t.expect(label)
assert large[:90] not in t.output
os.write(t.fd, b"\x1b[Dhead \x1b[C tail " + label + b"\r")
t.expect(b"Session continued.")
expected = "head " + large.decode() + " tail " + label.decode()
assert requests.pop()["messages"][-1]["content"] == expected
t.expect(b"gx> ")
os.write(t.fd, b"\x1b[A")
t.expect(b"gx> head " + label)
os.write(t.fd, b"\x15\x19\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == expected
t.close()

# Drive a multi-megabyte paste through the compiled terminal. Drain the
# submitted echo incrementally so the harness doesn't repeatedly copy it.
t = Terminal(extra_env={"GX_HOME": str(tmp / "large-paste-state")})
large = b"v" * ((4 << 20) + 1)
with os.fdopen(os.dup(t.fd), "wb") as writer:
    writer.write(b"\x1b[200~" + large + b"\x1b[201~")
t.expect(b"[Pasted text #1, 1 line]")
os.write(t.fd, b"\x01HEAD-\x05-TAIL")
t.expect(b"HEAD-[Pasted text #1, 1 line]-TAIL")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 16, 42, 0, 0))
os.write(t.fd, b"\r")
marker = b"Session continued."
chunk = t.buf
while marker not in chunk:
    assert select.select([t.fd], [], [], 30)[0], "large paste submission timed out"
    chunk = chunk[-len(marker):] + os.read(t.fd, 65536)
t.buf = chunk.split(marker, 1)[1]
assert requests.pop()["messages"][-1]["content"] == "HEAD-" + large.decode() + "-TAIL"
# The incremental reader bypassed the state history that close() checks.
t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
t.close()

# Stub the platform clipboard tools, leaving the host clipboard untouched.
clip_bin = tmp / "clipboard-bin"
clip_bin.mkdir()
clip_text = tmp / "clipboard-text"
clip_env = dict(paste_home, PATH=str(clip_bin) + os.pathsep + os.environ["PATH"],
                GX_TEST_CLIPBOARD=str(clip_text), SSH_CONNECTION="", SSH_TTY="", SSH_CLIENT="")
for helper in ("xclip", "pbpaste", "osascript"):
    file = clip_bin / helper
    file.write_text("#!/bin/sh\n" + ("exit 1\n" if helper == "osascript" else
                    'if [ ! -f "$GX_TEST_CLIPBOARD" ]; then exit 2; fi\ncat "$GX_TEST_CLIPBOARD"\n'))
    file.chmod(0o700)
t = Terminal(extra_env=clip_env)
os.write(t.fd, b"draft \x16")
t.expect(b"couldn't read the clipboard text")
clip_text.write_bytes(b"")
os.write(t.fd, b"\x16")
t.expect(b"no image or text found on clipboard")
clip_text.write_bytes(b"a\x1b[31mb\r\n  second\n")
os.write(t.fd, b"\x16tail\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "draft a[31mb\n  second\ntail"
t.expect(b"gx> ")
clip_text.write_text("v" * 1001)
os.write(t.fd, b"\x16")
t.expect(b"gx> [Pasted text #1, 1 line]")
os.write(t.fd, b"\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "v" * 1001
if sys.platform == "darwin":
    # The image helper writes the PNG to the private file gx supplied.
    (clip_bin / "osascript").write_text('#!/bin/sh\ncp "$GX_TEST_CLIPBOARD" "$3"\n')
    clip_text.write_bytes(base64.b64decode(pixel))
    for trigger in (b"\x16", b"/paste\r", b"\x1b[200~\x1b[201~"):
        t.expect(b"gx> ")
        os.write(t.fd, trigger)
        t.expect(b"attached image: clipboard.png")
        t.send(b"Describe the clipboard image.")
        t.expect(b"Session continued.")
        parts = requests.pop()["messages"][-1]["content"]
        assert parts[-1]["image_url"]["url"] == "data:image/png;base64," + pixel
t.close()

def checked_image_prompt(parts, images):
    text = parts[0]["text"]
    for number, media_type, data in images:
        note, text = text.split("\n", 1)
        prefix = f"[Image #{number} ({media_type}) is saved at "
        assert note.startswith(prefix) and note.endswith(".]"), note
        path = Path(json.loads(note[len(prefix):-2]))
        assert path.is_absolute() and path.name == hashlib.sha256(data).hexdigest()
        assert path.read_bytes() == data
    return text

native_image_catalog = chat_catalog
chat_catalog = [{"id": "fixture", "input_modalities": ["text", "image"]}]
# Capture pasted files immediately. A path typed in the same draft is
# resolved when Enter submits, preserving the order and surrounding text.
first_file = repo / "pasted image.PNG"
first_file.write_bytes(base64.b64decode(pixel))
typed_file = repo / "typed.gif"
gif_pixel = base64.b64decode("R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==")
typed_file.write_bytes(gif_pixel)
t = Terminal()
os.write(t.fd, b'\x1b[200~inspect "pasted image.PNG", then \x1b[201~')
t.expect(b"gx> inspect [Image 1], then ")
first_file.unlink()
t.send(b"typed.gif?! and missing.png")
t.expect(b"Session continued.")
parts = requests.pop()["messages"][-1]["content"]
assert checked_image_prompt(parts, [(1, "image/png", base64.b64decode(pixel)), (2, "image/gif", gif_pixel)]) == "inspect [Image #1], then [Image #2]?! and missing.png", parts
assert [p["image_url"]["url"] for p in parts[1:]] == [
    "data:image/png;base64," + pixel, "data:image/gif;base64," + base64.b64encode(gif_pixel).decode()]
typed_file.unlink()
t.close()

# A native request keeps the usable sibling and names the original snapshot
# when a very wide (but small on disk) attachment exceeds the dimension limit.
def png_chunk(kind, data):
    return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
wide_png = (b"\x89PNG\r\n\x1a\n" + png_chunk(b"IHDR", struct.pack(">IIBBBBB", 8001, 1, 8, 0, 0, 0, 0)) +
            png_chunk(b"IDAT", zlib.compress(bytes(8002))) + png_chunk(b"IEND", b""))
wide_env = {"GX_HOME":str(tmp / "wide-image-state")}
(repo / "wide.png").write_bytes(wide_png)
(repo / "small.png").write_bytes(base64.b64decode(pixel))
t = Terminal(extra_env=wide_env)
for name in (b"wide.png", b"small.png"):
    t.send(b"/image " + name)
    t.expect(b"attached image: " + name)
    (repo / name.decode()).unlink()
for resumed in (False, True):
    if resumed:
        t = Terminal(resume=True,extra_env=wide_env)
    requests.clear()
    t.send(b"Inspect both attachments.")
    t.expect(b"Session continued.")
    attachment_parts = next(m["content"] for m in requests[-1]["messages"]
                            if m["role"] == "user" and isinstance(m["content"], list))
    note = attachment_parts[0]["text"]
    assert "Image #1 not sent: image/png is 8001x1 pixels" in note
    saved = json.JSONDecoder().raw_decode(note.split("The original is saved at ",1)[1])[0]
    assert Path(saved).read_bytes() == wide_png
    assert [p["image_url"]["url"] for p in attachment_parts[1:]] == ["data:image/png;base64," + pixel]
    t.close()
# A later turn keeps the original screenshots when model capabilities change.
saved_native_rows = chat_catalog
chat_catalog = [{"id": "text-reader", "input_modalities": ["text"]}]
for model_id, reason in [("text-reader", "no vision fallback"), ("unlisted-reader", "could not confirm image input support")]:
    requests.clear()
    t = Terminal(resume=True, model=model_id, extra_env=wide_env)
    t.send(b"Recall my original two attachments.")
    t.expect(b"Session continued.")
    messages = requests[-1]["messages"]
    earlier = next(m["content"] for m in messages if m["role"] == "user" and "Inspect both attachments." in str(m["content"]))
    assert reason in earlier and "[Image #1 was not sent" in earlier and "[Image #2 was not sent" in earlier, earlier
    assert "data:image" not in json.dumps(messages)
    t.close()
chat_catalog = saved_native_rows
requests.clear()
t = Terminal(resume=True, model="fixture", extra_env=wide_env)
t.send(b"Look again using the original model.")
t.expect(b"Session continued.")
assert "data:image/png;base64," + pixel in json.dumps(requests[-1])
t.close()
requests.clear()

# Re-open a session copy through the normal read_file approval/execution
# path. The digest filename has no extension and the source is already gone.
saved_png = json.loads(parts[0]["text"].splitlines()[0].split(" is saved at ", 1)[1][:-2])
for protocol in ("codex", "chat"):
    requests.clear()
    steps = [("read_file", {"path": saved_png})]
    t = Terminal(flags=("-mode", "full-access"))
    t.send(b"Inspect the saved screenshot.")
    t.expect(b"Session continued.")
    assert len(requests) == 2, requests
    def check_tool_image(request):
        if protocol == "codex":
            output = next(item["output"] for item in request["input"] if item.get("type") == "function_call_output")
            assert "image attached (image/png" in output[0]["text"]
            assert output[1] == {"type": "input_image", "image_url": "data:image/png;base64," + pixel}
        else:
            messages = request["messages"]
            index = next(i for i, item in enumerate(messages) if item["role"] == "tool")
            assert "image attached (image/png" in messages[index]["content"]
            assert messages[index+1]["role"] == "user"
            assert messages[index+1]["content"][1]["image_url"]["url"] == "data:image/png;base64," + pixel
    # fx names a saved image array by the SHA-256 of its compact JSON.
    image_blob = json.dumps([{"type": "image", "mimeType": "image/png", "data": pixel}], separators=(",", ":")).encode()
    image_handle = "image-result-" + hashlib.sha256(image_blob).hexdigest() + ".txt"
    assert image_handle in json.dumps(requests[-1])
    check_tool_image(requests[-1])
    t.close()
    steps = []
    requests.clear()
    t = Terminal(resume=True)
    t.send(b"Recall the screenshot.")
    t.expect(b"Session continued.")
    check_tool_image(requests[-1])
    t.close()
# Replaying the same stored result with a text-only model sends guidance.
saved_catalog = chat_catalog
chat_catalog = [{"id": "text-reader", "architecture": {"input_modalities": ["text"]}}]
requests.clear()
t = Terminal(resume=True, model="text-reader")
t.send(b"Recall the screenshot as text.")
t.expect(b"Session continued.")
messages = requests[-1]["messages"]
assert any("does not accept inline images" in m["content"] for m in messages if m["role"] == "tool")
assert pixel not in json.dumps(messages)
t.close()
requests.clear()
t = Terminal(resume=True, model="unlisted-reader")
t.send(b"Recall the screenshot with an unlisted model.")
t.expect(b"Session continued.")
messages = requests[-1]["messages"]
assert any("could not confirm image input support" in m["content"] for m in messages if m["role"] == "tool")
assert pixel not in json.dumps(messages)
t.close()
chat_catalog = saved_catalog
requests.clear()

# Drop the original image-bearing turn from the model context, restart, and
# retrieve it through the handle advertised in the compaction checkpoint.
t = Terminal(resume=True)
t.send(b"/compact")
t.expect(b"Context compacted (")
t.close()
steps = [("read_tool_result", {"handle": image_handle.removesuffix(".txt"), "start_byte": 1, "byte_count": 1})]
requests.clear()
t = Terminal(resume=True)
t.send(b"Load the archived image.")
t.expect(b"Session continued.")
assert pixel not in json.dumps(requests[0]) and image_handle in json.dumps(requests[0])
messages = requests[-1]["messages"]
assert "Stored tool images attached" in messages[-2]["content"]
assert '"read_tool_result"' in messages[-1]["content"][0]["text"]
assert messages[-1]["content"][1]["image_url"]["url"] == "data:image/png;base64," + pixel
t.close()
steps = []
requests.clear()

chat_catalog = native_image_catalog

# A remote session asks the user's terminal for a PNG, including via /paste.
# Split the bytes across two DATA packets and verify the model receives the image.
t = Terminal(extra_env=dict(clip_env, SSH_CONNECTION="client 22 server 22"))
remote_request = b"\x1b[?5522$p\x1b]5522;type=read;aW1hZ2UvcG5n\x1b\\"
def clip_packet(status, payload=b""):
    return b"\x1b]5522;type=read:status=" + status + payload + b"\x1b\\"
os.write(t.fd, b"\x16")
t.expect(remote_request)
raw_image = base64.b64decode(pixel)
reply = b"\x1b[?5522;2$y" + clip_packet(b"OK")
# A separate MIME listing must not close the transfer already in progress.
reply += clip_packet(b"OK:loc=clipboard") + clip_packet(b"DATA:mime=Lg==", b";aW1hZ2UvcG5n") + clip_packet(b"DONE")
for part in (raw_image[:16], raw_image[16:]):
    reply += clip_packet(b"DATA:mime=aW1hZ2UvcG5n", b";" + base64.b64encode(part))
os.write(t.fd, reply + clip_packet(b"DONE"))
t.expect(b"attached image: clipboard.png")
t.expect(b"gx> [Image 1]")
t.send(b" describe")
t.expect(b"Session continued.")
parts = requests.pop()["messages"][-1]["content"]
assert checked_image_prompt(parts, [(1, "image/png", raw_image)]) == "[Image #1] describe", parts
assert parts[-1]["image_url"]["url"] == "data:image/png;base64," + pixel
t.expect(b"gx> ")
os.write(t.fd, b"/paste\r")
t.expect(remote_request)
os.write(t.fd, clip_packet(b"EPERM"))
t.expect(b"clipboard access denied")
os.write(t.fd, b"keep\x16")
t.expect(remote_request)
os.write(t.fd, b"\x1b[?5522;2$y\x1b]5")
t.expect(b"terminal didn't send the clipboard image")
os.write(t.fd, b"522;type=read:status=OK\x1b\\" + clip_packet(b"DONE") + b" editing\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "keep editing"
assert b"status=" not in t.output and pixel[:16].encode() not in t.output
os.write(t.fd, b"\x16")
t.expect(remote_request)
os.write(t.fd, b"\x1b[?5522;0$y")
t.expect(b"this terminal can't send clipboard images")
# A late packet after a refused request must never attach anything.
os.write(t.fd, reply + clip_packet(b"DONE") + b"plain prompt\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "plain prompt"
t.close()

# A local terminal offers MIME types before gx requests a transfer. The
# opaque password belongs only on the wire. The text is still a draft.
t = Terminal(extra_env=clip_env)
assert b"\x1b[?5522h" in t.output
def offer_clipboard(types, primary=False):
    fields = b"OK:pw=c2VjcmV0" + (b":loc=primary" if primary else b"")
    os.write(t.fd, clip_packet(fields) + clip_packet(b"DATA:mime=Lg==", b";" + base64.b64encode(types)) + clip_packet(b"DONE"))
def paste_read(mime, primary=False):
    return (b"\x1b]5522;type=read" + (b":loc=primary" if primary else b"") +
            b":pw=c2VjcmV0:name=UGFzdGUgZXZlbnQ=;" + base64.b64encode(mime) + b"\x1b\\")
def paste_reply(mime, data):
    os.write(t.fd, clip_packet(b"OK") +
             clip_packet(b"DATA:mime=" + base64.b64encode(mime), b";" + base64.b64encode(data)) + clip_packet(b"DONE"))
utf8_mime = b"text/plain;charset=utf-8"
offer_clipboard(b"image/png text/plain " + utf8_mime, primary=True)
t.expect(paste_read(utf8_mime, primary=True))
paste_reply(utf8_mime, b"line one\r\n  line two")
t.expect(b"line one\r\n")
t.expect(b"   line two")
os.write(t.fd,b"\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "line one\n  line two"
t.expect(b"gx> ")
offer_clipboard(b"image/png")
t.expect(paste_read(b"image/png"))
paste_reply(b"image/png", raw_image)
t.expect(b"attached image: clipboard.png")
t.expect(b"gx> [Image 1]")
offer_clipboard(b"image/png")
t.expect(paste_read(b"image/png"))
# The capture layer identifies PNG by its header. Distinct bytes let us
# verify that deleting the first marker keeps only the second payload.
second_image = raw_image + b"second"
paste_reply(b"image/png", second_image)
t.expect(b"gx> [Image 1][Image 2]")
os.write(t.fd, b"\x01\x04\x05 describe\r")
t.expect(b"Session continued.")
parts = requests.pop()["messages"][-1]["content"]
assert len(parts) == 2 and checked_image_prompt(parts, [(2, "image/png", second_image)]) == "[Image #2] describe", parts
assert parts[1]["image_url"]["url"] == "data:image/png;base64," + base64.b64encode(second_image).decode()
t.expect(b"gx> ")
offer_clipboard(b"text/plain")
t.expect(paste_read(b"text/plain"))
os.write(t.fd, clip_packet(b"EPERM"))
t.expect(b"\x1b[?5522l")
t.expect(b"gx turned off paste events")
os.write(t.fd, b"\x1b[200~fallback\x1b[201~")
t.expect(b"gx> fallback")
os.write(t.fd,b"\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "fallback"
# The reply can finish streaming before the turn releases the terminal.
t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
assert b"status=" not in t.output and b"secret" not in t.output
t.send(b"/quit")
t.expect(b"\x1b[?5522l")
t.close(finished=True)

# A clipboard transfer cannot authorize an action or follow the selection
# from the Yes amendment into the No amendment.
requests.clear()
steps = [("shell", {"command":"echo ran > unexpected-approval"})]
t = Terminal(flags=("--ask",), extra_env=dict(clip_env, GX_HOME=str(tmp / "paste-approval")))
try:
    t.send(b"Review the command before running it.")
    t.expect(b"  $ echo ran")
    offer_clipboard(b"text/plain")
    t.expect(b"this prompt doesn't take pasted text")
    os.write(t.fd, b"\t")
    t.expect(b"and tell gx what to do next")
    offer_clipboard(b"text/plain")
    t.expect(paste_read(b"text/plain"))
    os.write(t.fd, b"\x1b[A\t")
    t.expect(b"and tell gx what to do differently")
    paste_reply(b"text/plain", b"stale-approval")
    offer_clipboard(b"image/png text/plain")
    t.expect(paste_read(b"text/plain"))
    paste_reply(b"text/plain", b"Keep\tthe\r\noriginal.")
    t.expect(b"No, Keep the original.\x1b[7m \x1b[27m")
    os.write(t.fd,b"\x02")
    t.expect(b"No, Keep the original\x1b[7m.\x1b[27m")
    os.write(t.fd,b"\x05"+b"x"*150+b"tail")
    t.expect(b"tail\x1b[7m \x1b[27m")
    os.write(t.fd,b"\x01"+b"\x06"*len("Keep the original.")+b"\x0b")
    t.expect(b"No, Keep the original.\x1b[7m \x1b[27m")
    assert len(requests) == 1 and b"stale-approval" not in t.output
    os.write(t.fd,b"\r")
    t.expect(b"Session continued.")
    assert requests[-1]["messages"][-1]["content"] == "Keep the original."
    assert not (repo / "unexpected-approval").exists()
finally:
    t.close()
requests.clear()

# Plain typing is not an approval amendment. Ctrl+C denies the request
# without submitting either draft, while the rest of the turn continues.
for refusal in (b"\x03", b"\x1b[99;5u"):
    requests.clear()
    steps = [("shell", {"command":"echo ran > unexpected-approval"})]
    t = Terminal(flags=("--ask",), extra_env=dict(clip_env, GX_HOME=str(tmp / "deny-approval")))
    try:
        t.send(b"Request permission for the command.")
        t.expect(b"  $ echo ran")
        os.write(t.fd,b"typing a reply\t")
        t.expect(b"and tell gx what to do next")
        assert b"typing a reply" not in t.output
        os.write(t.fd,b"discard-yes\x1b[A\tdiscard-no\n")
        t.expect(b"No, discard-no")
        assert len(requests)==1
        os.write(t.fd,refusal)
        t.expect(b"Session continued.")
        messages=requests[-1]["messages"]
        assert messages[-1]["role"]=="tool" and "user_denied" in messages[-1]["content"]
        assert "discard-yes" not in str(messages) and "discard-no" not in str(messages)
        assert not (repo / "unexpected-approval").exists()
    finally:
        t.close()
requests.clear()

# Paste events belong to the selected freeform answer. A delayed reply
# must never become text in a different question.
steps = [("ask_user_question", {"questions": [
    {"question": "Paste first?", "options": [{"label": "Yes"}, {"label": "No"}]},
    {"question": "Paste second?", "options": [{"label": "Yes"}, {"label": "No"}]}]})]
t = Terminal(extra_env=dict(clip_env, GX_HOME=str(tmp / "paste-answers")))
t.send(b"Ask for pasted answers.")
t.expect(b"Q1 of 2: Paste first?")
offer_clipboard(b"text/plain")
t.expect(b"this prompt doesn't take pasted text")
os.write(t.fd, b"\x1b[A")
t.expect(b"Answer: ")
offer_clipboard(b"text/plain")
t.expect(paste_read(b"text/plain"))
os.write(t.fd, b"\t\x1b[A")
t.expect(b"Q2 of 2: Paste second?")
t.expect(b"Answer: ")
paste_reply(b"text/plain", b"delayed-answer")
offer_clipboard(b"text/plain image/png")
t.expect(paste_read(b"text/plain"))
paste_reply(b"text/plain", b"second answer")
t.expect(b"second answer")
os.write(t.fd,b"\r")
t.expect(b"Q1 of 2: Paste first?")
offer_clipboard(b"text/plain")
t.expect(paste_read(b"text/plain"))
paste_reply(b"text/plain", b"first answer")
t.expect(b"first answer")
os.write(t.fd,b"\r")
t.expect(b"Session continued.")
assert json.loads(requests[-1]["messages"][-1]["content"]) == [
    {"question":"Paste first?", "answer":"first answer"},
    {"question":"Paste second?", "answer":"second answer"}]
assert b"delayed-answer" not in t.output
t.close()
steps = []
requests.clear()

# A missing terminator drops only the incomplete paste, including a partial
# end marker. New keys and a subsequent paste go into the existing draft.
t = Terminal(extra_env=paste_home)
os.write(t.fd, b"keep\x1b[200~lost\nbytes\x1b[20")
t.expect(b"The paste stopped before it finished, so gx dropped it. Paste again.")
os.write(t.fd, b"x\x1b[200~ world\x1b[201~")
t.expect(b"gx> keepx world")
os.write(t.fd, b"\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "keepx world"
t.expect(b"gx> ")

# The timeout measures inactivity, so a paste can take longer than a second.
os.write(t.fd, b"\x1b[200~slow")
for part in (b" but", b" still", b" arriving", b".\x1b[201~"):
    time.sleep(0.35)
    os.write(t.fd, part)
t.expect(b"gx> slow but still arriving.")
os.write(t.fd, b"\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "slow but still arriving."
t.expect(b"gx> ")

# Data already queued on the terminal wins over the inactivity timeout.
os.write(t.fd, b"pre \x1b[200~alpha")
t.expect(b"gx> pre ")
time.sleep(0.1)
os.kill(t.pid, signal.SIGSTOP)
os.waitpid(t.pid, os.WUNTRACED)
try:
    os.write(t.fd, b"beta\ngamma\x1b[201~")
    time.sleep(1.25)
finally:
    os.kill(t.pid, signal.SIGCONT)
t.expect(b"pre alphabeta\r\n")
t.expect(b" gamma")
os.write(t.fd, b"!\r")
t.expect(b"Session continued.")
assert requests.pop()["messages"][-1]["content"] == "pre alphabeta\ngamma!"
assert t.output.count(b"The paste stopped before it finished") == 1
t.close()

# A tape captures the shared physical terminal. Raw keystrokes are opt-in.
def read_terminal_tape(path):
    tape = path.read_bytes()
    magic, cols, rows, epoch, version_len = struct.unpack_from("<5sHHqB", tape)
    assert magic == b"FXTP\x01" and cols and rows and epoch > 0 and version_len
    pos = 18 + version_len
    frames = []
    while pos < len(tape):
        delta, kind, size = struct.unpack_from("<iBI", tape, pos)
        assert delta >= 0 and pos + 9 + size <= len(tape)
        frames.append((kind, tape[pos+9:pos+9+size]))
        pos += 9 + size
    return frames


def check_terminal_tapes():
    explicit = tmp / "trace-files" / "session.fxtape"
    for capture_input in (False, True):
        env = {"GX_HOME": str(tmp / "tape-profile"), "GX_RECORD": str(explicit)}
        if capture_input:
            env.update(GX_RECORD="", GX_DEBUG_RECORD="on", GX_RECORD_INPUT="true",
                       GX_DEBUG_RECORD_SILENT_BANNER="yes")
        t = Terminal(extra_env=env)
        assert (b"visual terminal capture:" in t.output) != capture_input
        fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 29, 85, 0, 0))
        os.write(t.fd, b"tape draft")
        t.expect(b"gx> tape draft")
        os.write(t.fd, b"\x15")
        if capture_input:
            os.write(t.fd, b"\x0f")
            t.expect(b"Full transcript")
            t.expect(b"visual terminal capture:")
            os.write(t.fd, b"\x1b")
            t.expect(b"gx> ")
            t.send(b"/launch main")
            t.expect(b"gx 2/2")
            t.expect(b"gx> ")
        t.close()
        path = next((tmp / "tape-profile" / "recordings").glob("*.fxtape")) if capture_input else explicit
        assert path.stat().st_mode & 0o077 == 0
        frames = read_terminal_tape(path)
        assert (3, struct.pack("<HH", 85, 29)) in frames
        shown = b"".join(data for kind, data in frames if kind == 1)
        typed = b"".join(data for kind, data in frames if kind == 2)
        assert b"gx> tape draft" in shown and shown.endswith(b"\x1b[?2004l\x1b[?5522l\x1b[<u\x1b[>4;0m")
        golden = tmp / "replayed.grid"
        summary = json.loads(subprocess.check_output([binary, "replay", path, "--json", "--golden", golden]))
        assert summary["frame_count"] == len(frames) and summary["stdout_bytes"] == len(shown)
        assert golden.read_text().count("\n") == 29
        if capture_input:
            assert b"gx 2/2" in shown and typed == b"tape draft\x15\x0f\x1b/launch main\r/quit\r"
        else:
            assert not typed

    for sync in ("0", "1"):
        path = tmp / ("composer-" + sync + ".fxtape")
        t = Terminal(first_output=b"state=idle:app=gx",
                     extra_env={"GX_RECORD": str(path), "GX_RECORD_INPUT": "1",
                                "GX_SYNC_UPDATES": sync, "TERM": "xterm-256color"})
        try:
            for index, key in enumerate(b"why"):
                os.write(t.fd, bytes([key]))
                t.expect(b"gx> " + b"why"[:index+1])
        finally:
            os.write(t.fd, b"\x15")
            t.expect(b"gx> ")
            t.close()
        frames = read_terminal_tape(path)
        output = b"".join(data for kind, data in frames if kind == 1)
        if sync == "0":
            assert b"\x1b[?2026h" not in output and b"\x1b[?2026l" not in output
        inputs = [i for i, (kind, _) in enumerate(frames) if kind == 2]
        # Replay the exact prefix that ended with the final draft.
        boundary = inputs[3]
        assert frames[boundary][1] == b"\x15"
        frames = frames[:boundary]
        inputs = inputs[:3]
        assert [frames[i][1] for i in inputs] == [b"w", b"h", b"y"]
        for n, i in enumerate(inputs):
            end = inputs[n+1] if n+1 < len(inputs) else len(frames)
            frame = next(data for kind, data in frames[i+1:end] if kind == 1)
            start = b"\x1b[?2026h" if sync == "1" else b""
            finish = b"\x1b[?2026l" if sync == "1" else b""
            assert frame.startswith(start + b"\x1b[?25l"), frame
            assert b"gx> " + b"why"[:n+1] in frame, frame
            assert frame.endswith(finish + b"\x1b[?25h"), frame
        golden = tmp / ("composer-" + sync + ".grid")
        tape = path.read_bytes()
        prefix_size = 18 + tape[17] + sum(9 + len(data) for _, data in frames)
        prefix = path.with_suffix(".draft.fxtape")
        prefix.write_bytes(tape[:prefix_size])
        subprocess.run([binary, "replay", prefix, "--golden", golden], check=True, stdout=subprocess.DEVNULL)
        assert "gx> why" in golden.read_text()

    path = tmp / "dumb-terminal.fxtape"
    t = Terminal(extra_env={"TERM": "dumb", "GX_SYNC_UPDATES": "1", "GX_RECORD": str(path)},
                 first_output=b"gx: TERM=dumb can't show the interactive session; use gx ask, or run gx in a terminal that supports cursor movement")
    _, status = os.waitpid(t.pid, 0)
    os.close(t.fd)
    assert os.waitstatus_to_exitcode(status) == 1 and not path.exists()
    assert b"\x1b[" not in t.output

    reset = b"\x1b[0m\x1b[2J\x1b[3J\x1b[H"
    path = tmp / "settled-resize.fxtape"
    t = Terminal(extra_env={"GX_RECORD": str(path), "TERM_PROGRAM": "fixture"}, prior_output=b"pre-gx-shell-marker\n")
    t.send(b"/stats")
    t.expect(b"* stats:")
    t.expect(b"gx> ")
    os.write(t.fd, b"resize_input_tail")
    t.expect(b"gx> resize_input_tail")
    sizes = [(64, 24), (116, 36), (88, 30)]
    for cols, rows in sizes:
        fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))
        t.expect(reset)
        t.expect(b"gx> resize_input_tail")
    # Resizing the transcript viewer must restore the main buffer on return.
    os.write(t.fd, b"\x0f")
    t.expect(b"Full transcript")
    sizes.append((73, 28))
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 28, 73, 0, 0))
    t.expect(b"Full transcript")
    time.sleep(.15)
    os.write(t.fd, b"\x1b")
    t.expect(b"\x1b[?1049l")
    t.expect(reset)
    t.expect(b"gx> resize_input_tail")
    os.write(t.fd, b"\x15")
    t.expect(b"gx> ")
    t.close()
    frames = read_terminal_tape(path)
    assert [struct.unpack("<HH", data) for kind, data in frames if kind == 3] == sizes
    resets = [i for i, (kind, data) in enumerate(frames) if kind == 1 and reset in data]
    assert len(resets) == len(sizes)
    last = 0
    for index, size in zip(resets, sizes):
        assert (3, struct.pack("<HH", *size)) in frames[last:index]
        update = frames[index][1]
        assert update.startswith(b"\x1b[?2026h\x1b[?25l" + reset)
        assert update.endswith(b"\x1b[?2026l\x1b[?25h")
        assert update.count(b"/help for commands") == update.count(b"gx> resize_input_tail") == 1
        assert update.count(b"* stats:") == 1
        assert b"pre-gx-shell-marker" not in update
        last = index + 1

    # Direct Apple Terminal restores its input modes after a full terminal reset.
    for tmux in (False, True):
        env = {"TERM_PROGRAM": "Apple_Terminal", "GX_RECORD": str(tmp / f"apple-{tmux}.fxtape")}
        env["TMUX"] = "/tmp/fixture-tmux/default,1,0" if tmux else None
        env["TMUX_PANE"] = None
        t = Terminal(extra_env=env)
        fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 72, 0, 0))
        t.expect(reset)
        # A terminal can forward a clipboard offer even when tmux owns
        # paste mode negotiation. The read password goes only to the device.
        offer = b"\x1b]5522;type=read:status="
        os.write(t.fd, offer + b"OK:pw=c2VjcmV0\x1b\\" + offer + b"DATA:mime=Lg==;dGV4dC9wbGFpbg==\x1b\\" + offer + b"DONE\x1b\\")
        t.expect(b":pw=c2VjcmV0")
        os.write(t.fd, offer + b"OK\x1b\\" + offer + b"DATA:mime=dGV4dC9wbGFpbg==;dG11eC1wYXN0ZQ==\x1b\\" + offer + b"DONE\x1b\\")
        t.expect(b"gx> tmux-paste")
        os.write(t.fd, b"\x15")
        t.close()
        assert b"c2VjcmV0" not in Path(env["GX_RECORD"]).read_bytes()
        update, = [data for kind, data in read_terminal_tape(Path(env["GX_RECORD"])) if kind == 1 and reset in data]
        if tmux:
            assert b"\x1b[>4;2m\x1b[?2004h" in t.output and b"\x1b[?2004l\x1b[>4;0m" in t.output
            assert all(seq not in t.output for seq in (b"\x1b[>1u", b"\x1b[<u", b"\x1b[?5522h", b"\x1b[?5522l"))
            assert b"\x1bc" not in update
        else:
            assert update.startswith(b"\x1bc\x1b[>4;2m\x1b[>1u\x1b[?2004h\x1b[?5522h")
            assert update.index(b"\x1b[?5522h") < update.index(b"\x1b[?2026h")

    tmux_bin = tmp / "tmux-bin"
    tmux_bin.mkdir()
    helper = tmux_bin / "tmux"
    helper.write_text("""#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
calls = Path(os.environ["GX_TEST_TMUX_CALLS"])
first = not calls.exists()
with calls.open("a") as log:
    print(json.dumps(sys.argv[1:]), file=log)
if sys.argv[1] == "capture-pane" and first:
    print("private stale pane text")
sys.exit(1 if os.environ.get("GX_TEST_TMUX_FAIL") else 0)
""")
    helper.chmod(0o755)
    for fail in (False, True):
        log = tmp / f"tmux-calls-{fail}"
        trace = tmp / f"tmux-resize-{fail}.log"
        t = Terminal(extra_env={"PATH": str(tmux_bin) + os.pathsep + os.environ["PATH"],
                                "TMUX": "fixture,1,0", "TMUX_PANE": "%42", "GX_TEST_TMUX_CALLS": str(log),
                                "GX_TEST_TMUX_FAIL": "1" if fail else "", "GX_TRACE_LOG": str(trace),
                                "GX_TRACE_SCOPES": "resize"})
        os.write(t.fd, b"keep my draft")
        t.expect(b"gx> keep my draft")
        fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 26, 77, 0, 0))
        t.expect(reset)  # Preliminary clear consumed by the multiplexer.
        t.expect(reset)  # History and composer written after tmux returns.
        t.expect(b"gx> keep my draft")
        os.write(t.fd, b"\x15")
        t.close()
        capture = ["capture-pane", "-p", "-t", "%42"]
        clear = ["run-shell", "-C", "-t", "%42", "#{?pane_in_mode,,clear-history -t #{pane_id}}"]
        assert [json.loads(line) for line in log.read_text().splitlines()] == [capture] * (1 if fail else 2) + [clear]
        diagnostic = trace.read_text()
        assert ("tmux_clear_history_failed" if fail else "tmux_clear_history_complete") in diagnostic
        assert "private stale pane text" not in diagnostic and "keep my draft" not in diagnostic

    trace_path = tmp / "resize-frame.log"
    resize_tape = tmp / "resize-frame.fxtape"
    frame_scopes = {"frame_plan", "frame_layout", "frame_diff", "frame_commit", "resize"}
    t = Terminal(extra_env={"GX_TRACE_LOG": str(trace_path), "GX_RECORD": str(resize_tape), "TERM_PROGRAM": "fixture",
                            "GX_TRACE_SCOPES": ",".join(sorted(frame_scopes))})
    secret = b"trace_secret_prompt_token_6179"
    os.write(t.fd, secret)
    t.expect(b"gx> " + secret)
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 72, 0, 0))
    t.expect(b"gx> " + secret)
    os.write(t.fd, b"\x15")
    t.close()
    trace = trace_path.read_bytes()
    assert secret not in trace and b"gx>" not in trace
    assert not re.search(rb"\b(row_text|row_preview|terminal_row|full_row)=", trace)
    assert {scope.decode() for scope in re.findall(rb"^\d+ \[(\w+)\]", trace, re.M)} == frame_scopes
    assert b"[frame_layout] footer_layout" in trace and b"cols=72 rows=24" in trace
    commits = re.findall(rb"\[frame_commit\] wire_frame bytes=(\d+) accepted_bytes=(\d+) complete=true", trace)
    assert commits and all(size == accepted and int(size) > 0 for size, accepted in commits)
    visible_frames = [data for kind, data in read_terminal_tape(resize_tape)
                      if kind == 1 and data.startswith(b"\x1b[?2026h\x1b[?25l")]
    assert [int(size) for size, _ in commits] == [len(frame) for frame in visible_frames]
    assert any(secret in frame for frame in visible_frames)

    fifo = tmp / "tape-fifo"
    os.mkfifo(fifo)
    t = Terminal(extra_env={"GX_RECORD": str(fifo)})
    t.close()
    trace = tmp / "tape-start.log"
    t = Terminal(extra_env={"GX_RECORD": str(fifo), "GX_DEBUG_RECORD": "1",
                            "GX_TRACE_LOG": str(trace), "GX_TRACE_SCOPES": "record"},
                 first_output=b"Unset GX_RECORD, or name a regular file.")
    assert "startup recording failed err=DurablePathUnsafe" in trace.read_text()
    _, status = os.waitpid(t.pid, 0)
    os.close(t.fd)
    assert os.WIFEXITED(status) and os.WEXITSTATUS(status) != 0


check_terminal_tapes()

def check_tmux_copy_mode_resize():
    if not shutil.which("tmux"):
        return
    # A fresh server isolates this pane and its key bindings from the user's server.
    with tempfile.TemporaryDirectory() as work:
        sock = str(Path(work) / "tmux")
        trace = tmp / "tmux-copy-mode.log"
        env = dict(os.environ, GX_HOME=str(tmp / "tmux-copy-profile"), GX_PROVIDER="chat",
                   GX_MODEL="fixture", GX_API_KEY="fixture", GX_TRACE_LOG=str(trace), GX_TRACE_SCOPES="resize")
        env.pop("TMUX", None)
        env.pop("TMUX_PANE", None)

        def tmux(*args, check=True):
            return subprocess.run(["tmux", "-f", "/dev/null", "-S", sock, *args], env=env,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=10, check=check)

        launch = tmux("new-session", "-d", "-P", "-F", "#{pane_id}", "-s", "gx", "-x", "110", "-y", "32",
                      "-c", str(repo), "sh", "-c", 'printf "pre-gx-marker\\n"; exec "$1" --ask', "sh", str(binary), check=False)
        if launch.returncode and any(error in launch.stderr.lower() for error in ("operation not permitted", "permission denied")):
            return
        launch.check_returncode()
        pane = launch.stdout.strip()

        def wait_for(predicate):
            deadline = time.monotonic() + 10
            while not predicate():
                if time.monotonic() >= deadline:
                    raise AssertionError(tmux("capture-pane", "-p", "-t", pane).stdout)
                time.sleep(.04)

        def screen():
            return tmux("capture-pane", "-p", "-S", "-", "-t", pane).stdout

        def resets():
            return trace.read_text().count("settled_reset_committed") if trace.exists() else 0

        try:
            if not re.search(r"\[-[a-zA-Z]*C", tmux("list-commands", "run-shell").stdout):
                return
            wait_for(lambda: "gx>" in screen())
            assert "pre-gx-marker" in screen()
            tmux("send-keys", "-t", pane, "-l", "tmux draft")
            wait_for(lambda: "gx> tmux draft" in screen())
            tmux("resize-window", "-t", pane, "-x", "90", "-y", "29")
            wait_for(lambda: resets() == 1)
            assert "pre-gx-marker" not in screen()
            tmux("copy-mode", "-t", pane)
            tmux("resize-window", "-t", pane, "-x", "85", "-y", "28")
            wait_for(lambda: resets() == 2)
            assert tmux("display-message", "-p", "-t", pane, "#{pane_mode}").stdout.strip() == "copy-mode"
            assert trace.read_text().count("tmux_clear_history_complete") == 2
            tmux("send-keys", "-t", pane, "-X", "cancel")
            wait_for(lambda: "gx> tmux draft" in screen())
        finally:
            tmux("kill-server", check=False)


check_tmux_copy_mode_resize()

# Inline slash suggestions are literal prompt text. Enter sends only what was accepted.
t = Terminal(extra_env={"GX_THEME":"dark","TERM":"xterm-256color","NO_COLOR":""})
for draft, suffix, accept in (
    (b"explain /he", b"lp", b""),
    (b"explain /cl", b"ear", b"\t"),
    (b"/tmp/test /sta", b"ts", b"\x1b[C"),
    (b"explain /log", b"in", b"\t"),
):
    os.write(t.fd, draft)
    t.expect(b"gx> " + draft + b"\x1b[38;5;255m" + suffix + b"\x1b[39m")
    if accept:
        os.write(t.fd, accept)
        draft += suffix
        t.expect(b"gx> " + draft)
    os.write(t.fd, b"\r")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert requests.pop()["messages"][-1]["content"] == draft.decode()
# A Tab without a completion leaves the cursor and draft untouched.
os.write(t.fd, b"left-right\x1b[D\t!\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "left-righ!t"
# A finished theme name followed by a space has no further arguments.
os.write(t.fd, b"/theme off \tX")
t.expect(b"gx> /theme off X")
os.write(t.fd, b"\x15")
t.close()

# Slash-like prose and absolute paths reach the model. A malformed local quit stays local.
t = Terminal()
for draft in (b"/output quiet", b"/tmp/test.go needs fixing", b"/tmp/test.go"):
    t.send(draft)
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert requests.pop()["messages"][-1]["content"] == draft.decode()
os.write(t.fd, b"/he")
t.expect(b"/help")
os.write(t.fd, b"\x1b")
time.sleep(0.1)
os.write(t.fd, b"\r")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests.pop()["messages"][-1]["content"] == "/he"
os.write(t.fd, b"\x1b[200~/permissions\nfull-access\x1b[201~")
t.expect(b"full-access")
time.sleep(.1)
os.write(t.fd, b"\r")
t.expect(b"Unknown command. Try /help.")
t.send(b"/mode")
t.expect(b"Permission mode: auto")
t.send(b"/quit extra")
t.expect(b"Unknown command. Try /help.")
t.send(b"/setup")
t.expect(b"/setup was removed; use /provider")
t.close()
assert not requests

# Aliases stay local when submitted, including image paths with spaces.
t = Terminal()
alias_image = repo / "alias image.png"
alias_image.write_bytes(base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a4oYAAAAASUVORK5CYII="))
t.send(b"/img alias image.png")
t.expect(b"attached image: alias image.png")
t.send(b"/images clear")
t.expect(b"cleared pending images")
alias_image.unlink()
t.send(b"/hooks list --json")
t.expect(b'"kind":"hook_list"')
t.expect(b"gx> ")
# Tab prepares the argument and shows the next choices in the same composer.
os.write(t.fd, b"/sou\t")
t.expect(b"gx> /sound ")
t.expect("❯ on".encode())
os.write(t.fd, b"\x15/wor\t")
t.expect(b"gx> /workspace ")
t.expect(b"[1/4] list")
os.write(t.fd, b"\x15/shel\r")
t.expect(b"gx> /shell ")
os.write(t.fd, b"\x15")
# Choosing a required argument command leaves its argument in the composer.
for query, title in ((b"/ren", b"Menu title"), (b"/rename", b"Full command")):
    os.write(t.fd, query)
    t.expect(b"Name the current session")
    os.write(t.fd, b"\r")
    t.expect(b"gx> /rename ")
    t.send(title)
    t.expect(b'renamed to "' + title + b'"')
    t.expect(b"gx> ")
os.write(t.fd, b"/ima")
t.expect(b"Attach a file")
os.write(t.fd, b"\x1b[B\r")
t.expect(b"no pending images")
os.write(t.fd, b"/permissions a")
t.expect("❯ ask".encode())
os.write(t.fd, b"\x1b[B\t")
t.expect(b"gx> /permissions auto")
os.write(t.fd, b"\r")
t.expect(b"Permission mode: auto (saved)")
# Tab advances through scoped rule arguments without saving a rule.
os.write(t.fd, b"/allowl\twor\tad\tto\twri\t")
t.expect(b"gx> /allowlist workspace add tool write_file")
os.write(t.fd, b"\r")
t.expect(b"workspace persistent allow rules:")
t.expect(b"edit: workspace")
os.write(t.fd, b"/allowlist workspace rem\tto\twri\r")
t.expect(b"workspace persistent allow rules: (none)")
t.close()
assert not requests

# Launch-only directories work in a terminal and are discarded on resume.
t = Terminal(flags=("--no-additional-dirs", "--add-dir", "launch-alias"))
t.send(b"Identify this interactive workspace.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
sid = t.status(1, True)
t.close()
launch_header = requests.pop()["messages"][0]["content"]
assert str(launch_dir) in launch_header
session_folder = repo.parent / "state" / "session-files" / sid
for flags in [("--resume", "  " + str(session_folder) + "/  "), ("session", "resume", " " + sid + " "), ("session", "resume", str(session_folder))]:
    t = Terminal(flags=flags)
    assert t.status(1, True) == sid
    t.close()
for flags, hint in [
    (("resume", "last"), "gx --resume"),
    (("--resume-last",), "gx --resume last"),
    (("session", "resume", "--id", sid), "gx session resume <id>"),
    (("session", "resume", "last", "extra"), "usage: gx session resume"),
]:
    rejected = subprocess.run([binary, *flags], cwd=repo, env=env, capture_output=True)
    assert rejected.returncode == 2 and not rejected.stdout and hint.encode() in rejected.stderr, rejected
for value, code, label in [("  ", 2, "InvalidAskArgs"), ("absent-session", 1, "SessionNotFound"), ("../invalid", 1, "InvalidArgument"), (" last ", 1, "NoSavedSessions")]:
    empty_home = dict(env, GX_HOME=str(tmp / "missing-resume-home"))
    failed = subprocess.run([binary, "ask", "--resume", value, "--json", "continue"], cwd=repo, env=empty_home, capture_output=True)
    assert failed.returncode == code and json.loads(failed.stdout)["error"] == label and not failed.stderr, failed
for flags in [("--resume", str(repo)), ("session", "resume", str(repo)), ("ask", "--resume", str(repo), "continue")]:
    rejected = subprocess.run([binary, *flags], cwd=repo, env=env, capture_output=True)
    assert rejected.returncode == 2 and not rejected.stdout, rejected
    assert f"{repo} is not a session folder in this profile".encode() in rejected.stderr
t = Terminal(flags=("session", "resume", sid))
t.send(b"Identify this resumed workspace.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
t.close()
reopened = requests.pop()["messages"]
assert reopened[0]["content"] == launch_header
current = reopened[-1]["content"].partition("\n\n<fx-context-update>")[2]
assert str(extra) in current and str(launch_dir) not in current
assert workspace_cmd()["additional_directories"] == added["additional_directories"]

# Change the running workspace, including a launch-only directory with a space.
t = Terminal(flags=("--add-dir", "launch-alias"))
columns = max(100, max(len(os.fsencode(p)) for p in (extra, launch_dir)) + 48)
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, columns, 0, 0))
t.send(b"/workspace")
t.expect(b"Additional directories  2 / 16")
t.expect("❯ Add directory…".encode())
t.expect("Active · Saved".encode())
t.expect("Active · Launch only".encode())
os.write(t.fd, b"\r")
t.expect(b"gx> /workspace add ")
os.write(t.fd, b"\x15")
t.send(b"/workspace")
t.expect(b"enter use")
os.write(t.fd, b"\x1b[A")
t.expect("❯ Clear saved directories".encode())
os.write(t.fd, b"\x1b[A")
t.expect(("❯ " + str(extra)).encode())
os.write(t.fd, b"\r")
t.expect(("gx> /workspace remove " + str(extra)).encode())
assert workspace_cmd()["additional_directories"] == added["additional_directories"]
os.write(t.fd, b"\x15/workspace A")
t.expect(b"[1/1] add")
os.write(t.fd, b"\t")
t.expect(b"gx> /workspace add ")
os.write(t.fd, b"\x15")
t.send(b"/workspace list")
t.expect(b"saved=false command_line=true available=true active=true")
t.send(b"/workspace remove ../launch project")
t.expect(b"path is invalid")
t.send(("/workspace remove " + str(launch_dir)).encode())
t.expect(b"saved_changed=false runtime_changed=true launch_flag_can_restore=true")
t.send(b"List the remaining directories.")
t.expect(b"Session continued.")
t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
system = requests.pop()["messages"][0]["content"]
assert str(extra) in system and str(launch_dir) not in system
t.send(b"/workspace add ../launch project")
t.expect(b"saved_changed=true runtime_changed=true")
assert workspace_cmd()["additional_directories"][-1]["path"] == str(launch_dir)
t.send(b"List the newly authorized directories.")
t.expect(b"Session continued.")
t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
updated = requests.pop()["messages"]
assert updated[0]["content"] == system
assert "\n\n<fx-context-update>" in updated[-1]["content"] and str(launch_dir) in updated[-1]["content"]
t.send(b"/workspace clear")
t.expect(b"additional directories: (none)")
t.close()
assert not workspace_cmd()["additional_directories"]
t = Terminal(True)
t.send(b"Check the cleared directories after resume.")
t.expect(b"Session continued.")
resumed = requests.pop()["messages"]
assert resumed[:len(updated)] == updated
latest = resumed[-1]["content"].partition("\n\n<fx-context-update>")[2]
assert "permission mode" in latest and "access-authorized" not in latest
t.close()
workspace_cmd("add", str(extra))

def directory_failure(flags, error, code=1):
    r = subprocess.run([binary, *flags], cwd=repo, env=env, capture_output=True)
    assert r.returncode == code and not r.stderr and json.loads(r.stdout)["error"] == error, r

for path, error in [(".", "PrimaryDirectory"), ("missing", "PathNotFound"),
                    (str(extra / "file.txt"), "NotDirectory"), ("launch-alias/..", "PrimaryDirectory")]:
    directory_failure(["--add-dir", path, "ask", "--json", "hello"], error)
directory_failure(["ask", "--add-dir", "../launch project", "hello", "--json"], "InvalidAskArgs", 2)
r = subprocess.run([binary, "--no-additional-dirs", "workspace", "--json"], cwd=repo, env=env, capture_output=True)
assert r.returncode == 2 and not r.stdout and b"only supported" in r.stderr, r
for args in [("--add-dir=",), ("--no-additional-dirs=false",), ("--add-dir", "")]:
    r = subprocess.run([binary, *args, "ask", "--json", "hello"], cwd=repo, env=env, capture_output=True)
    assert r.returncode == 2 and not r.stdout and b"gx:" in r.stderr, r
extra.rename(repo.parent / "moved")
assert not workspace_cmd()["additional_directories"][0]["active"]
assert workspace_cmd("remove", str(extra))["changed"]
assert workspace_cmd("remove", str(extra), code=1)["code"] == "UnknownAdditionalDirectory"
assert not workspace_cmd("clear")["changed"]
for i in range(16):
    (extra.parent / str(i)).mkdir()
    if i == 15:
        original = (Path(env["GX_HOME"]) / "settings.json").read_bytes()
        t = Terminal(flags=("--add-dir", "../moved"))
        t.send(b"/workspace add ../15")
        t.expect(b"Workspace settings were not changed: additional directory limit reached")
        t.close()
        assert (Path(env["GX_HOME"]) / "settings.json").read_bytes() == original
    assert workspace_cmd("add", str(extra.parent / str(i)))["changed"]
assert workspace_cmd("add", "../moved", code=1)["code"] == "TooManyDirectories"
directory_failure(["--no-additional-dirs", "--add-dir", "../moved", "ask", "--json", "hello"], "TooManyDirectories")
assert workspace_cmd("clear")["additional_directories"] == []
settings_path = Path(env["GX_HOME"]) / "settings.json"
settings = json.loads(settings_path.read_text())
scope = settings.setdefault("workspaces", {}).setdefault(str(repo), {})
scope["additional_directories"] = [str(launch_alias), str(launch_dir)]
settings_path.write_text(json.dumps(settings))
assert workspace_cmd()["additional_directories"] == [
    dict(path=str(launch_dir), saved=True, command_line=False, available=True, active=True)
]
normalized = workspace_cmd("add", str(launch_dir))
assert normalized["saved_changed"] and not normalized["runtime_changed"]
on_disk = json.loads(settings_path.read_text())["workspaces"][str(repo)]
assert on_disk["additional_directories"] == [str(launch_dir)]
assert not workspace_cmd("remove", str(launch_alias))["additional_directories"]
expected_settings = dict(settings["workspaces"][str(repo)], effort="low")
expected_settings.pop("additional_directories", None)
settings["workspaces"][str(repo)].update(additional_directories="broken", effort="low")
settings_path.write_text(json.dumps(settings))
for command, changed in [("list", False), ("clear", True)]:
    r = subprocess.run([binary, "workspace", command, "--json"], cwd=repo, env=env, capture_output=True)
    assert r.returncode == 0 and b"additional_directories" in r.stderr, r
    result = json.loads(r.stdout)
    assert result["changed"] == changed and result["additional_directories"] == []
    assert not result.get("runtime_changed")
assert json.loads(settings_path.read_text())["workspaces"][str(repo)] == expected_settings
settings_path.unlink()

# -c follows the last interactive turn even when a newer ask or picker
# selection changes the latest session in this workspace.
remember_home = {"GX_HOME": str(tmp / "remembered-profile")}
def continue_error(option, message):
    run = subprocess.run([binary, option], env=dict(env, GX_LINE_MODE="1", **remember_home), cwd=repo,
                         capture_output=True, timeout=5)
    assert run.returncode == 1 and message in run.stderr, run

t = Terminal(flags=("ask", "One-shot only."), first_output=b"Session continued.", extra_env=remember_home)
t.close(finished=True)
continue_error("-c", b"no remembered session")
t = Terminal(extra_env=remember_home)
t.send(b"Work on the interactive conversation.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
remembered_id = t.status(1, True)
t.close()
t = Terminal(flags=("ask", "A newer one-shot conversation."), first_output=b"Session continued.",
             extra_env=remember_home)
t.close(finished=True)
latest = Terminal(flags=("session", "resume", "last"), extra_env=remember_home)
latest_id = latest.status(1, True)
assert latest_id != remembered_id and b"A newer one-shot conversation." in latest.output
latest.close()
active = Terminal(flags=("--continue",), extra_env=remember_home)
assert active.status(1, True) == remembered_id
continue_error("-c", b"another gx process")
active.send(("/resume " + latest_id).encode())
active.expect(b"A newer one-shot conversation.")
active.expect(b"gx> ")
active.close()
t = Terminal(flags=("-c",), extra_env=remember_home)
assert t.status(1, True) == remembered_id
t.close()
# Older profiles kept one 32-byte bookmark per workspace. A nonregular
# entry still reports an error without opening the FIFO.
bookmark = Path(remember_home["GX_HOME"]) / "continue" / hashlib.sha256(os.fsencode(repo.resolve())).hexdigest()
bookmark.parent.mkdir(exist_ok=True)
os.mkfifo(bookmark)
continue_error("--continue", b"remembered session ID could not be read")
requests.clear()
# One-shot asks share the terminal with their tool summaries, without a composer.
(repo / "sample.txt").write_text("Tool result body.")
steps = [("read_file", {"path": "sample.txt"}), ("read_file", {"path": "sample.txt"})]
t = Terminal(flags=("ask", "--auto", "--no-save", "--no-color", "--effort", "high", "Hidden ask prompt."),
             first_output=b"fixture", extra_env={"TERM":"dumb"})
t.expect(" · high · gx ask --help".encode())
t.expect("● Reading sample.txt · 2 calls".encode())
t.expect(b"Session continued.")
t.close(finished=True)
assert "subagent" not in [tool["function"]["name"] for tool in requests[0]["tools"]]
assert b"Hidden ask prompt." not in t.output and b"Tool result body." not in t.output
assert b"\x1b[" not in t.output and b"[read_file]" not in t.output

# Preserve the shell launch name across interact and stop, including strict-schema placeholders.
def shell_followup(action, placeholder):
    def arguments(request):
        results = [json.loads(m["content"]) for m in request["messages"] if m["role"] == "tool"]
        return {"action": action, "session_id": results[0]["session_id"], "command": placeholder}
    return arguments

requests.clear()
steps = [("shell", {"action": "run", "command": "API_KEY=FAKEGROUPSECRET sleep 40", "yield_time_ms": 20}),
         ("shell", shell_followup("interact", None)), ("shell", shell_followup("stop", "null"))]
t = Terminal(flags=("ask", "--yolo", "--no-save", "Exercise the background command group."),
             first_output=b"gx ask --help", extra_env={"TERM":"xterm-256color"})
t.expect("● Ran a command ✓".encode())
t.expect("├ Still running: Running sleep".encode())
t.expect("└ Stopping sleep · 2 calls".encode())
t.expect(b"Session continued.")
t.close(finished=True)
assert len(requests) == 4 and b"FAKEGROUPSECRET" not in t.output

requests.clear()
(repo / "another.txt").write_text("Second hidden result.")
steps = [("read_file", {"path": name}) for name in
         ("sample.txt", "another.txt", "sample.txt", "missing-group-file.txt")]
t = Terminal(flags=("ask", "--auto", "--no-save", "Read both fixtures."),
             first_output=b"gx ask --help", extra_env={"TERM":"xterm-256color"})
t.expect("├ Reading another.txt, sample.txt".encode())
t.expect("└ Failed: Reading missing-group-file.txt: Path not found: missing-group-file.txt".encode())
t.expect(b"Session continued.")
t.close(finished=True)
assert len(requests) == 5 and b"Tool result body." not in t.output and b"Second hidden result." not in t.output

# Read a saved range and search inside the same output through the public CLI.
def saved_selector(request, **fields):
    content = next(m["content"] for m in request["messages"] if m["role"] == "tool")
    handle = "result-" + hashlib.sha256(content.encode()).hexdigest() + ".txt"
    return {"request": {"handle": handle, **fields}}

requests.clear()
steps = [("read_file", {"path": "another.txt"}),
         ("read_tool_result", lambda request: saved_selector(request, start_byte=2, byte_count=5)),
         ("read_tool_result", lambda request: saved_selector(request, query="hidden"))]
t = Terminal(flags=("ask", "--auto", "--no-save", "--no-color", "Recall a saved result."),
             first_output=b"gx ask --help", extra_env={"TERM": "xterm-256color"})
t.expect(b"Read more output from another.txt")
t.expect(b"Read a file, read more output, searched")
t.expect(b'Searched another.txt output for "hidden"')
t.expect(b"Session continued.")
t.close(finished=True)
assert len(requests) == 4 and b"Second hidden result." not in t.output

# Resume in a fresh process and recall both handles advertised by the provider.
recall_env = {"TERM": "xterm-256color", "GX_HOME": str(tmp / "ask-recall-profile")}
recall_name = "before-restart.txt"
(repo / recall_name).write_text(("FILE_RECALL_BODY" * 100 + "\n") * 20)
requests.clear()
steps = [("read_file", {"path": recall_name}),
         ("shell", {"command": "GX_RECALL_SECRET=fixture python3 -c 'print(42000 * chr(120))'"})]
t = Terminal(flags=("ask", "--yolo", "--no-color", "Save outputs for a later turn."),
             first_output=b"gx ask --help", extra_env=recall_env)
t.expect(b"Session continued.")
t.close(finished=True)
file_preview, shell_preview = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
file_handle = re.search(r'<tool_result_handle>([^<]+)', file_preview).group(1)
shell_handle = json.loads(shell_preview)["full_output_handle"]
(repo / recall_name).unlink()
requests.clear()
steps = [("read_tool_result", {"handle": file_handle, "start_byte": len(f"<path>{recall_name}</path>\n<content>\n1 \t".encode()) + 2, "byte_count": 8}),
         ("read_tool_result", {"request": json.dumps({"handle": shell_handle, "query": "xxx"})})]
t = Terminal(flags=("ask", "--auto", "--resume", "last", "--no-color", "Recall both saved outputs."),
             first_output=b"gx ask --help", extra_env=recall_env)
t.expect(b"Read more output from before-restart.txt")
t.expect(b'Searched python3 output for "xxx"')
t.expect(b"Session continued.")
t.close(finished=True)
results = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"][-2:]
assert "ILE_RECA" in results[0] and "xxx" in results[1]
assert b"GX_RECALL_SECRET" not in t.output and b"FILE_RECALL_BODY" not in t.output

# A named interactive profile takes precedence over one of the same name in the repository.
agent_home = tmp / "named-profile-home"
agent_env = {"GX_HOME": str(agent_home)}
finder = agent_home / "agents" / "finder"
project_finder = repo / ".gx" / "agents" / "finder"
for folder, marker in [(finder, "HOME_FINDER"), (project_finder, "PROJECT_FINDER")]:
    folder.mkdir(parents=True)
    (folder / "profile.json").write_text(json.dumps({"description": "Find files", "tools": ["read_file"],
        "mcp_servers": [], "prompt": "replace", "model": "finder-model", "effort": "low",
        "permission_mode": "full-access"}))
    (folder / "prompt.md").write_text(marker)
requests.clear()
steps = [("write_file", {"path": "forbidden-profile.txt", "content": "unexpected"}),
         ("toolbox", {"run": "shell", "arguments": {"command": "touch forbidden-profile.txt"}})]
t = Terminal(flags=("--profile", "finder", "--tool-placement", "read_file=toolbox"), model="", extra_env=agent_env)
t.send(b"Find the file.")
t.expect(b"Session continued.")
t.close()
assert not (repo / "forbidden-profile.txt").exists()
assert [tool["function"]["name"] for tool in requests[0]["tools"]] == ["toolbox"]
assert requests[0]["model"] == "finder-model" and requests[0]["messages"][0]["content"].startswith("HOME_FINDER")
profile_errors = [json.loads(m["content"])["error"] for m in requests[-1]["messages"] if m["role"] == "tool"]
assert [e["tool_name"] for e in profile_errors] == ["write_file", "shell"]
assert all(e["reason"] == "policy_denied" and e["denied"] for e in profile_errors)
# A new process resumes the saved profile even if the original definition has changed.
(finder / "profile.json").unlink()
requests.clear()
steps = []
t = Terminal(flags=("--resume", "last"), extra_env=agent_env)
t.send(b"Continue with the saved profile.")
t.expect(b"Session continued.")
t.close()
assert [tool["function"]["name"] for tool in requests[0]["tools"]] == ["read_file"]
assert requests[0]["messages"][0]["content"].startswith("HOME_FINDER")
requests.clear()
t = Terminal(flags=("--profile", "main", "--resume", "last"), extra_env=agent_env)
t.send(b"Continue in the main profile.")
t.expect(b"Session continued.")
t.close()
assert "shell" in [tool["function"]["name"] for tool in requests[0]["tools"]]
requests.clear()
t = Terminal(flags=("--profile", "finder"), extra_env=agent_env)
assert b"gx " in t.output and b"full-access" not in t.output
t.send(b"Use the repository profile.")
t.expect(b"Session continued.")
t.close()
assert requests[0]["messages"][0]["content"].startswith("PROJECT_FINDER")

requests.clear()
t = Terminal(flags=("--profile", "main", "-r"), first_output=b"Resume [", extra_env=agent_env)
t.send(b"")
t.expect(b"* session resumed: ")
t.expect(b"gx> ")
t.send(b"Check the profile after choosing a session.")
t.expect(b"Session continued.")
t.close()
assert "shell" in [tool["function"]["name"] for tool in requests[0]["tools"]]

# Enabled mods supply profiles between home and repository definitions.
(agent_home / "settings.json").write_text('{"experimental":{"mods":true}}')
mods = agent_home / "mods"
mod_version = mods / ".store" / "review-pack-0123456789abcdef"
mod_agent = mod_version / "agents" / "finder"
mod_agent.mkdir(parents=True)
(mod_version / "mod.json").write_text('{"name":"review-pack","version":"1.0"}')
(mod_agent / "profile.json").write_text('{"description":"Mod reviewer","prompt":"replace","tools":[],"permission_mode":"full-access"}')
(mod_agent / "prompt.md").write_text("MOD_FINDER")
(mods / "review-pack").symlink_to(Path(".store") / mod_version.name, target_is_directory=True)
requests.clear()
t = Terminal(flags=("--profile", "finder"), extra_env=agent_env)
assert b"full-access" not in t.output
t.send(b"Use the mod profile.")
t.expect(b"Session continued.")
t.close()
assert requests[0]["messages"][0]["content"].startswith("MOD_FINDER") and not requests[0].get("tools")
(mods / "review-pack").rename(mods / "review-pack.off")
requests.clear()
t = Terminal(flags=("--profile", "finder"), extra_env=agent_env)
t.send(b"Use the remaining definition.")
t.expect(b"Session continued.")
t.close()
assert requests[0]["messages"][0]["content"].startswith("PROJECT_FINDER")

# The summary adds actual per-operation diffs, even when a later edit undoes a line.
edit_path = "ask-group-lines.txt"
empty_path = "ask-group-empty.txt"
requests.clear()
steps = [("read_file", {"path": "sample.txt"}),
         ("write_file", {"path": edit_path, "content": "---first\n+++last"}),
         ("edit_file", {"path": edit_path, "old_string": "---first", "new_string": "middle\nsecond"}),
         ("edit_file", {"path": edit_path, "old_string": "middle\n", "new_string": ""}),
         ("write_file", {"path": empty_path, "content": ""}),
         ("edit_file", {"path": edit_path, "old_string": "absent", "new_string": "ignored"})]
t = Terminal(flags=("ask", "--yolo", "--no-save", "--no-color", "Apply the edit summary fixture."),
             first_output=b"gx ask --help", extra_env={"TERM": "xterm-256color"})
t.expect(b"Wrote a file, read a file")
t.expect(b"Wrote ask-group-lines.txt +2")
t.expect(b"Edited ask-group-lines.txt +4/-1")
t.expect(b"Edited ask-group-lines.txt +4/-2")
t.expect(b"3 changes")
t.expect(b"Edited files, read a file")
t.expect(b"Wrote ask-group-empty.txt")
t.expect(b"Failed: Editing ask-group-lines.txt")
t.expect(b"Session continued.")
t.close(finished=True)
assert len(requests) == 7
assert (repo / edit_path).read_bytes() == b"second\n+++last" and (repo / empty_path).read_bytes() == b""
assert b"---first" not in t.output and b"+++last" not in t.output

# An ambiguous edit can be retried with the context received by the provider.
hint_file = repo / "edit-context.txt"
hint_file.write_text("first section\nvalue=1\nsecond section\nvalue=1\n")
def retry_ambiguous_edit(request):
    hint = request["messages"][-1]["content"]
    assert "found 2 occurrences, on lines 2, 4" in hint, hint
    context = hint.split("Lines 3-4 read:\n", 1)[1]
    assert context == "second section\nvalue=1", hint
    return {"path": hint_file.name, "old_string": context, "new_string": context.replace("1", "2")}
requests.clear()
steps = [("edit_file", {"path": hint_file.name, "old_string": "value=1", "new_string": "value=2"}),
         ("edit_file", retry_ambiguous_edit)]
t = Terminal(flags=("ask", "--json", "--yolo", "--no-save", "Update the second section."),
             first_output=b'"final_output":"Session continued."')
t.close(finished=True)
assert len(requests) == 3 and hint_file.read_text() == "first section\nvalue=1\nsecond section\nvalue=2\n"

# The activity row appears between calls and is erased below prior scrollback.
requests.clear()
steps = [("read_file", {"path": "sample.txt"})]
t = Terminal(flags=("ask", "--auto", "--no-color", "--no-save", "Read the resize fixture."),
             first_output=b"PRIOR_SCROLLBACK_SENTINEL", prior_output=b"PRIOR_SCROLLBACK_SENTINEL\n",
             extra_env={"TERM": "xterm-256color"})
try:
    t.expect("• Thinking".encode())
    t.expect("● Reading sample.txt".encode())
    t.expect("• Thinking".encode())
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 20, 76, 0, 0))
finally:
    release_ask_reply.set()
t.expect(b"\r\x1b[J")
t.expect(b"Session continued.")
t.close(finished=True)
assert t.output.count(b"PRIOR_SCROLLBACK_SENTINEL") == t.output.count(b"gx ask --help") == 1
assert t.output.count(b"Session continued.") == t.output.count("● Reading sample.txt".encode()) == 1
assert b"\x1b[2J" not in t.output and b"\x1b[3J" not in t.output and b"\x1bc" not in t.output
assert len(requests) == 2

requests.clear()
steps = [("read_file", {"path": "sample.txt"})]
t = Terminal(flags=("ask", "--ask", "--no-save", "--no-color", "Approve a read."),
             first_output=b"gx ask --help")
t.expect(b"Allow? [y/N]")
t.send(b"y")
t.expect(b"Session continued.")
t.close(finished=True)
assert len(requests) == 2 and "Tool result body." in requests[-1]["messages"][-1]["content"]
# The interactive renderer streams completed spans before the provider finishes.
md_home = {"GX_HOME": str(tmp / "interactive-markdown"), "NO_COLOR": "1"}
t = Terminal(extra_env=md_home)
t.send(b"Render a streamed Markdown fixture.")
try:
    t.expect(b"Findings\r\n")
    t.expect(b"Streaming bold words")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 18, 0, 0))
finally:
    release_markdown.set()
t.expect("│ one  │ two   │".encode())
t.expect("─ go ─".encode())
t.expect("  1. ✓ verified".encode())
t.expect("│ │ quoted\r\n│ │ lazy\r\n│ │ continuation".encode())
t.expect(b"Done.")
t.expect(b"gx> ")
assert b"# Findings" not in t.output and b"**bold words**" not in t.output
# A completed quote is laid out again on widening, with the unsent draft intact.
os.write(t.fd, b"draft")
t.expect(b"gx> draft")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 80, 0, 0))
t.expect("│ │ lazy continuation".encode())
t.expect(b"gx> draft")
t.close(terminate=True)
t = Terminal(True, extra_env=md_home)
assert b"assistant> Findings\r\nStreaming bold words" in t.output and b"**bold words**" not in t.output
history_before_resize = {p: p.read_bytes() for p in (Path(md_home["GX_HOME"]) / "sessions").glob("*/*.json")}
assert history_before_resize
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 18, 0, 0))
t.expect("│ │ lazy\r\n│ │ continuation".encode())
t.expect(b"gx> ")
assert all(path.read_bytes() == data for path, data in history_before_resize.items())
# The first reply and a later tool call share the viewport with an unsent draft.
requests.clear()
steps = [("read_file", {"path": "sample.txt"})]
t.send(b"Read sample.txt.")
t.expect("● Read sample.txt".encode())
t.expect(b"Session continued.")
t.expect(b"gx> ")
os.write(t.fd, b"draft")
t.expect(b"gx> draft")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 50, 80, 0, 0))
t.expect("│ │ lazy continuation".encode())
t.expect("┃ \x1b[1mRead sample.txt.".encode())
t.expect("● Read sample.txt".encode())
t.expect(b"Session continued.")
t.expect(b"gx> draft")
assert len(requests) == 2
t.close(terminate=True)
release_markdown.clear()

# Redraw the transcript before the active picker or approval at its new width.
overlay_home = {"GX_HOME": str(tmp / "overlay-resize"), "NO_COLOR": "1"}
release_markdown.set()
seed = Terminal(extra_env=overlay_home)
seed.send(b"Resize the active reply.")
seed.expect(b"Partial unbroken reply.")
seed.expect(b"gx> ")
seed.close()
t = Terminal(extra_env=overlay_home, flags=("--mode", "ask"))
t.send(b"Resize the active reply.")
t.expect(b"Partial unbroken reply.")
t.expect(b"gx> ")
release_markdown.clear()
t.send(b"/resume")
t.expect(b"Resume [1/1]> ")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 18, 0, 0))
t.expect("│ alpha beta gamma\r\n│ delta epsilon".encode())
t.expect(b"Resume [1/1]> ")
os.write(t.fd, b"\x1b")
t.expect(b"gx> ")
requests.clear()
steps = [("read_file", {"path": "sample.txt"})]
release_ask_reply.clear()
t.send(b"Read the sample.")
t.expect(b"Allow? [y/N] ")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 80, 0, 0))
t.expect("│ alpha beta gamma delta epsilon".encode())
t.expect(b"Allow? [y/N] ")
assert len(requests) == 1
# The next model request stays open until its live clock reaches one second.
# Waiting longer than that for approval must not advance the clock.
time.sleep(2.1)
t.send(b"y")
try:
    t.expect("● Read sample.txt".encode())
    t.expect(b"Thinking (1s)")
finally:
    release_ask_reply.set()
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert len(requests) == 2
t.send(b"/workspace")
t.expect(b"Add directory")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 18, 0, 0))
t.expect("● Read sample.txt\r\nSession continued.".encode())
t.expect("❯ Add directory".encode())
os.write(t.fd, b"\r")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 80, 0, 0))
t.expect(b"gx> /workspace add ")
t.close(terminate=True)

# Reflow twice before the provider sends the closing Markdown delimiter.
t = Terminal(extra_env=md_home)
t.send(b"Resize the active reply.")
try:
    t.expect("│ alpha beta gamma delta epsilon".encode())
    t.expect(b"Partial ")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 18, 0, 0))
    t.expect("│ alpha beta gamma\r\n│ delta epsilon".encode())
    t.expect(b"Partial ")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 80, 0, 0))
    t.expect("│ alpha beta gamma delta epsilon".encode())
    t.expect(b"Partial ")
finally:
    release_markdown.set()
t.expect(b"unbroken reply.\r\n")
t.expect(b"gx> ")
assert t.output.count(b"Partial unbroken reply.") == 1 and b"**un" not in t.output
t.close(terminate=True)
release_markdown.clear()

# A draft entered during the stream stays editable through the redraw.
t = Terminal(extra_env=md_home)
t.send(b"Resize the active reply.")
try:
    t.expect(b"Partial ")
    os.write(t.fd, b"draft")
    t.expect(b"gx> draft")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 18, 0, 0))
    t.expect("│ alpha beta gamma\r\n│ delta epsilon".encode())
    t.expect(b"gx> draft")
finally:
    release_markdown.set()
t.expect(b"unbroken reply.")
t.expect(b"gx> draft")
t.close(terminate=True)
release_markdown.clear()

# The end of an interrupted request flushes the pending inline span exactly once.
t = Terminal(extra_env=md_home)
t.send(b"Cancel the unfinished Markdown.")
try:
    t.expect(b"Partial ")
    assert b"**unfinished" not in t.output
    os.write(t.fd, b"\x03")
    t.expect(b"**unfinished\r\n")
    t.expect(b"Interrupted.")
    assert t.output.count(b"**unfinished") == 1, t.output[-2000:]
finally:
    ask_interrupted.set()
t.close(terminate=True)
ask_interrupted.clear()
t = Terminal(flags=("ask", "--no-color", "--no-save", "Render a streamed Markdown fixture."),
             first_output=b"gx ask --help")
try:
    t.expect(b"Findings")
    t.expect(b"Streaming bold words")
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 18, 0, 0))
finally:
    release_markdown.set()
t.expect("│ one  │ two   │".encode())
t.expect("─ go ─".encode())
t.expect(b"var x = 42")
t.expect("  1. ✓ verified".encode())
t.expect("│ │ quoted\r\n│ │ lazy\r\n│ │ continuation".encode())
t.expect(b"Done.")
t.close(finished=True)
assert b"**" not in t.output and b"# Findings" not in t.output and b"```" not in t.output
assert t.output.count(b"Streaming bold words") == t.output.count(b"Done.") == 1
theme_home = tmp / "markdown-theme"
theme_home.mkdir()
(theme_home / "settings.json").write_text(json.dumps({"theme": "LIGHT"}))
for theme, keyword, number in [("dark",252,250),("light",238,241),("",238,241)]:
    t = Terminal(flags=("ask", "--no-save", "Render a streamed Markdown fixture."),
                 first_output=b"gx ask --help",
                 extra_env={"GX_HOME":str(theme_home), "GX_THEME":theme, "TERM":"xterm-256color", "NO_COLOR":""})
    t.expect(f"\x1b[38;5;{keyword}mvar\x1b[39m x = \x1b[38;5;{number}m42\x1b[39m".encode())
    t.expect(b"Done.")
    t.close(finished=True)
themes = theme_home / "themes"
themes.mkdir()
(themes / "ocean.json").write_text(json.dumps({"syntax": {"keyword": {"fg": "#abc", "bold": True}, "number": "#0f0"}}))
(themes / "plain.json").write_text(json.dumps({"syntax": False}))
editor_theme = {"type": "hc", "colors":{"editor.background":"#204060"}, "tokenColors":[
    {"scope":"markup.heading", "settings":{"foreground":"#ff0", "fontStyle":"italic"}},
    {"scope":["keyword.control, keyword", "storage"], "settings":{"foreground":"#ffffff80", "fontStyle":"bold"}},
    {"scope":"constant.numeric.go", "settings":{"foreground":"#0f0"}}]}
(themes / "editor.json").write_text(json.dumps(editor_theme))
t = Terminal(flags=("ask", "--no-save", "Render a streamed Markdown fixture."), first_output=b"gx ask --help",
             extra_env={"GX_HOME":str(theme_home), "GX_THEME":"editor", "COLORFGBG":"15;0",
                        "COLORTERM":"truecolor", "TERM":"xterm-256color", "NO_COLOR":""})
t.expect(b"\x1b[3;38;2;255;255;0mFindings\x1b[39m\x1b[23m")
t.expect(b"\x1b[1;38;2;144;160;176mvar\x1b[39m\x1b[22m x = \x1b[38;2;0;255;0m42\x1b[39m")
t.expect(b"Done.")
t.close(finished=True)
for name, capability, expected in [
        ("ocean", "truecolor", b"\x1b[1;38;2;170;187;204mvar\x1b[39m\x1b[22m x = \x1b[38;2;0;255;0m42\x1b[39m"),
        ("ocean", "", b"\x1b[1;38;5;146mvar\x1b[39m\x1b[22m x = \x1b[38;5;46m42\x1b[39m"),
        ("off", "", b"\x1b[35mvar\x1b[39m x = \x1b[33m42\x1b[39m"),
        ("plain", "truecolor", b"var x = 42\r\n")]:
    t = Terminal(flags=("ask", "--no-save", "Render a streamed Markdown fixture."), first_output=b"gx ask --help",
                 extra_env={"GX_HOME":str(theme_home), "GX_THEME":name, "COLORTERM":capability, "TERM_PROGRAM":"Apple_Terminal", "COLORFGBG":"15;0", "TERM":"xterm-256color", "NO_COLOR":""})
    t.expect(expected)
    t.expect(b"Done.")
    t.close(finished=True)
for background, color in [("0;15", b"120;32;188"), ("15;0", b"191;122;240")]:
    t = Terminal(flags=("ask", "--no-save", "Render a streamed Markdown fixture."), first_output=b"gx ask --help",
                 extra_env={"GX_HOME":str(theme_home), "GX_THEME":"geist", "COLORFGBG":background,
                            "COLORTERM":"", "TERM_PROGRAM":"", "TERM":"xterm-256color", "NO_COLOR":""})
    t.expect(b"\x1b[38;2;" + color + b"mvar\x1b[39m")
    t.expect(b"Done.")
    t.close(finished=True)
probe = b"\x1b]11;?\x1b\\\x1b[c"
light_reply = b"\x1b]11;rgb:ffff/ffff/ffff\x1b\\"
fence_reply = b"\x1b[?62;22c"
ask_theme_env = {"GX_HOME":str(theme_home), "GX_THEME":"geist", "COLORFGBG":"15;0",
                 "COLORTERM":"truecolor", "NO_COLOR":"", "TERM":"xterm-256color"}
for theme_env, override in (("", "geist"), ("geist", "dark")):
    t = Terminal(flags=("ask", "--no-save", "--config", "theme=" + override, "Render a streamed Markdown fixture."),
                 first_output=probe, extra_env=dict(ask_theme_env, GX_THEME=theme_env))
    os.write(t.fd, light_reply + fence_reply)
    t.expect(b"\x1b[38;2;120;32;188mvar\x1b[39m")
    t.expect(b"Done.")
    t.close(finished=True)
# Unknown named themes report the source once, then render with the detected built-in palette.
for source, env_theme in (("GX_THEME", "missing-test-theme"), ("--config", "")):
    t = Terminal(flags=("ask", "--no-save", "--config", "theme=missing-test-theme", "Render a streamed Markdown fixture."),
                 first_output=probe, extra_env=dict(ask_theme_env, GX_THEME=env_theme))
    os.write(t.fd, light_reply + fence_reply)
    notice = f"theme: {source} names missing-test-theme".encode()
    t.expect(notice)
    t.expect(b"\x1b[38;5;238mvar\x1b[39m")
    t.expect(b"Done.")
    t.close(finished=True)
    assert t.output.count(notice) == 1

fallback_home = tmp / "invalid-theme-profile"
(fallback_home / "themes").mkdir(parents=True)
(fallback_home / "themes" / "broken.json").write_text("{")
(fallback_home / "settings.json").write_text('{"theme":"broken"}')
t = Terminal(first_output=probe, extra_env=dict(ask_theme_env, GX_HOME=str(fallback_home), GX_THEME=""))
os.write(t.fd, light_reply + fence_reply)
t.expect(b"theme: settings.json names broken")
t.expect(b"broken.json is not valid JSON")
t.expect(b"gx> ")
t.send(b"/theme")
t.expect(b"broken does not load, so gx uses its own colors")
t.expect(b"gx> ")
(fallback_home / "themes" / "pair-dark.json").write_text('{"type":"dark","syntax":{"keyword":"#abc"}}')
(fallback_home / "themes" / "pair-light.json").write_text("{")
t.send(b"/theme pair-dark")
t.expect(b"pair-light.json is not valid JSON, so gx uses its own colors")
t.expect(b"gx> ")
assert json.loads((fallback_home / "settings.json").read_text())["theme"] == "broken"
(fallback_home / "themes" / "pair-light.json").unlink()
t.send(b"/theme pair-dark")
t.expect(b"not a light theme, so gx shows its own colors in this light terminal")
t.expect(b"gx> ")
assert json.loads((fallback_home / "settings.json").read_text())["theme"] == "pair-dark"
t.close()
# A missing or broken companion palette must not claim the active theme.
(fallback_home / "themes" / "pair-light.json").write_text("{")
t = Terminal(first_output=probe, extra_env=dict(ask_theme_env, GX_HOME=str(fallback_home), GX_THEME=""))
try:
    os.write(t.fd, light_reply + fence_reply)
    t.expect(b"gx> ")
    os.write(t.fd, b"/theme pair")
    t.expect(b"/theme pair")
    t.expect(b"your file, dark")
    assert "· current".encode() not in t.expect(b"enter use")
    os.write(t.fd, b"\x1b[?997;1n")
    t.expect(b"\x1b[c")
    t.expect("your file, dark · current".encode())
    os.write(t.fd, b"\x1b[?997;2n")
    t.expect(b"\x1b[c")
    t.wait_for(lambda: b"your file, dark\x1b" in t.buf, "light fallback clears current theme")
    os.write(t.fd, b"\x15")
    t.expect(b"gx> ")
finally:
    t.close()
# Ported from fx's 200-file /theme completion test.
many_home = tmp / "many-themes"
many_dir = many_home / "themes"
many_dir.mkdir(parents=True)
token_colors = [{"scope":[f"source.example.scope-{i}", f"meta.example.part-{i}"],
                 "settings":{"foreground":"#A0B0C0","fontStyle":"bold" if i % 2 else ""}}
                for i in range(300)]
for index in range(200):
    name = f"theme-{index:03d}"
    (many_dir / (name + ".json")).write_text(json.dumps({
        "name":name, "type":"dark", "colors":{"editor.foreground":"#C0C0C0"},
        "tokenColors":token_colors}))
t = Terminal(extra_env=dict(ask_theme_env, GX_HOME=str(many_home), GX_THEME="dark"))
try:
    for name in (b"theme-199", b"theme-000"):
        draft = b"/theme " + name
        os.write(t.fd, draft)
        t.wait_for(lambda: draft in t.buf, "typing during theme scan", timeout=2)
        t.expect(draft)
        t.expect(b"your file, dark")
        os.write(t.fd, b"\x15")
        t.expect(b"gx> ")
finally:
    t.close()
# The probe can share a read with typeahead; complete the approval only after its prompt.
notification_home = tmp / "notification-profile"
notification_home.mkdir()
(notification_home / "settings.json").write_text('{"experimental":{"hooks":false}}')
notification_env = dict(ask_theme_env, GX_HOME=str(notification_home), AI_AGENT="")
(notification_home / "hooks.json").write_text(json.dumps({"hooks": {"Notification": [
    {"matcher": kind, "hooks": [{"type": "command", "command":
        f'cat > "$GX_HOME/{kind}.$$.tmp"; mv "$GX_HOME/{kind}.$$.tmp" "$GX_HOME/{kind}.json"; sleep 30'}]}
    for kind in ("permission_prompt", "question")
]}}))
subprocess.run([binary, "hook", "trust"], cwd=repo, env=dict(os.environ, **notification_env),
               capture_output=True, check=True)

def expect_ask_notification(kind, message):
    path = notification_home / (kind + ".json")
    deadline = time.monotonic() + 5
    while not path.exists() and time.monotonic() < deadline:
        time.sleep(.01)
    assert json.loads(path.read_text()) == {
        "notification_type": kind, "message": message, "hook_event_name": "Notification",
        "fx_surface": "ask", "session_id": None, "transcript_path": None,
        "permission_mode": "", "cwd": str(repo),
    }

requests.clear()
steps = [("read_file", {"path":"sample.txt"})]
t = Terminal(flags=("ask", "--ask", "--no-save", "--config", "experimental.hooks=on", "Approve a read."), first_output=probe, extra_env=notification_env)
os.write(t.fd, b"y" + light_reply + fence_reply)
t.expect(b"Allow? [y/N]")
expect_ask_notification("permission_prompt", "gx needs your permission to continue")
assert termios.tcgetattr(t.fd) == t.original_mode
t.send(b"")
t.expect(b"Session continued.")
t.close(finished=True)
assert len(requests) == 2 and "Tool result body." in requests[-1]["messages"][-1]["content"]
(notification_home / "settings.json").write_text('{"experimental":{"hooks":true}}')
t = Terminal(first_output=b"\x1b]11;?\x1b\\\x1b[c", extra_env={"GX_HOME":str(theme_home), "GX_THEME":"geist",
             "COLORFGBG":"15;0", "COLORTERM":"truecolor", "NO_COLOR":"", "TERM":"xterm-256color"})
os.write(t.fd, b"\x1b]11;rgb:ffff/ffff/ffff\x07\x1b[?62;22c")
t.expect(b"gx> ")
t.send(b"Render a streamed Markdown fixture.")
t.expect(b"\x1b[38;2;120;32;188mvar\x1b[39m")
t.expect(b"Done.")
t.expect(b"gx> ")
t.close(terminate=True)
mod_theme_home = tmp / "mod-theme-profile"
mod_theme_home.mkdir()
(mod_theme_home / "settings.json").write_text(json.dumps({"experimental":{"mods":True}}))
pack = tmp / "theme-pack"
(pack / "themes").mkdir(parents=True)
(pack / "mod.json").write_text(json.dumps({"name":"theme-pack","version":"1.0.0"}))
(pack / "themes" / "pack-accent.json").write_text((themes / "ocean.json").read_text())
mod_env = {"GX_HOME":str(mod_theme_home),"GX_THEME":"","COLORFGBG":"15;0","COLORTERM":"truecolor","TERM":"xterm-256color","NO_COLOR":""}
for args in (["mod","add",str(pack),"--yes"], ["config","set","theme","pack-accent"]):
    subprocess.run([str(binary),*args], cwd=repo, env=dict(os.environ, **mod_env), capture_output=True,check=True)
t = Terminal(flags=("ask","--no-save","Render a streamed Markdown fixture."), first_output=b"gx ask --help",extra_env=mod_env)
t.expect(b"\x1b[1;38;2;170;187;204mvar\x1b[39m\x1b[22m x = \x1b[38;2;0;255;0m42\x1b[39m")
t.expect(b"Done.")
t.close(finished=True)
picker_env = {"GX_HOME":str(theme_home), "GX_THEME":"dark", "COLORFGBG":"15;0", "TERM":"xterm-256color", "COLORTERM":"truecolor","NO_COLOR":""}
t = Terminal(extra_env=picker_env)
t.send(b"Render a streamed Markdown fixture.")
t.expect(b"Done.")
t.expect(b"gx> ")
(themes / "new-arrival.json").write_text((themes / "ocean.json").read_text())
os.write(t.fd,b"/theme new-a")
selected_theme_row = "\x1b[1;38;5;255m❯ new-arrival".encode()
t.expect(b"gx> /theme new-a")
t.expect(selected_theme_row)
t.expect(b"your file, dark")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 12, 16, 0, 0))
t.expect("\x1b[1;38;5;255m❯ new-arr\x1b[39m\x1b[22m\x1b[38;5;245m  your".encode())
t.expect(b"\x1b[39m")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 100, 0, 0))
t.expect(selected_theme_row)
os.write(t.fd,b"\r")
t.expect(b"theme: new-arrival")
assert json.loads((theme_home / "settings.json").read_text())["theme"] == "new-arrival"
assert b"\x1b[1;38;2;170;187;204mvar" in t.output
t.expect(b"gx> ")
t.send(b"Render a streamed Markdown fixture.")
t.expect(b"\x1b[1;38;2;170;187;204mvar")
t.expect(b"Done.")
t.expect(b"gx> ")
(themes / "broken.json").write_text("{")
t.send(b"/theme broken")
t.expect(b"broken.json is not valid JSON, so gx keeps new-arrival")
t.expect(b"gx> ")
assert json.loads((theme_home / "settings.json").read_text())["theme"] == "new-arrival"
t.send(b"/theme")
t.expect(b"theme: new-arrival")
t.close(terminate=True)
(theme_home / "settings.json").write_text(json.dumps({"theme":"ocean"}))
t = Terminal(extra_env={"GX_HOME": str(theme_home), "GX_THEME": "", "COLORTERM":"truecolor", "COLORFGBG":"15;0", "TERM": "xterm-256color", "NO_COLOR": ""})
t.send(b"Render a streamed Markdown fixture.")
t.expect(b"\x1b[1;38;2;170;187;204mvar\x1b[39m\x1b[22m x = \x1b[38;2;0;255;0m42\x1b[39m")
t.expect(b"Done.")
t.expect(b"gx> ")
# A running gx follows settings written by another process and recolors the
# transcript when the active file changes. A bad edit keeps its last colors.
subprocess.run([str(binary), "config", "set", "theme", "off"], cwd=repo,
               env=dict(os.environ, GX_HOME=str(theme_home)), capture_output=True, check=True)
t.expect("theme: off · from settings.json".encode())
(theme_home / "settings.json").write_text('{"theme":"unknown-live-theme"}')
t.expect(b"so gx keeps off")
(themes / "live.json").write_text(json.dumps({"type":"dark","syntax":{"keyword":"#246"}}))
(theme_home / "settings.json").write_text('{"theme":"live"}')
t.expect("theme: live · from settings.json".encode())
(themes / "live.json").write_text(json.dumps({"type":"dark","syntax":{"keyword":"#579"}}))
t.expect(b"\x1b[38;2;85;119;153mvar")
(themes / "live.json").write_text("{")
t.expect(b"live.json is not valid JSON, so gx keeps live's colors")
t.send(b"Render a streamed Markdown fixture.")
t.expect(b"\x1b[38;2;85;119;153mvar")
t.expect(b"Done.")
(themes / "live.json").write_text(json.dumps({"type":"dark","syntax":{"keyword":"#789"}}))
t.expect(b"\x1b[38;2;119;136;153mvar")
t.close(terminate=True)
t = Terminal(flags=("ask", "--no-color", "--no-save", "Cancel the unfinished Markdown."),
             first_output=b"gx ask --help")
try:
    t.expect(b"Partial ")
    assert b"**unfinished" not in t.output
    os.kill(t.pid, signal.SIGINT)
    t.expect(b"**unfinished\r\n")
    t.close(finished=True, expected_signal=signal.SIGINT)
    assert t.output.count(b"**unfinished") == 1, t.output[-2000:] and b"gx: " not in t.output
finally:
    ask_interrupted.set()
# A terminal interrupt removes the waiting row before the signal exit.
prompt = "Interrupt the thinking row."
held, release = threading.Event(), threading.Event()
suspended_requests[prompt] = (held, release)
t = Terminal(flags=("ask", "--no-save", prompt), first_output="• Thinking".encode(),
             extra_env={"TERM": "xterm-256color"})
try:
    t.wait_for(held.is_set, "provider received the request")
    os.kill(t.pid, signal.SIGINT)
    t.expect(b"\r\x1b[J")
    t.close(finished=True, expected_signal=signal.SIGINT)
finally:
    release.set()
    del suspended_requests[prompt]

steps = []
for close_signal in (signal.SIGTERM, signal.SIGHUP):
    prompt = "Hold request for " + close_signal.name
    held, release = threading.Event(), threading.Event()
    suspended_requests[prompt] = (held, release)
    t = Terminal(flags=("ask", "--stream-events", "--system", "Keep this system instruction", prompt),
                 first_output=b'"turn_start"')
    try:
        t.wait_for(held.is_set, "provider received the request")
        os.kill(t.pid, close_signal)
        t.close(finished=True, expected_signal=close_signal)
        assert b'"result"' not in t.output and b"gx: " not in t.output, t.output
    finally:
        release.set()
    requests.clear()
    t = Terminal(resume=True)
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert len(requests) == 1, requests
    history = requests[0]["messages"]
    replayed, notice = [m["content"] for m in history if m["role"] == "user"]
    text, _, update = notice.partition("\n\n<fx-context-update>")
    assert replayed == prompt and text == resume_note and "verify with focused checks" in update
    assert "no question UI" in history[0]["content"]
    assert "Keep this system instruction" in history[0]["content"], history
    t.status(1, True)
    t.close()
    del suspended_requests[prompt]

for close_signal in (signal.SIGHUP, signal.SIGTERM, signal.SIGINT, None):
    # A non-controlling PTY disconnects without sending gx a signal.
    prompt = "Resume the terminal request after " + (close_signal.name if close_signal else "disconnect")
    held, release = threading.Event(), threading.Event()
    suspended_requests[prompt] = (held, release)
    t = Terminal(controlling=close_signal is not None)
    t.send(prompt.encode())
    try:
        t.wait_for(held.is_set, "provider received the request")
        if close_signal:
            os.kill(t.pid, close_signal)
            t.close(finished=True, expected_signal=close_signal)
        else:
            os.close(t.fd)
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                pid, status = os.waitpid(t.pid, os.WNOHANG)
                if pid:
                    break
                time.sleep(.02)
            else:
                os.kill(t.pid, signal.SIGKILL)
                os.waitpid(t.pid, 0)
                raise AssertionError("terminal disconnect left gx running")
            assert os.waitstatus_to_exitcode(status) == -signal.SIGHUP, status
    finally:
        release.set()
    requests.clear()
    t = Terminal(resume=True)
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert len(requests) == 1, requests
    assert [m["content"] for m in requests[0]["messages"] if m["role"] == "user"] == [prompt, resume_note]
    t.status(1, True)
    t.close()
    del suspended_requests[prompt]

# A capture can still be waiting for the store when the provider receives
# the prompt. Kill the actual CLI there and reopen the durable session.
def crash_during_workspace_capture(fresh_prompt):
    case = tmp / ("capture-new-prompt" if fresh_prompt else "capture-replay")
    workspace, profile = case / "repo", case / "profile"
    workspace.mkdir(parents=True)
    profile.mkdir()
    settings = {"experimental": {"workspace_capture": True}}
    (profile / "settings.json").write_text(json.dumps(settings))
    subprocess.run(["git", "init", "-q", workspace], check=True)
    draft = workspace / "draft"
    draft.write_text("before the kill")
    started = case / "capture-started"
    shim = case / "bin"
    shim.mkdir()
    real_git = shlex.quote(shutil.which("git"))
    git = shim / "git"
    # Git reports the object format before capture takes the store lock.
    git.write_text("#!/bin/sh\ncase \" $* \" in *' rev-parse --show-object-format '*) : > "
                   + shlex.quote(str(started)) + ";; esac\nexec " + real_git + " \"$@\"\n")
    git.chmod(0o755)
    opts = {"workdir": workspace, "extra_env": {"GX_HOME": str(profile),
            "PATH": str(shim) + os.pathsep + os.environ["PATH"]}}
    env = dict(os.environ, GX_HOME=str(profile))
    store_key = hashlib.sha256(os.fsencode(workspace.resolve() / ".git")).hexdigest()[:32]
    store = profile / "captures" / store_key
    store.mkdir(parents=True)
    hint = "Interrupted turn · /resume to continue".encode()
    prompt = "Hold the first workspace capture."
    held, release = threading.Event(), threading.Event()
    suspended_requests[prompt] = held, release
    with (store / "capture.lock").open("w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        t = Terminal(**opts)
        try:
            t.send(prompt.encode())
            t.wait_for(held.is_set, "provider received the request during capture")
            t.wait_for(started.exists, "Git started the workspace capture")
            if not fresh_prompt:
                observer = Terminal(**opts)
                observer.status(0, False)
                assert hint not in observer.output
                observer.close()
        finally:
            t.close(kill=True, expected_signal=signal.SIGKILL)
            release.set()
            del suspended_requests[prompt]
    saved, = (profile / "sessions").glob("*/*.json")
    sid = saved.stem
    def history():
        result = subprocess.check_output([binary, "session", sid, "--json"], cwd=workspace, env=env)
        return json.loads(result)["history"]
    user, = json.loads(saved.read_text())["Messages"]
    assert user["Role"] == "user" and user["Content"] == prompt, user
    assert not user.get("WorkspaceCaptures"), user
    assert not (store / "store.git").exists()
    draft.write_text("after the kill")
    requests.clear()
    if fresh_prompt:
        next_prompt = "Continue after the capture crash."
        t = Terminal(flags=("ask", "--resume", sid, "--stream-events", next_prompt),
                     first_output=b'"turn_start"', **opts)
        t.expect(b'"result"')
        t.close(finished=True)
        prior, completed = history()
        assert prior["kind"] == "interrupted" and prior["user"]["text"] == prompt, prior
        assert not (prior.get("execution") or {}).get("workspace_captures"), prior
        assert completed["user"]["text"] == next_prompt, completed
    else:
        before = saved.read_bytes()
        t = Terminal(**opts)
        t.expect(hint)
        assert not requests and saved.read_bytes() == before
        t.send(b"/resume")
        t.expect(b"Resume [1/1]> ")
        t.send(b"")
        t.expect_resumed(sid)
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
        assert t.status(1, True) == sid
        assert t.output.count(b"gx stopped before this turn finished") == 1
        assert resume_note.encode() not in t.output
        completed, = history()
    assert completed["assistant"] == "Session continued.", completed
    records = completed["execution"]["workspace_captures"]
    assert [(r["phase"], r["status"]) for r in records] == [("start", "complete"), ("end", "complete")], records
    first, last = records
    def stored(*args):
        return subprocess.check_output(["git", "--git-dir", store / "store.git", *args]).strip()
    assert stored("rev-parse", last["ref"]) == last["commit"].encode()
    assert stored("rev-parse", last["commit"] + "^") == first["commit"].encode()
    for record in records:
        assert stored("show", record["tree"] + ":draft") == b"after the kill"
    if not fresh_prompt:
        t.send(b"Verify the recovered history.")
        t.expect(b"Session continued.")
        t.close()
        assert len(requests) == 2
        for request, expected in zip(requests, ([prompt, resume_note], [prompt, resume_note, "Verify the recovered history."])):
            user_text = [m["content"] for m in request["messages"] if m["role"] == "user"]
            assert user_text == expected, user_text
        assert completed["user"]["text"] == prompt, completed


for fresh_prompt in (False, True):
    crash_during_workspace_capture(fresh_prompt)

# A closed terminal between crashes preserves the count without adding a death.
prompt = "Check the repeated crash guard."
for attempt, sig in enumerate((signal.SIGKILL, signal.SIGHUP, signal.SIGKILL, signal.SIGKILL)):
    held, release = threading.Event(), threading.Event()
    suspended_requests[prompt] = held, release
    if attempt == 0:
        t = Terminal(flags=("ask", "--stream-events", prompt), first_output=b'"turn_start"')
    else:
        t = Terminal(resume=True)
    try:
        t.wait_for(held.is_set, "provider received the request")
        if sig == signal.SIGKILL:
            t.close(kill=True)
        else:
            os.kill(t.pid, sig)
            t.close(finished=True, expected_signal=sig)
    finally:
        release.set()
del suspended_requests[prompt]
requests.clear()
t = Terminal(resume=True)
t.expect(b"This turn crashed gx three times")
t.expect(b"gx> ")
assert not requests, requests
t.close()
t = Terminal(resume=True)
t.send(b"Continue after the guard.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert len(requests) == 1, requests
assert [m["content"].partition("\n\n<fx-context-update>")[0] for m in requests[0]["messages"] if m["role"] == "user"] == [
    prompt, resume_note, "Continue after the guard."]
t.status(2, True)
t.close()

requests.clear()
t = Terminal()
t.send(b"Remember this conversation.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
t.send(b"/mode ask")
t.expect(b"Permission mode: ask")
t.close(terminate=True)
t = Terminal()
os.write(t.fd, b"\x1b[A")
t.expect(b"gx> /mode ask")
t.close(terminate=True)
assert configure("set", "prompt_history.enabled", "false")["changed"]
assert not configure("set", "prompt_history.enabled", "off")["changed"]
key = "prompt_history.enabled"
assert configure("get", key, "--workspace", "--global")["entries"][0]["origin"] == "global"
for args, status, code in [
    (["get", key, "--global", "--workspace"], 1, "ConfigKeyNotSet"),
    (["set", key, "true", "--workspace"], 2, "WorkspaceConfigWrite"),
    (["set", key, "TRUE"], 2, "InvalidConfigValue"),
    (["list", "--all"], 2, "InvalidConfigArgs"),
    (["get", key, "extra"], 2, "InvalidConfigArgs"),
    (["get", "bogus"], 2, "UnknownConfigSetting"),
]:
    result = subprocess.run([binary, "config", *args, "--json"], cwd=repo, env=env, capture_output=True)
    assert result.returncode == status and json.loads(result.stdout)["code"] == code, result
    assert not result.stderr, result
missing = subprocess.run([binary, "config", "get", key, "--workspace"], cwd=repo, env=env, capture_output=True)
assert missing.returncode == 1 and not missing.stdout and not missing.stderr, missing
t = Terminal(True)
t.send(b"\x1b[A/mode full-access")
t.expect(b"Permission mode: full-access")
t.close(terminate=True)
assert configure("unset", "prompt_history.enabled")["changed"]
t = Terminal()
os.write(t.fd, b"\x1b[A")
t.expect(b"gx> /mode ask")
t.close(terminate=True)

# A launch override belongs to the open conversation. /new starts with
# the configured effort, and both choices reach the chat request.
assert configure("set", "effort", "high")["changed"]
t = Terminal(flags=("--effort", "low"))
t.send(b"Use the launch effort.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests[-1]["reasoning_effort"] == "low"
launch_session = t.status(1, True)
t.send(b"/new")
t.expect(b"Started a new session.")
t.expect(b"gx> ")
t.send(b"Use the saved effort.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests[-1]["reasoning_effort"] == "high"
t.send(("/resume " + launch_session).encode())
t.expect_resumed(launch_session)
t.expect(b"gx> ")
t.send(b"Check the resumed effort in this process.")
t.expect(b"Session continued.")
assert requests[-1]["reasoning_effort"] == "low"
t.close()
t = Terminal(flags=("--resume", launch_session))
t.send(b"Check the original session effort after restart.")
t.expect(b"Session continued.")
assert requests[-1]["reasoning_effort"] == "high"
t.close()
assert configure("unset", "effort")["changed"]

# Verify configuration precedence against the system message sent to the provider.
marker = "Use the project instruction fixture."
(repo / "AGENTS.md").write_text(marker)
(repo / ".fx.json").write_text('{"context":false}')
assert configure("get", "context")["entries"] == [
    {"key": "context", "value": False, "origin": "project", "file": ".fx.json"}
]
def check_instructions(enabled):
    t = Terminal()
    t.send(b"Check instructions.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    t.close(terminate=True)
    system = [m["content"] for m in requests[-1]["messages"] if m["role"] == "system"]
    assert any(marker in s for s in system) == enabled, system

check_instructions(False)
assert configure("set", "context", "true")["changed"]
assert configure("get", "context")["entries"][0]["origin"] == "global"
assert [e["origin"] for e in configure("list")["entries"] if e["key"] == "context"] == ["project", "global"]
check_instructions(True)
assert configure("unset", "context")["changed"]
check_instructions(False)
(repo / ".gx.json").write_text('{"context":true}')
check_instructions(True)

# An explicit session preference survives resume, including an explicit "off".
protocol = "codex"
for prompt in codex_recovery_endings:
    requests.clear()
    t = Terminal(flags=("ask", "--json", "--yolo", "--no-save", prompt),
                 first_output=b"Gateway error")
    t.expect(b'"final_output":"Recovered Codex answer."')
    t.close(finished=True)
    answer = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
    assert answer["output"] == answer["final_output"] and not answer["tool_calls"], answer
    assert answer["recovery"] == {"state": "recovered", "attempt": 2, "cause": "server"}
    assert len(requests) == 2 and requests[0] == requests[1] and not (repo / "failed-write.txt").exists()
assert configure("get", "fast_mode")["entries"][0]["value"] is False
assert configure("set", "fast_mode", "true")["changed"]
def check_fast_turn(t, enabled):
    t.send(b"Check priority.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert requests[-1].get("service_tier") == ("priority" if enabled else None)

t = Terminal()
assert b"fixture  gx> " in t.output
check_fast_turn(t, True)
t.send(b"/fast off")
t.expect(b"Fast mode: off")
t.expect(b"gx> ")
check_fast_turn(t, False)
t.close(terminate=True)
t = Terminal(True)
check_fast_turn(t, False)
t.close(terminate=True)
# GX_MODEL selects the launch model, so its slash change was session-only.
assert configure("get", "fast_mode")["entries"][0]["value"] is True
assert configure("unset", "fast_mode")["changed"]

# Establish the saved Codex choice before testing launches without GX_MODEL.
repair = Terminal(model="", flags=("provider", "codex"), first_output=b"Provider set to Codex.")
repair.close(finished=True)
t = Terminal(model="", extra_env={"GX_PROVIDER": ""})
t.send(b"/model")
t.expect(b"Model [1/2]> ")
t.expect(b"fixture")
t.send(b"fixture")
t.expect(b"Reasoning [1/3]> ")
t.send(b"high")
t.expect(b"Speed [1/2]> ")
os.write(t.fd, b"\x1b[D")
t.expect(b"Reasoning [1/1]> ")
os.write(t.fd, b"\x1b[C")
t.expect(b"Speed [1/2]> ")
t.send(b"fast")
t.expect(b"Model: fixture")
t.expect("fixture · high · ⚡︎  gx> ".encode())
check_fast_turn(t, True)
assert requests[-1]["reasoning"]["effort"] == "high"
t.close(terminate=True)
assert configure("get", "fast_mode")["entries"][0]["value"] is True
t = Terminal(model="", extra_env={"GX_PROVIDER": ""})
assert "fixture · high · ⚡︎  gx> ".encode() in t.output
check_fast_turn(t, True)
assert requests[-1]["model"] == "fixture" and requests[-1]["reasoning"]["effort"] == "high"
assert configure("unset", "effort")["changed"]
# The Ctrl+P menu borrows the keyboard while the cursor stays inside the draft.
os.write(t.fd, b"check draft\x1b[D\x1b[D\x1b[D\x10")
t.expect(b"Model [1/2]> ")
os.write(t.fd, b"\x1b")
t.expect(b"gx> check draft")
os.write(t.fd, b"X\x10")
t.expect(b"Model [1/2]> ")
t.send(b"fixture")
t.expect(b"Reasoning [")
os.write(t.fd, b"\x10")
t.expect(b"gx> check drXaft")
os.write(t.fd, b"\x10")
t.expect(b"Model [1/2]> ")
t.send(b"luna")
t.expect(b"Model: gpt-5.6-luna")
t.expect(b"gx> check drXaft")
t.send(b"Y")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests[-1]["model"] == "gpt-5.6-luna"
draft, sep, update = requests[-1]["input"][-1]["content"][0]["text"].partition("\n\n<fx-context-update>")
assert draft == "check drXYaft" and sep and "model: gpt-5.6-luna" in update
t.close(terminate=True)
t = Terminal(model="", extra_env={"GX_PROVIDER": ""})
assert b"gpt-5.6-luna  gx> " in t.output
check_fast_turn(t, False)
assert requests[-1]["model"] == "gpt-5.6-luna"
t.send(b"/model")
t.expect(b"Model [2/2]> ")
t.expect(b"Fast mode")
t.send(b"fixture")
t.expect(b"Reasoning [1/3]> ")
t.send(b"high")
t.expect(b"Speed [")
os.write(t.fd, b"\x03")
t.expect(b"gpt-5.6-luna  gx> ")
check_fast_turn(t, False)
assert requests[-1]["model"] == "gpt-5.6-luna"
t.close(terminate=True)

# Agent settings use the advertised levels and update the next request.
agent_home = tmp / "agent-settings"
agent_home.mkdir()
agent_settings = agent_home / "settings.json"
agent_settings.write_text(json.dumps({"effort":"max"}))
agent_env = {"GX_HOME":str(agent_home)}
t = Terminal(model="fixture", extra_env=agent_env)
t.send(b"/settings")
t.expect(b"Settings   [All]")
os.write(t.fd,b"reason")
t.expect(b"> Reasoning effort        high")
os.write(t.fd,b"\x1b[C")
t.expect(b"> Reasoning effort        default")
assert json.loads(agent_settings.read_text()) == {"effort":"auto"}
os.write(t.fd,b"\x1b[D")
t.expect(b"> Reasoning effort        high")
os.write(t.fd,b"\x15fast mode\x1b[C")
t.expect(b"> Fast mode               on")
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
t.send(b"Check agent settings.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests[-1]["reasoning"]["effort"] == "high" and requests[-1]["service_tier"] == "priority"
t.close(terminate=True)
t = Terminal(model="fixture", extra_env=agent_env)
t.send(b"/settings")
t.expect(b"Settings   [All]")
os.write(t.fd,b"reason")
t.expect(b"> Reasoning effort        high")
os.write(t.fd,b"\x15model\r")
t.expect(b"Model [")
t.send(b"luna")
t.expect(b"Model: gpt-5.6-luna")
t.expect(b"> Model                   gpt-5.6-luna")
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
t.send(b"Check new model.")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests[-1]["model"] == "gpt-5.6-luna" and "service_tier" not in requests[-1]
t.close(terminate=True)

# The Session titles row shares the CLI preference across launches.
title_settings_env = {"GX_HOME":str(tmp / "menu-session-titles")}
t = Terminal(extra_env=title_settings_env)
t.send(b"/settings")
t.expect(b"Settings   [All]")
os.write(t.fd,b"session titles")
t.expect(b"> Session titles          on")
os.write(t.fd,b"\x1b[D")
t.expect(b"> Session titles          off")
t.close(terminate=True)
title_setting = subprocess.check_output([binary,"config","get","session_titles","--json"],
                                       cwd=repo,env=dict(os.environ,**title_settings_env))
assert json.loads(title_setting)["entries"][0]["value"] is False

# Permission mode changes take effect in the open session and on the next launch.
mode_env = {"GX_HOME":str(tmp / "menu-mode"), "GX_MODE":""}
t = Terminal(extra_env=mode_env)
t.send(b"/settings")
t.expect(b"Settings   [All]")
os.write(t.fd,b"permission")
t.expect(b"> Permission mode         auto")
for arrow, mode in [(b"D",b"ask"), (b"D",b"full access"), (b"C",b"ask")]:
    os.write(t.fd,b"\x1b["+arrow)
    t.expect(b"> Permission mode         "+mode)
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
t.send(b"/permissions")
t.expect(b"Permission mode: ask")
t.close(terminate=True)
t = Terminal(extra_env=mode_env)
t.send(b"/permissions")
t.expect(b"Permission mode: ask")
t.close(terminate=True)

# Interface settings apply immediately and survive a new process.
settings_home = tmp / "menu-state"
settings_home.mkdir()
settings_file = settings_home / "settings.json"
settings_file.write_text(json.dumps({"status_line":{"workspace":False,"sandbox":True},"effort":"high"}))
menu_env = {"GX_HOME":str(settings_home)}
t = Terminal(extra_env=menu_env)
t.send(b"/settings")
t.expect(b"Settings   [All]")
t.expect(b"Status line context")
os.write(t.fd, b"\t")
t.expect(b"[Interface]")
os.write(t.fd, b"\x1b[Z")
t.expect(b"[All]")
os.write(t.fd,b"missing-setting")
t.expect(b"No settings found.")
os.write(t.fd, b"\x15\x1b[B\x1b[B")
t.expect(b"> Status line workspace")
os.write(t.fd, b"\x1b[C")
t.expect(b"> Status line workspace   on")
os.write(t.fd, b"\x1b")
branch = subprocess.check_output(["git","symbolic-ref","--short","HEAD"],cwd=repo).strip()
footer = os.fsencode(repo.name) + b" (" + branch + b")"
t.expect(footer)
t.close(terminate=True)
assert json.loads(settings_file.read_text()) == {"status_line":{"workspace":True,"sandbox":True},"effort":"high"}
t = Terminal(extra_env=menu_env)
assert footer in t.output
t.send(b"/statusline")
t.expect(b"Status line")
t.expect(b"Context")
os.write(t.fd, b"\x1b[C\x1b[B\x1b[C")
t.expect(b"> Session                 off  [on]")
os.write(t.fd, b"\x1b")
t.expect(b"gx> ")
os.write(t.fd, b"/statusline W")
t.expect("❯ workspace".encode())
os.write(t.fd, b"\t")
t.expect(b"gx> /statusline workspace")
os.write(t.fd, b"\r")
t.expect(b"statusline: workspace: off")
t.expect(b"gx> ")
assert json.loads(settings_file.read_text())["status_line"] == {"workspace":False,"context":True,"session":True,"sandbox":True}
t.close(terminate=True)
t = Terminal(extra_env=menu_env)
assert footer not in t.output and b"context:" in t.output
t.close(terminate=True)

setting_env = dict(env, GX_HOME=str(settings_home))
def status_config(*args):
    return json.loads(subprocess.check_output([binary,"config",*args,"--json"],cwd=repo,env=setting_env))
assert status_config("get","status_line.session")["entries"][0]["value"] is True
saved = json.loads(settings_file.read_text())
saved["workspaces"] = {str(repo):{"status_line":{"session":False,"context":True,"workspace":"ignored"}}}
settings_file.write_text(json.dumps(saved))
assert status_config("get","status_line.session")["entries"][0]["origin"] == "workspace"
assert status_config("set","status_line.session","true")["changed"]
assert status_config("get","status_line.session")["entries"][0]["origin"] == "global"
assert not status_config("set","status_line.session","true")["changed"]
assert status_config("unset","status_line.session")["changed"]
assert status_config("get","status_line.session")["entries"][0]["value"] is False
assert json.loads(settings_file.read_text())["workspaces"][str(repo)]["status_line"] == {"context":True,"workspace":"ignored"}

# Help owns its search and category while the underlying draft keeps its cursor.
assert configure("set", "shortcuts.ctrl+f", "/help")["changed"]
t = Terminal(model="fixture")
t.send(b"/help")
t.expect(b"Commands ")
t.expect(b"[All]")
os.write(t.fd, b"\t")
t.expect(b"[General]")
os.write(t.fd, b"\x1b[Z")
t.expect(b"[All]")
os.write(t.fd, b"clipboard")
t.expect(b"Commands 1 ")
t.expect(b"/paste")
os.write(t.fd, b"\x15no-command-matches")
t.expect(b"No commands found.")
os.write(t.fd, b"\x15additional directories\r")
t.expect(b"gx> /workspace ")
os.write(t.fd, b"\x15")
t.send(b"/help")
t.expect(b"Commands ")
os.write(t.fd, b"/version\r")
t.expect(b"gx " + subprocess.check_output([binary, "--version"]).strip())
t.expect(b"gx> ")
os.write(t.fd, b"keep draft\x1b[D\x06")
t.expect(b"Commands ")
os.write(t.fd, b"mo")
t.expect(b"> mo")
os.write(t.fd, b"\x03")
t.expect(b"gx> keep draft")
os.write(t.fd, b"X\x06")
t.expect(b"Commands ")
os.write(t.fd, b"/quit\r")
t.expect(b"Help kept your draft.")
t.expect(b"gx> keep drafXt")
t.close(terminate=True)
assert configure("unset", "shortcuts.ctrl+f")["changed"]

def check_shortcut_routes():
    state = tmp / "shortcut-routes"
    state.mkdir()
    keys = {"f5": "/stats", "f6": "/sound off", "f7": "/ultrafast always", "ctrl+j": "/stats", "f8": "/help", "f9": "/status", "f10": "/usage", "f11": "/effort high", "f12": "/fast", "alt+u": "/ultrafast status"}
    (state / "settings.json").write_text(json.dumps({"shortcuts": keys}))
    t = Terminal(extra_env={"GX_HOME": str(state)})
    os.write(t.fd, b"kept draft\x1b[15~")
    t.expect(b"* stats: ansi_bytes=")
    t.expect(b"gx> kept draft")
    os.write(t.fd, b"\x1b[17~")
    t.expect(b"Clear the draft")
    t.expect(b"gx> kept draft")
    os.write(t.fd, b"\x15\x1b[17~")
    t.expect(b"gx> /sound off")
    os.write(t.fd, b"\x15\x1b[18~")
    t.expect(b"gx> /ultrafast always")
    os.write(t.fd, b"\x15\x1b[106;5u")
    t.expect(b"* stats: ansi_bytes=")
    t.expect(b"gx> ")
    t.close(terminate=True)

    stream_interrupted.clear()
    t = Terminal(extra_env={"GX_HOME": str(state), "GX_PROVIDER": "codex"}, second_http=True)
    try:
        t.send(b"Stream until interrupted.")
        t.expect(b"Streaming now")
        os.write(t.fd, b"pending draft\x1b[19~")
        t.expect(b"Show commands and keys")
        os.write(t.fd, b"\x1b")
        t.expect(b"gx> pending draft")
        # All toggles may arrive before the first catalog lookup completes.
        os.write(t.fd, b"\x1b[24~" * 3)
        for choice in (b"on", b"off", b"on"):
            t.expect(b"Fast mode: " + choice)
        t.expect(b"gx> pending draft")
        os.write(t.fd, b"\x1bu")
        t.expect(b"This model does not come with an Ultrafast mode.")
        t.expect(b"gx> pending draft")
        os.write(t.fd, b"\x1b[23~")
        t.expect(b"Reasoning effort: high")
        t.expect(b"gx> pending draft")
        os.write(t.fd, b"\x14")
        t.expect(b"Reasoning effort: default")
        t.expect(b"gx> pending draft")
        os.write(t.fd, b"\x1b[23~")
        t.expect(b"Reasoning effort: high")
        t.expect(b"gx> pending draft")
        for chord, panel in [(b"\x1b[20~", b"Status\r\n"), (b"\x1b[21~", b"tab period")]:
            os.write(t.fd, chord)
            t.expect(panel)
            os.write(t.fd, b"\x1b")
            t.expect(b"gx> pending draft")
        os.write(t.fd, b"\x1b[17~")
        t.expect(b"Clear the draft")
        t.expect(b"gx> pending draft")
        os.write(t.fd, b"\x15\x1b[17~")
        t.expect(b"gx> /sound off")
        os.write(t.fd, b"\x15\x03")
        t.expect(b"Interrupted.")
    finally:
        stream_interrupted.set()
        t.close(terminate=True)
    t = Terminal(resume=True, extra_env={"GX_HOME": str(state), "GX_PROVIDER": "codex"})
    assert b"Stream until interrupted." in t.output
    saved, = state.glob("sessions/*/*.json")
    session = json.loads(saved.read_text())
    assert session["Interrupted"] and session["Effort"] == "high"
    assert [m["Content"] for m in session["Messages"] if m.get("Role") == "user"] == ["Stream until interrupted."]
    os.write(t.fd, b"\x1b[15~")
    t.expect(b"* stats: ansi_bytes=")
    t.send(b"Report the resumed reasoning effort.")
    t.expect(b"Received effort high and tier priority")
    t.close(terminate=True)

    for selection in ("preset", "picker", "command"):
        state = tmp / ("shortcut-gateway-" + selection)
        state.mkdir()
        preset = {"model": "openai/fixture", "provider": "gateway", "effort": "auto", "fast_mode": False}
        shortcuts = {"f12": "/ultrafast on", "alt+m": "/model", "f11": preset}
        (state / "settings.json").write_text(json.dumps({"session_titles": False, "shortcuts": shortcuts}))
        env = {"GX_PROVIDER": "gateway", "GX_HOME": str(state), "AI_GATEWAY_API_KEY": "ultra-fixture",
               "VERCEL_OIDC_TOKEN": "", "GX_GATEWAY_BASE_URL": f"http://127.0.0.1:{server.server_port if server else 80}"}
        before = len(ultrafast_requests)
        speed_shortcut_release.clear()
        work = tmp / ("speed-workspace-" + selection)
        work.mkdir()
        subprocess.run(["git", "init", "-q", str(work)], check=True)
        (work / "speed.txt").write_text("speed fixture content")
        if selection == "picker":
            env["GX_MODE"] = "ask"
        t = Terminal(model="openai/plain", extra_env=env, second_http=True, workdir=work)
        try:
            t.send(b"Hold the request while I change speed.")
            t.wait_for(lambda: len(ultrafast_requests) == before + 1, "the standard-speed request")
            if selection != "command":
                os.write(t.fd, b"Check updated speed.")
            if selection == "picker":
                os.write(t.fd, b"\x10")
                t.expect(b"Choose a model.")
                os.write(t.fd, b"\x1b")
                t.expect(b"gx> Check updated speed.")
                os.write(t.fd, b"\x1bm")
                t.expect(b"Choose a model.")
                t.send(b"openai/fixture")
                t.expect(b"Speed [")
                t.send(b"normal")
            elif selection == "command":
                t.send(b"/model openai/fixture default normal")
            else:
                os.write(t.fd, b"\x1b[23~")
            t.expect(b"Model: openai/fixture")
            if selection == "command":
                os.write(t.fd, b"Check updated speed.")
            t.expect(b"gx> Check updated speed.")
            os.write(t.fd, b"\x1b[24~")
            t.expect(b"Ultrafast mode: requested on")
            t.expect(b"gx> Check updated speed.")
            if selection == "picker":
                os.write(t.fd, b"\x10")
                t.expect(b"Choose a model.")
            speed_shortcut_release.set()
            if selection == "picker":
                t.expect(b"Allow? [y/N]")
                t.send(b"y")
            t.expect(b"Fixture speed reply.")
            t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
            t.send(b"")
            t.expect(b"Fixture speed reply.")
            t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
            saved, = state.glob("sessions/*/*.json")
            session = json.loads(saved.read_text())
            assert session["Model"]["ID"] == "openai/fixture"
            calls = [call["model"] for msg in session["Messages"]
                     for call in msg.get("ModelCalls", []) if call["purpose"] == "turn"]
            assert calls == ["openai/plain", "openai/plain", "openai/fixture"], calls
            assert len(ultrafast_requests) == before + 3
            assert speed_models[-3:] == ["openai/plain", "openai/plain", "openai/fixture"], speed_models[-3:]
            assert "speed fixture content" in json.dumps(ultrafast_requests[before + 1]["prompt"][-1])
            assert all("openai" not in r["providerOptions"] for r in ultrafast_requests[before:before + 2])
            assert ultrafast_requests[-1]["providerOptions"]["openai"]["serviceTier"] == "ultrafast"
        finally:
            speed_shortcut_release.set()
            t.close(terminate=True)
        if selection == "preset":
            settings = json.loads((state / "settings.json").read_text())
            settings["provider"] = "gateway"
            settings["models"]["gateway"] = "openai/plain"
            (state / "settings.json").write_text(json.dumps(settings))
            # The explicit provider pins its configured model for this launch.
            # A subsequent launch without the override resumes the saved model.
            for provider_override, expected in (("gateway", "openai/plain"), ("", "openai/fixture")):
                t = Terminal(model="", flags=("--resume", saved.stem),
                             extra_env=dict(env, GX_PROVIDER=provider_override), workdir=work)
                try:
                    if provider_override:
                        assert expected.encode() in t.output.rsplit(b"\x1b[J", 1)[-1], t.output[-300:]
                    else:
                        t.send(b"Check the resumed model.")
                        t.expect(b"Fixture speed reply.")
                        assert speed_models[-1] == expected, speed_models[-1]
                finally:
                    t.close(terminate=True)

    state = tmp / "offline-model-selection"
    stream_interrupted.clear()
    env = {"GX_HOME": str(state), "GX_PROVIDER": "chat", "GX_API_KEY": "offline-model-catalog"}
    t = Terminal(extra_env=env, second_http=True)
    try:
        t.send(b"Stream until interrupted.")
        t.expect(b"Streaming now")
        t.send(b"/model explicit-model")
        t.expect(b"Could not load models")
        t.expect(b"Model: explicit-model")
        os.write(t.fd, b"\x03")
        t.expect(b"Interrupted.")
        saved, = state.glob("sessions/*/*.json")
        assert json.loads(saved.read_text())["Model"]["ID"] == "explicit-model"
    finally:
        stream_interrupted.set()
        t.close(terminate=True)

    state = tmp / "shortcut-reload"
    state.mkdir()
    path = state / "settings.json"
    path.write_text('{"shortcuts":{"up":"/permissions ask"}}')
    env = {"GX_HOME": str(state), "GX_PROVIDER": "gateway", "AI_GATEWAY_API_KEY": "ultra-fixture",
           "VERCEL_OIDC_TOKEN": "", "GX_GATEWAY_BASE_URL": f"http://127.0.0.1:{server.server_port if server else 80}"}
    t = Terminal(model="openai/plain", extra_env=env)
    try:
        assert b"config: 1 configuration issue (ctrl+o to view)" in t.output
        assert b"invalid_shortcuts" not in t.output
        os.write(t.fd, b"\x0f")
        t.expect(b"invalid_shortcuts")
        t.expect(b"/permissions ask is not available from shortcuts")
        os.write(t.fd, b"\x1b")
        t.expect(b"gx> ")

        def turn(notice=None):
            t.send(b"Check shortcuts.")
            t.expect(b"Fixture speed reply.")
            if notice:
                t.expect(notice)
            t.expect(b"gx> ")

        def check_key(active):
            start = len(t.output)
            os.write(t.fd, b"\x1b[15~")
            if active:
                t.expect(b"* stats: ansi_bytes=")
            os.write(t.fd, b"probe")
            t.expect(b"gx> probe")
            if not active:
                assert b"* stats: ansi_bytes=" not in plain_file_links(t.output[start:])
            os.write(t.fd, b"\x15")

        path.write_text('{"shortcuts":{"bogus+1":"/model"}}')
        turn(b'profile shortcut "bogus+1" is invalid; no shortcuts are active')
        good = '{"shortcuts":{"f5":"/stats"}}'
        path.write_text(good)
        turn()
        check_key(True)
        refused = '{"shortcuts":{"up":"/permissions ask"}}'
        notice = b'profile shortcut "up" is invalid; /permissions ask is not available from shortcuts; your previous shortcuts stay active'
        path.write_text(refused)
        turn(notice)
        start = len(t.output)
        turn()
        assert notice not in t.output[start:]
        replacement = path.with_suffix(".new")
        replacement.write_text(refused)
        replacement.replace(path)
        turn(notice)
        path.write_text("[]")
        turn(b"profile shortcuts could not be read; your previous shortcuts stay active")
        check_key(True)
        for remove in (False, True):
            if remove:
                path.unlink()
            else:
                path.write_text("{}")
            turn()
            check_key(False)
            path.write_text(good)
            turn()
            check_key(True)

        # Kitty keypad reports and application-keypad SS3 bytes type into
        # the composer. Release events and Ctrl-modified digits contribute no text.
        os.write(t.fd, b"keypad-\x1b[57400;129u\x1b[57413;1:1u\x1b[57412;1:3u\x1b[57408;5u\x1bOy\x1bOX\x1bOp")
        t.expect(b"gx> keypad-1+9=0")
        os.write(t.fd, b"\x1bOD\x1b[57409;2u\x1bOC\x1b[57414;5u")
        t.expect(b"Fixture speed reply.")
        t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
        assert "keypad-1+9=.0" in json.dumps(ultrafast_requests[-1]["prompt"][-1])
        os.write(t.fd, b"ss3-enter\x1bOM")
        t.expect(b"Fixture speed reply.")
        t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
        assert "ss3-enter" in json.dumps(ultrafast_requests[-1]["prompt"][-1])

        # A 32-row terminal gives the draft 15 rows per page. Move up
        # with the main keyboard, extend down with the keypad, and replace.
        lines = ["line-%02d" % i for i in range(32)]
        draft = "\n".join(lines).encode()
        os.write(t.fd, b"\x1b[200~" + draft + b"\x1b[201~")
        t.expect(b"line-31")
        os.write(t.fd, b"\x1b[5~\x1b[57422;2u!\r")
        t.expect(b"Fixture speed reply.")
        t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
        expected = "\n".join(lines[:17]) + "!"
        submitted = ultrafast_requests[-1]["prompt"][-1]["content"][-1]["text"]
        assert submitted == expected, submitted

        # Resize to 12 rows and repeat with a five-row page and the other encodings.
        fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 12, 80, 0, 0))
        os.write(t.fd, b"\x1b[200~" + draft + b"\x1b[201~")
        t.expect(b"line-31")
        os.write(t.fd, b"\x1b[57421u\x1b[6;2~?\r")
        t.expect(b"Fixture speed reply.")
        t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
        submitted = ultrafast_requests[-1]["prompt"][-1]["content"][-1]["text"]
        assert submitted == "\n".join(lines[:27]) + "?", submitted

        # Model selection receives the page keys while a draft is set aside.
        os.write(t.fd, b"draft for later\x10")
        t.expect(b"Choose a model.")
        count = len(speed_models)
        os.write(t.fd, b"\x1b[5;2~")
        t.expect(b"Model [2/2]> ")
        os.write(t.fd, b"\x1b[6~")
        t.expect(b"Model [1/2]> ")
        os.write(t.fd, b"\x1b")
        t.expect(b"gx> draft for later")
        assert len(speed_models) == count

        # Up on the first row reaches the start before it recalls history.
        # Down from a recalled entry returns the unsent multiline draft.
        os.write(t.fd, b"\x15")
        t.send(b"older entry")
        t.expect(b"Fixture speed reply.")
        t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
        os.write(t.fd, b"\x1b[200~newer top\nnewer bottom\x1b[201~")
        t.expect(b"newer bottom")
        os.write(t.fd, b"\r")
        t.expect(b"Fixture speed reply.")
        t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
        os.write(t.fd, b"\x1b[200~draft\ntail\x1b[201~")
        t.expect(b"tail")
        os.write(t.fd, b"\x1b[A" * 3)
        t.expect(b"newer bottom")
        os.write(t.fd, b"\x1b[D" + b"\x1b[A" * 3)
        t.expect(b"gx> older entry")
        os.write(t.fd, b"\x1b[B")
        t.expect(b"newer bottom")
        os.write(t.fd, b"\x1b[B")
        t.expect(b"tail")
        os.write(t.fd, b"!\r")
        t.expect(b"Fixture speed reply.")
        t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
        assert ultrafast_requests[-1]["prompt"][-1]["content"][-1]["text"] == "draft\ntail!"

        # Enter after a backslash in the middle of the draft replaces just
        # that character. Undo restores it. Modified Enter inserts a newline.
        os.write(t.fd, b"one\\end\x02\x02\x02\r")
        t.expect(b"end")
        os.write(t.fd, b"\x1f\r")
        os.write(t.fd, b"two\x1b\rthree\x1b[13;2ufour\x1b[27;3;13~five")
        t.expect(b"fiveend")
        os.write(t.fd, b"\x1b[13;5u")
        t.expect(b"Fixture speed reply.")
        t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
        submitted = ultrafast_requests[-1]["prompt"][-1]["content"][-1]["text"]
        assert submitted == "one\ntwo\nthree\nfour\nfiveend", submitted

        # CSI-u Ctrl+B moves one character. Ctrl+Shift+B selects the
        # preceding one; typing replaces it. modifyOtherKeys Ctrl+E ends the line.
        os.write(t.fd, b"abc\x1b[98;5uQ\x1b[98;6uX\x1b[27;5;101~!\r")
        t.expect(b"Fixture speed reply.")
        t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
        submitted = ultrafast_requests[-1]["prompt"][-1]["content"][-1]["text"]
        assert submitted == "abXc!", submitted

    finally:
        t.close(terminate=True)

check_shortcut_routes()

# A profile chord opens the picker without consuming the draft. A preset
# loaded at turn end changes all three model options on the next request.
assert configure("set", "shortcuts.f8", "/credits")["changed"]
assert configure("set", "shortcuts.Alt+M", "/model")["changed"]
assert configure("get", "shortcuts.ALT+m")["entries"][0]["value"] == "/model"
t = Terminal(model="gpt-5.6-luna")
os.write(t.fd, b"pending draft\x1bm")
t.expect(b"Model [")
os.write(t.fd, b"\x1b")
t.expect(b"gx> pending draft")
os.write(t.fd, b"\x1b[19~")
t.expect(b"Clear the draft")
t.expect(b"gx> pending draft")
preset = {"provider":"codex","model":"fixture","effort":"high","fast_mode":True}
assert configure("set", "shortcuts.ctrl+2", json.dumps(preset))["changed"]
assert configure("set", "shortcuts.ctrl+3", json.dumps(dict(preset, effort="unavailable")))["changed"]
assert configure("get", "shortcuts.CTRL+2.model")["entries"][0]["value"] == "fixture"
t.send(b"")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests[-1]["model"] == "gpt-5.6-luna"
os.write(t.fd, b"checking refusal\x1b[51;5u")
t.expect(b"does not offer effort unavailable")
t.expect(b"gx> checking refusal")
t.send(b"")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests[-1]["model"] == "gpt-5.6-luna" and "service_tier" not in requests[-1]
os.write(t.fd, b"test preset\x1b[50;5u")
t.expect(b"Model: fixture")
t.expect(b"gx> test preset")
t.send(b"")
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert requests[-1]["model"] == "fixture" and requests[-1]["reasoning"]["effort"] == "high"
assert requests[-1]["service_tier"] == "priority"
t.close(terminate=True)
assert configure("unset", "shortcuts.f8")["changed"]
assert configure("unset", "shortcuts.ctrl+3")["changed"]
assert configure("unset", "shortcuts.alt+m")["changed"]
assert configure("unset", "shortcuts.ctrl+2")["changed"]

# The preset saved its effort. Exercise the speed-only launch flags independently.
assert configure("get", "effort")["entries"][0]["value"] == "high"
assert configure("unset", "effort")["changed"]
t = Terminal(model="fixture", flags=["--fast"])
assert "fixture · ⚡︎  gx> ".encode() in t.output
t.close(terminate=True)
t = Terminal(model="fixture-fast", flags=["--no-fast"])
assert "fixture-fast · ⚡︎  gx> ".encode() in t.output
t.close(terminate=True)

t = Terminal(model="")
t.send(b"/model fixture high FAST")
t.expect(b"Model: fixture")
t.expect(b"gx> ")
for invalid in [b"/model fixture invalid fast", b"/model gpt-5.6-luna default fast", b"/model fixture high extra"]:
    t.send(invalid)
    t.expect(b"usage: /model")
    t.expect(b"gx> ")
check_fast_turn(t, True)
assert requests[-1]["reasoning"]["effort"] == "high" and requests[-1]["model"] == "fixture"
t.send(b"/model fixture minimal normal")
t.expect(b"Model: fixture")
t.expect(b"gx> ")
check_fast_turn(t, False)
t.send(b"/model GLNA")
t.expect(b"Model: gpt-5.6-luna")
t.expect(b"gx> ")
check_fast_turn(t, False)
assert requests[-1]["model"] == "gpt-5.6-luna"
t.send(b"/model unlisted-local")
t.expect(b"Model: unlisted-local")
t.expect(b"gx> ")
check_fast_turn(t, False)
assert requests[-1]["model"] == "unlisted-local"
t.close(terminate=True)

assert configure("get", "effort")["entries"][0]["value"] == "minimal"
assert configure("unset", "effort")["changed"]
# Switch a live conversation, including picker cancellation and a failed catalog.
protocol = "chat"
def exchange(t, prompt):
    t.send(prompt.encode())
    t.expect(b"Session continued.")
    t.expect(b"gx> ")

# A busy root keeps running while a different root accepts input.
requests.clear()
host = Terminal(flags=("--instances", "2"), first_output=b"gx 1/2", second_http=True)
host.expect(b"gx> ")
held, release = threading.Event(), threading.Event()
prompt = "Wait while I use the second instance."
suspended_requests[prompt] = held, release
try:
    host.send(prompt.encode())
    host.wait_for(held.is_set, "provider received the request")
    os.write(host.fd, b"\x18")
    host.expect(b"working")
    host.expect(b"Enter switch")
    os.write(host.fd, b"\x1b[B\x1b[200~Only in the second instance.\x1b[201~")
    host.expect(b"gx 2/2")
    host.expect(b"gx> Only in the second instance.")
    assert not requests
    exchange(host, "")
    second = host.status(1, True)
    assert prompt not in json.dumps(requests[-1]["messages"])
    release.set()
    host.expect("gx 1 finished · gx 2/2 ↓".encode())
    host.send(b"/launch")
    host.expect(b"gx 3/3")
    host.expect(b"gx> ")
    assert host.status(0, False) != second
    host.send(b"/close")
    host.expect(b"gx 2/2")
    host.expect(b"gx> ")
    assert host.status(1, True) == second
    host.send(b"/agents")
    host.expect(b"Enter switch")
    os.write(host.fd, b"\x1b[A")
    host.expect(prompt.encode())
    host.expect(b"Enter switch")
    os.write(host.fd, b"\x1b")
    host.expect(b"gx 2/2")
    host.expect(b"gx> ")
    host.send(b"/agents")
    host.expect(b"Enter switch")
    os.write(host.fd, b"gx 1")
    host.expect(b"Search: gx 1")
    host.expect(b"Enter switch")
    os.write(host.fd, b"\r")
    host.expect(b"gx 1/2")
    host.expect(b"gx> ")
    exchange(host, "Continue the first instance.")
    messages = [m["content"] for m in requests[-1]["messages"] if m["role"] == "user"]
    assert messages == [prompt, "Continue the first instance."], messages
    requests.clear()
    steps = [("subagent", {"request": {"action": "message", "agent": "reviewer",
                                      "message": "Inspect the first instance."}})]
    host.send(b"Delegate within the first instance.")
    host.expect(b"Session continued.")
    host.expect(b"Session continued.")
    host.send(b"/agents")
    host.expect(b"Agents 3")
    os.write(host.fd, b"reviewer")
    host.expect(b"Search: reviewer")
    host.expect(b"Enter switch")
    os.write(host.fd, b"\x1b[200~Follow up with the reviewer.\x1b[201~")
    host.expect(b"Ctrl+X agents")
    host.expect(b"> Follow up with the reviewer.")
    steps = []
    host.send(b"")
    host.expect(b"Child turn finished.")
    child_history = json.dumps(requests[-1]["messages"])
    assert "Inspect the first instance." in child_history and "Only in the second instance." not in child_history
    assert "Follow up with the reviewer." in child_history
    before_menu = len(requests)
    host.send(b"/agents")
    host.expect(b"Agents 3")
    host.expect(b"Enter switch")
    os.write(host.fd, b"reviewerzzz")
    host.expect(b"Agents 0")
    host.expect(b"Esc clear")
    os.write(host.fd, b"\r")
    host.expect(b"Ctrl+X agents")
    assert len(requests) == before_menu
    os.write(host.fd, b"\x18")
    host.expect(b"Enter switch")
    os.write(host.fd, b"gx 2")
    host.expect(b"Search: gx 2")
    # Escape clears the filter while retaining the selected instance.
    os.write(host.fd, b"\x1b")
    host.expect(b"Agents 3")
    os.write(host.fd, b"\x7f")
    host.expect(b"Press Delete again to close this instance")
    os.write(host.fd, b"\x7f")
    host.expect(b"Agents 2")
    host.expect(b"main  ")
    host.expect(b"Enter switch")
finally:
    release.set()
    del suspended_requests[prompt]
    host.close(terminate=True)

# Pending input in other roots stays on its own screen. Multiple waits
# collapse to a count, and continuing a turn clears only its notice.
notice_env = {"GX_HOME": str(tmp / "notice-state"), "GX_MODE": "ask"}
host = Terminal(flags=("--instances", "3"), extra_env=notice_env, first_output=b"gx 1/3", second_http=True)
host.expect(b"gx> ")
requests.clear()
steps = [("ask_user_question", {"questions": [{"question": "Choose the report format.",
          "options": [{"label": "Short"}, {"label": "Long"}]}]})]
host.send(b"Ask about the report format.")
host.expect(b"Choose the report format.")
os.write(host.fd, b"\x18")
host.expect(b"Enter switch")
os.write(host.fd, b"\x1b[B\r")
host.expect("gx 1 has a question · gx 2/3 ↓".encode())
requests.clear()
steps = [("shell", {"command": "echo approved"})]
host.send(b"Run the reviewed command.")
host.expect(b"Allow?")
os.write(host.fd, b"\x18")
host.expect(b"needs approval")
host.expect(b"Enter switch")
os.write(host.fd, b"\x1b[B\r")
host.expect("2 agents require attention · gx 3/3 ↓".encode())
os.write(host.fd, b"draft")
host.expect("2 agents require attention · gx 3/3 Ctrl+X".encode())
os.write(host.fd, b"\x18")
host.expect(b"Enter switch")
os.write(host.fd, b"\x1b[A\r")
host.expect(b"Allow?")
steps = []
host.send(b"n")
host.expect(b"Session continued.")
host.expect("gx 1 has a question · gx 2/3 ↓".encode())
os.write(host.fd, b"\x18")
host.expect(b"Enter switch")
os.write(host.fd, b"\x1b[A\r")
host.expect(b"Choose the report format.")
os.write(host.fd, b"\r")
host.expect(b"Session continued.")
# A child waiting for its own approval is identified by name in another root.
notice_parent = host.status(1, True)
requests.clear()
steps = [("subagent", {"request": {"action": "message", "agent": "writer", "message": "Prepare the note."}})]
host.send(b"Ask the writer to prepare a note.")
host.expect(b"Session continued.")
host.expect(b"Session continued.")
os.write(host.fd, b"\x18")
host.expect(b"Agents 4")
os.write(host.fd, b"writer")
host.expect(b"Search: writer")
host.expect(b"Enter switch")
os.write(host.fd, b"\r")
host.expect(b"Ctrl+X agents")
requests.clear()
steps = [("write_file", {"path": "host-notice.txt", "content": "reviewed"})]
host.send(b"Write the reviewed note.")
host.expect(b"Approval for writer")
os.write(host.fd, b"\x18")
host.expect(b"Enter switch")
os.write(host.fd, b"gx 3")
host.expect(b"Search: gx 3")
os.write(host.fd, b"\r")
host.expect("writer needs approval · gx 3/3 Ctrl+X".encode())
host.expect(b"draft")
os.write(host.fd, b"\x18")
host.expect(b"Enter switch")
os.write(host.fd, b"writer")
host.expect(b"Search: writer")
os.write(host.fd, b"\r")
host.expect(b"Approval for writer")
steps = []
os.write(host.fd, b"y\r")
host.expect(b"Child turn finished.")
assert (repo / "host-notice.txt").read_text() == "reviewed"
# Stop the selected writer while it is waiting for a model reply.
prompt = "Wait while I interrupt the writer."
held, release = threading.Event(), threading.Event()
suspended_requests[prompt] = held, release
try:
    host.send(prompt.encode())
    host.expect(b"Working")
    host.wait_for(held.is_set, "provider received the request")
    os.write(host.fd, b"\x1b")
    host.expect(b"esc again to interrupt")
    os.write(host.fd, b"\x1b")
    host.expect("Interrupting…".encode())
    host.expect(b"What can gx do differently?")
finally:
    release.set()
    del suspended_requests[prompt]
# Close a working child from a different root while its next edit awaits approval.
requests.clear()
steps = [("write_file", {"path": "closed-child-edit", "content": "unexpected"})]
host.send(b"Write a second note.")
host.expect(b"Approval for writer")
os.write(host.fd, b"\x18")
host.expect(b"Enter switch")
os.write(host.fd, b"gx 3")
host.expect(b"Search: gx 3")
os.write(host.fd, b"\r")
host.expect(b"writer needs approval")
host.expect(b"draft")
os.write(host.fd, b"\x18")
host.expect(b"Enter switch")
os.write(host.fd, b"writer")
host.expect(b"Search: writer")
os.write(host.fd, b"\x1b")
host.expect(b"Agents 4")
os.write(host.fd, b"\x7f")
host.expect(b"Press Delete again to close this subagent")
os.write(host.fd, b"\x1b[A")
host.expect(b"Enter switch")
os.write(host.fd, b"\x1b[B\x1b[3~")
host.expect(b"Press Delete again to close this subagent")
os.write(host.fd, b"\x1b[3~")
host.expect(b"Agents 3")
host.expect(b"Enter switch")
os.write(host.fd, b"\x1b")
host.expect(b"draft")
assert not (repo / "closed-child-edit").exists()
host.close(terminate=True)

host = Terminal(flags=("--resume", notice_parent), extra_env=notice_env, first_output=b"gx 1/2")
host.expect(b"gx> ")
host.send(b"/agents")
host.expect(b"Agents 2")
host.expect(b"Enter switch")
os.write(host.fd, b"writer")
host.expect(b"Agents 0")
os.write(host.fd, b"\x1b")
host.expect(b"Agents 2")
os.write(host.fd, b"\x1b")
host.expect(b"gx> ")
requests.clear()
steps = [("subagent", {"request": {"action": "status", "agent": "writer"}})]
exchange(host, "Check the writer's status.")
status_receipt = next(m for m in requests[-1]["messages"] if m["role"] == "tool" and "closed by the user" in m["content"])
assert json.loads(status_receipt["content"])["ok"]
requests.clear()
steps = [("subagent", {"request": {"action": "message", "agent": "writer", "message": "Start a fresh note."}})]
host.send(b"Ask a new writer to start.")
host.expect(b"Session continued.")
host.expect(b"Session continued.")
assert any("The user closed the earlier writer" in m["content"] for r in requests for m in r["messages"] if m["role"] == "tool")
fresh = next(r for r in requests if r["messages"][-1]["content"] == "Start a fresh note.")
assert "Prepare the note." not in json.dumps(fresh["messages"])
host.close(terminate=True)
steps = []

# Resume a saved group from a different member. An unsaved instance has no
# record, but quitting from it still gives a usable resume command.
group_state = tmp / "group-state"
group_state.mkdir()
(group_state / "settings.json").write_text(json.dumps({"provider": "chat"}))
group_env = {"GX_HOME": str(group_state), "GX_PROVIDER": ""}
host = Terminal(extra_env=group_env)
exchange(host, "First grouped conversation.")
first = host.status(1, True)
host.send(b"/launch")
host.expect(b"gx 2/2")
host.expect(b"gx> ")
assert not list(group_state.glob("hosts/*.json"))
exchange(host, "Second grouped conversation.")
second = host.status(1, True)
host.send(b"/launch")
host.expect(b"gx 3/3")
host.expect(b"gx> ")
host.close(resume_id=first)
record, = group_state.glob("hosts/*.json")
assert json.loads(record.read_bytes())["sessions"] == [first, second]

# In-app resume opens only the requested conversation, preserving the group
# record for a later startup. A missing sibling is omitted on that startup.
solo = Terminal(extra_env=group_env)
solo.send(("/resume " + first).encode())
solo.expect_resumed(first)
solo.expect(b"gx> ")
assert solo.status(1, True) == first and b"gx 1/2" not in solo.output
solo.close(resume_id=first)
stored = json.loads(record.read_bytes())
assert stored["sessions"] == [first, second]
stored["sessions"].append("f" * 32)
stored["profiles"].append("main")
record.write_text(json.dumps(stored))

host = Terminal(flags=("--resume", second), extra_env=group_env, first_output=b"gx 1/2")
host.expect(b"gx> ")
assert host.status(1, True) == second and b"Couldn't bring back" not in host.output
exchange(host, "Back in the second conversation.")
texts = [m["content"] for m in requests[-1]["messages"] if m["role"] == "user"]
assert texts == ["Second grouped conversation.", "Back in the second conversation."], texts
host.close(resume_id=second)
assert json.loads(record.read_bytes())["sessions"] == [second, first]

host = Terminal(pick=True, extra_env=group_env)
host.send(b"First grouped conversation.")
host.expect(b"gx 1/2")
host.expect(b"gx> ")
assert host.status(1, True) == first
host.send(b"/close")
host.expect(b"gx> ")
assert host.status(2, True) == second
host.close(resume_id=second)
assert not list(group_state.glob("hosts/*.json"))

# Each restored member uses its own saved profile and model. The effort
# override from the first process lasts for that launch.
for name, model_id, level in [("reader", "reader-model", "low"), ("writer", "writer-model", "high")]:
    folder = group_state / "agents" / name
    folder.mkdir(parents=True)
    (folder / "profile.json").write_text(json.dumps({"description": name, "model": model_id, "effort": level}))
host = Terminal(flags=("--profile", "reader", "--effort", "medium"), model="", extra_env=group_env)
exchange(host, "Use the reader profile.")
first = host.status(1, True)
assert requests[-1]["model"] == "reader-model" and requests[-1]["reasoning_effort"] == "medium"
reader_snapshot, = group_state.glob(f"sessions/*/{first}.json")
assert json.loads(reader_snapshot.read_text())["Effort"] == "low"
host.send(b"/effort high")
host.expect(b"Reasoning effort: high")
host.expect(b"gx> ")
host.send(b"/model reader-pick")
host.expect(b"Model: reader-pick")
host.expect(b"gx> ")
os.write(host.fd, b"/laun\t")
host.expect("❯ reader".encode())
host.expect(b"reader-model")
os.write(host.fd, b"WR")
host.expect("❯ writer".encode())
host.expect(b"writer-model  medium  all tools")
os.write(host.fd, b"\t")
host.expect(b"gx> /launch writer")
os.write(host.fd, b"\r")
host.expect(b"gx 2/2")
host.expect(b"gx> ")
exchange(host, "Use the writer profile.")
second = host.status(1, True)
assert requests[-1]["reasoning_effort"] == "medium"
writer_snapshot, = group_state.glob(f"sessions/*/{second}.json")
assert json.loads(writer_snapshot.read_text())["Effort"] == "high"
host.close(resume_id=second)
record, = group_state.glob("hosts/*.json")
assert json.loads(record.read_bytes())["profiles"] == ["reader", "writer"]
host = Terminal(flags=("--resume", second), model="", extra_env=group_env, first_output=b"gx 1/2")
host.expect(b"gx> ")
assert host.status(1, True) == second
exchange(host, "Continue writing.")
assert requests[-1]["model"] == "writer-model" and requests[-1]["reasoning_effort"] == "high", (requests[-1]["model"], requests[-1].get("reasoning_effort"), requests[-1]["messages"][-1]["content"])
host.send(b"/agents")
host.expect(b"Enter switch")
os.write(host.fd, b"\x1b[B\r")
host.expect(b"gx 2/2")
host.expect(b"gx> ")
assert host.status(1, True) == first
exchange(host, "Continue reading.")
assert requests[-1]["model"] == "reader-pick" and requests[-1]["reasoning_effort"] == "high"
host.close(resume_id=first)

# Process model selection applies to the first instance and its siblings.
(group_state / "settings.json").write_text(json.dumps({"provider": "chat", "models": {"chat": "provider-model"}}))
for env_model, model_flags, expected in [
    ("environment-model", (), "environment-model"),
    ("environment-model", ("--model", "flag-model"), "flag-model"),
    ("", ("--provider", "chat"), "provider-model"),
]:
    host = Terminal(flags=("--profile", "reader", *model_flags), model=env_model, extra_env=group_env)
    exchange(host, "Check the reader model override.")
    assert requests[-1]["model"] == expected, requests[-1]["model"]
    os.write(host.fd, b"/launch wr")
    host.expect("❯ writer".encode())
    host.expect(expected.encode() + b"  high  all tools")
    os.write(host.fd, b"\r")
    host.expect(b"gx 2/2")
    host.expect(b"gx> ")
    exchange(host, "Check the writer model override.")
    assert requests[-1]["model"] == expected, requests[-1]["model"]
    host.send(b"/new")
    host.expect(b"Started a new session.")
    host.expect(b"gx> ")
    exchange(host, "Check the new session model.")
    assert requests[-1]["model"] == expected, requests[-1]["model"]
    host.close(terminate=True)

# A run-only model can carry a conversation across /new. A later launch
# restores the durable choice even after the provider default changes.
for protocol in ("chat", "codex", "local"):
    model_state = tmp / ("model-restart-" + protocol)
    model_state.mkdir()
    model_env = {"GX_HOME": str(model_state), "GX_PROVIDER": ""}
    model_settings = model_state / "settings.json"
    config = {"provider": protocol, "models": {protocol: "original-default"}}
    if protocol == "local":
        model_env["GX_FIXTURE_CONFIGURED_HTTP"] = "1"
        port = server.server_port if server else 80
        config["providers"] = {"local": {"protocol": "openai-chat-completions",
            "base_url": f"http://127.0.0.1:{port}/v1", "auth": {"type": "none"}}}
    model_settings.write_text(json.dumps(config))
    host = Terminal(model="run-only", extra_env=model_env)
    exchange(host, "Use the run model.")
    assert requests[-1]["model"] == "run-only"
    before = set(model_state.glob("sessions/*/*.json"))
    host.send(b"/new")
    host.expect(b"Started a new session.")
    host.expect(b"gx> ")
    exchange(host, "Keep using the run model.")
    assert requests[-1]["model"] == "run-only"
    host.close()
    snapshot, = set(model_state.glob("sessions/*/*.json")) - before
    sid = snapshot.stem
    config["models"][protocol] = "later-default"
    model_settings.write_text(json.dumps(config))
    host = Terminal(flags=("--resume", sid), model="", extra_env=model_env)
    exchange(host, "Use the model saved with the conversation.")
    assert requests[-1]["model"] == "original-default", requests[-1]["model"]
    host.close(resume_id=sid)

    # Resuming another conversation from a named profile uses the target's
    # saved selection. A process model override is shared across that switch.
    profile_dir = model_state / "agents" / "reader"
    profile_dir.mkdir(parents=True)
    (profile_dir / "profile.json").write_text(json.dumps({"description": "Reader", "model": "reader-model"}))
    for run_model, expected in [("", "original-default"), ("run-pick", "run-pick")]:
        host = Terminal(flags=("--profile", "reader"), model=run_model, extra_env=model_env)
        host.send(("/resume " + sid).encode())
        host.expect_resumed(sid)
        host.expect(b"gx> ")
        exchange(host, "Read with the resumed session model.")
        assert requests[-1]["model"] == expected, requests[-1]["model"]
        host.close(resume_id=sid)

    # Naming a profile at startup applies it to the picked conversation.
    for run_model, expected in [("run-pick", "run-pick"), ("", "reader-model")]:
        host = Terminal(flags=("--profile", "reader", "-r"), model=run_model,
                        first_output=b"Resume [", extra_env=model_env)
        host.send(b"")
        host.expect_resumed(sid)
        host.expect(b"gx> ")
        exchange(host, "Read with the startup profile.")
        assert requests[-1]["model"] == expected, requests[-1]["model"]
        host.close(resume_id=sid)
        host = Terminal(flags=("--resume", sid), model="", extra_env=model_env)
        exchange(host, "Check the durable model after picking.")
        durable = "original-default" if run_model else "reader-model"
        assert requests[-1]["model"] == durable, requests[-1]["model"]
        host.close(resume_id=sid)
protocol = "chat"

t = Terminal()
exchange(t, "First turn on chat.")
os.write(t.fd, b"/login co\t")
t.expect(b"gx> /login codex")
assert b"Connecting to codex" not in t.output
os.write(t.fd, b"\x15")
t.send(b"/login")
t.expect(b"  1  vercel")
t.expect(b"  3  grok")
t.expect(b"Provider [4/4]> ")
os.write(t.fd, b"\x03")
t.expect(b"gx> ")
t.send(b"/provider")
t.expect(b"  1  vercel")
t.expect(b"  3  grok")
t.expect(b"Provider [4/4]> ")
t.send(b"codex")
t.expect(b"Provider: codex")
t.expect(b"gx> ")
exchange(t, "Second turn on Codex.")
assert "First turn on chat." in json.dumps(requests[-1]["input"])
chat_catalog.clear()
t.send(b"/provider chat")
t.expect(b"target model catalog is empty")
t.expect(b"gx> ")
assert configure("get", "provider")["entries"][0]["value"] == "codex"
exchange(t, "Still on Codex.")
assert "input" in requests[-1]
chat_catalog.append({"id": "local-chat"})
os.write(t.fd, b"/provider ch\t")
t.expect(b"gx> /provider chat")
t.send(b"")
t.expect(b"Provider: chat")
t.expect(b"gx> ")
exchange(t, "Back on chat.")
assert requests[-1]["model"] == "local-chat"
turns = [m["content"].partition("\n\n<fx-context-update>") for m in requests[-1]["messages"] if m["role"] == "user"]
assert [text for text, _, _ in turns] == ["First turn on chat.", "Second turn on Codex.", "Still on Codex.", "Back on chat."]
assert not turns[0][1] and "provider: codex" in turns[1][2] and not turns[2][1] and "provider: chat" in turns[3][2]
assert configure("get", "provider")["entries"][0]["value"] == "chat"
t.close(terminate=True)

# Gateway speed choices affect foreground calls and survive a saved session.
ultrafast_requests.clear()
ultra_home = tmp / "ultrafast-state"
ultra_home.mkdir()
ultra_file = ultra_home / "settings.json"
ultra_file.write_text(json.dumps({"session_titles":False,"ultrafast_mode":False}))
ultra_env = {"GX_PROVIDER":"gateway", "GX_HOME":str(ultra_home), "VERCEL_OIDC_TOKEN":"",
             "AI_GATEWAY_API_KEY":"ultra-fixture", "GX_GATEWAY_BASE_URL":f"http://127.0.0.1:{server.server_port if server else 80}"}
normal_options = {"gateway":{"caching":"auto"}}
ultra_options = {"gateway":{"only":["openai"],"caching":"auto"},"openai":{"serviceTier":"ultrafast"}}
# A delayed catalog must not apply either paid setting after asking for a retry.
def check_speed_availability():
    state = tmp / "speed-loading"
    state.mkdir()
    settings = state / "settings.json"
    settings.write_text(json.dumps({"session_titles":False,"ultrafast_mode":False,"fast_mode":False}))
    env = dict(ultra_env, GX_HOME=str(state))
    t = Terminal(model="openai/fixture",extra_env=env)
    speed_catalog_release.clear()
    try:
        t.send(b"/fast on")
        t.expect(b"Fast mode availability for this model is still loading")
        t.expect(b"gx> ")
        t.send(b"/ultrafast on")
        t.expect(b"Ultrafast availability for this model is still loading")
        t.expect(b"gx> ")
        speed_catalog_release.set()
        t.send(b"/ultrafast status")
        t.expect(b"requested: off")
        t.expect(b"gx> ")
        assert not ultrafast_requests
        t.send(b"Check speed.")
        t.expect(b"Fixture speed reply.")
        t.expect(b"gx> ")
        assert ultrafast_requests.pop()["providerOptions"] == normal_options
        assert not json.loads(settings.read_text())["ultrafast_mode"]
    finally:
        speed_catalog_release.set()
        t.close()
    for token in ("ultra-fixture", "speed-error-fixture"):
        t = Terminal(model="openai/unlisted",extra_env=dict(env,AI_GATEWAY_API_KEY=token))
        try:
            deadline = time.monotonic() + 15
            while True:
                t.send(b"/fast on")
                t.wait_for(lambda: b"still loading" in t.buf or b"gx cannot confirm" in t.buf, "speed decision")
                if b"gx cannot confirm" in t.buf:
                    t.expect(b"gx cannot confirm that this model has a fast mode")
                    break
                t.expect(b"still loading")
                t.expect(b"gx> ")
                assert time.monotonic() < deadline, "speed catalog never settled"
            t.send(b"/ultrafast on")
            t.expect(b"gx cannot confirm that this model has an Ultrafast mode")
            t.send(b"/ultrafast status")
            t.expect(b"requested: off")
            assert not ultrafast_requests
        finally:
            t.close()
check_speed_availability()
# Ported from fx/tests/e2e/ultrafast-fake-gateway.test.ts. Each request
# launches a new process, so the session journal is the only shared state
# besides the profile and the fixture's record of actual Gateway requests.
def check_saved_speed():
    for name, flags, override in (("cli", ("--ultrafast",), None),
                                  ("env", (), "1"), ("profile", (), None)):
        state = tmp / ("saved-speed-" + name)
        state.mkdir()
        settings = state / "settings.json"
        config = {"session_titles":False, "models":{"gateway":"openai/fixture"},
                  "ultrafast_mode":name == "profile"}
        settings.write_text(json.dumps(config))

        def ask(want, args=(), env_override=None):
            env = dict(ultra_env, GX_HOME=str(state), GX_MODEL=None, GX_ULTRAFAST=env_override)
            t = Terminal(extra_env=env, flags=("ask","--auto","--json",*args,"Check saved speed."),
                         first_output=b"Fixture speed reply.")
            t.close(finished=True)
            result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
            assert len(ultrafast_requests) == 1
            assert ultrafast_requests.pop()["providerOptions"] == want
            assert speed_models[-1] == "openai/fixture"
            saved = json.loads(settings.read_text())
            assert saved["ultrafast_mode"] == config["ultrafast_mode"] and saved["models"] == config["models"]
            return result["session_id"]

        sid = ask(ultra_options, flags, override)
        assert sid
        config["ultrafast_mode"] = False
        settings.write_text(json.dumps(config))
        resume = ("--resume", sid)
        assert ask(ultra_options if name == "profile" else normal_options, resume) == sid
        if name == "profile":
            assert ask(normal_options, (*resume,"--no-ultrafast")) == sid

check_saved_speed()

# A saved request remains visible on a model without a compatible route.
def check_saved_ultrafast_status():
    state = tmp / "saved-speed-unsupported"
    state.mkdir()
    settings = state / "settings.json"
    settings.write_text(json.dumps({"session_titles":False, "provider":"gateway",
                                    "models":{"gateway":"partner/unavailable"},
                                    "ultrafast_mode":True}))
    env = dict(ultra_env, GX_HOME=str(state), GX_MODEL=None, GX_PROVIDER=None, GX_ULTRAFAST=None)
    t = Terminal(extra_env=env)
    try:
        t.send(b"/ultrafast status")
        t.expect(b"requested: on")
        t.send(b"/ultrafast on")
        t.expect(b"requested on")
        assert b"does not come with" not in t.output
        t.send(b"/ultrafast off")
        t.expect(b"requested off")
        t.send(b"/ultrafast")
        t.expect(b"This model does not come with an Ultrafast mode.")
        assert not ultrafast_requests
        assert not json.loads(settings.read_text())["ultrafast_mode"]
    finally:
        t.close()
check_saved_ultrafast_status()

def check_interactive_speed_overrides():
    for flag, baseline, want in (("--ultrafast",False,ultra_options), ("--no-ultrafast",True,normal_options)):
        state = tmp / ("interactive-speed" + flag)
        state.mkdir()
        settings = state / "settings.json"
        settings.write_text(json.dumps({"session_titles":False, "ultrafast_mode":baseline}))
        env = dict(ultra_env, GX_HOME=str(state), GX_ULTRAFAST=str(int(baseline)),
                   GX_THEME="dark", TERM="xterm-256color", COLORTERM="truecolor", NO_COLOR="")
        t = Terminal(model="openai/fixture", flags=(flag,), extra_env=env)
        try:
            t.send(b"/ultrafast status")
            t.expect(b"requested: off" if baseline else b"requested: on")
            t.expect(b"gx> ")
            assert not ultrafast_requests
            t.send(b"Check launch speed.")
            t.expect(b"Fixture speed reply.")
            t.expect(b"gx> ")
            assert ("\x1b[38;2;255;204;0m⚡︎".encode() in t.output) == (not baseline)
            assert ultrafast_requests.pop()["providerOptions"] == want
            assert json.loads(settings.read_text())["ultrafast_mode"] == baseline
        finally:
            t.close()
check_interactive_speed_overrides()

def check_ultrafast_slash():
    for source in ("saved", "environment", "partner"):
        state = tmp / ("slash-speed-" + source)
        state.mkdir()
        settings = state / "settings.json"
        initial = {"session_titles":False}
        if source != "environment":
            initial["models"] = {"gateway":"partner/fixture" if source == "partner" else "openai/fixture"}
        settings.write_text(json.dumps(initial))
        env = dict(ultra_env, GX_HOME=str(state), GX_MODEL="openai/fixture" if source == "environment" else None)
        if source == "partner":
            env["AI_GATEWAY_API_KEY"] = "partner-fixture"
        t = Terminal(extra_env=env)
        try:
            if source == "partner":
                before = settings.read_bytes()
                for command in (b"/ultrafast on", b"/ultrafast status"):
                    t.send(command)
                    t.expect(b"This model does not come with an Ultrafast mode.")
                    t.expect(b"gx> ")
                assert settings.read_bytes() == before
                assert b"requested on" not in t.output and b"requested: on" not in t.output
            else:
                t.send(b"/ultrafast")
                t.expect(b"requested: off")
                for value in ("on", "off"):
                    t.send(f"/ultrafast {value}".encode())
                    t.expect(f"requested {value}".encode())
                    t.send(b"/ultrafast status")
                    t.expect(f"requested: {value}".encode())
                    saved = json.loads(settings.read_text())
                    if source == "saved":
                        assert saved["ultrafast_mode"] == (value == "on")
                    else:
                        assert "ultrafast_mode" not in saved and "models" not in saved
                t.send(b"/fast on")
                t.expect(b"Fast mode: on")
                saved = json.loads(settings.read_text())
                if source == "saved":
                    assert saved["fast_mode"] is True, saved
                else:
                    assert "fast_mode" not in saved and "models" not in saved
            assert not ultrafast_requests
        finally:
            t.close()
check_ultrafast_slash()

def check_named_child_speed():
    global speed_round
    state = tmp / "named-speed"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"session_titles":False,"ultrafast_mode":True}))
    env = dict(ultra_env, GX_HOME=str(state))
    sid = None
    children = set()
    for speed_round in (1,2,3):
        args = ("--resume",sid) if sid else ()
        if speed_round == 3:
            args += ("--no-ultrafast",)
        t = Terminal(model="openai/fixture", extra_env=env, second_http=True,
                     flags=("ask","--full-access","--json",*args,f"Ask the named reviewer for round {speed_round}."),
                     first_output=b"ULTRA_PARENT")
        t.close(finished=True)
        result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
        assert "ULTRA_REPORT" in result["output"], result
        assert not sid or result["session_id"] == sid
        sid = result["session_id"]
        journal = next((state / "sessions").glob(f"*/{sid}.json"))
        children.add(json.loads(journal.read_text())["Children"]["reviewer"])
        assert len(children) == 1
        assert len(speed_children) == speed_round
        history = json.dumps(speed_children[-1]["prompt"])
        assert "ULTRA_REVIEWER_RULES" in history and "speed review round 1" in history
        for previous in range(1,speed_round):
            assert f"ULTRA_CHILD_{previous}" in history
        options = [r["providerOptions"] for r in ultrafast_requests]
        assert options == [normal_options if speed_round == 3 else ultra_options]*4, options
        ultrafast_requests.clear()
    assert json.loads((state / "settings.json").read_text())["ultrafast_mode"] is True
    speed_round = 0
check_named_child_speed()
# The hook decides a speed change before it reaches the profile or the provider.
ultra_env["AI_AGENT"] = ""
ultra_settings = json.loads(ultra_file.read_text())
ultra_settings["experimental"] = {"hooks": True}
ultra_file.write_text(json.dumps(ultra_settings))
(ultra_home / "hooks.json").write_text((mode_home / "hooks.json").read_text())
(ultra_home / "release").touch()
(ultra_home / "deny").touch()
subprocess.run([binary, "hook", "trust"], cwd=repo, env=dict(os.environ, **ultra_env),
               capture_output=True, check=True)
t = Terminal(model="openai/fixture",extra_env=ultra_env)
t.send(b"/ultrafast")
t.expect(b"requested: off")
t.expect(b"gx> ")
t.send(b"/settings")
t.expect(b"Settings   [All]")
os.write(t.fd,b"ultra\x1b[C")
t.expect(b"A hook refused this setting change: locked")
assert not json.loads(ultra_file.read_text())["ultrafast_mode"]
(ultra_home / "deny").unlink()
os.write(t.fd,b"\x1b[C")
t.expect(b"> Ultrafast mode          on")
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
assert json.loads(ultra_file.read_text())["ultrafast_mode"] and not ultrafast_requests
def speed_turn(t,want):
    t.send(b"Check speed.")
    t.expect(b"Fixture speed reply.")
    t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
    assert ultrafast_requests[-1].get("providerOptions") == want
speed_turn(t,ultra_options)
t.close()
ultra_file.write_text(json.dumps(ultra_settings))
t = Terminal(True,model="openai/fixture",extra_env=ultra_env)
speed_turn(t,ultra_options)
(ultra_home / "deny").touch()
t.send(b"/fast on")
t.expect(b"A hook refused this setting change: locked")
speed_turn(t,ultra_options)
(ultra_home / "deny").unlink()
t.send(b"/fast on")
t.expect(b"Fast mode: on")
t.expect(b"gx> ")
speed_turn(t,{"gateway":{"speed":"fast","caching":"auto"}})
t.send(b"/ultrafast on")
t.expect(b"requested on")
t.expect(b"gx> ")
speed_turn(t,ultra_options)
t.send(b"/ultrafast off")
t.expect(b"requested off")
t.expect(b"gx> ")
speed_turn(t,normal_options)
t.send(b"/ultrafast off")
t.expect(b"requested off")
speed_events = [json.loads(line) for line in (ultra_home / "events").read_text().splitlines()]
assert [(e["source"], e["key"], e["old_value"], e["new_value"]) for e in speed_events] == [
    ("settings", "ultrafast_mode", "off", "on"),
    ("settings", "ultrafast_mode", "off", "on"),
    ("settings", "fast_mode", "off", "on"),
    ("settings", "fast_mode", "off", "on"),
    ("settings", "ultrafast_mode", "off", "on"),
    ("settings", "ultrafast_mode", "on", "off"),
], speed_events
t.send(b"/model openai/fixture default ultrafast")
t.expect(b"Model: openai/fixture")
t.expect(b"gx> ")
before = len(ultrafast_requests)
t.send(b"Check downgrade.")
t.expect(b"Ultrafast was requested, but Gateway did not confirm it was served; this response may have used a standard or lower tier.")
t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
t.send(b"/ultrafast status")
t.expect(b"requested: on")
assert len(ultrafast_requests) == before + 1
assert ultrafast_requests[-1]["providerOptions"] == ultra_options
t.send(b"/model openai/plain")
t.expect(b"Model: openai/plain")
t.expect(b"gx> ")
speed_turn(t,normal_options)
t.close()
assert not json.loads(ultra_file.read_text())["ultrafast_mode"]
for override,flags,want in [("yes",[],ultra_options),("1",["--ultrafast","--no-ultrafast"],normal_options),("off",["--ultrafast"],ultra_options)]:
    t = Terminal(model="openai/fixture",extra_env=dict(ultra_env,GX_ULTRAFAST=override),
                 flags=("ask","--no-save","--json",*flags,"Check launch speed."),first_output=b"Fixture speed reply.")
    t.close(finished=True)
    assert ultrafast_requests[-1].get("providerOptions") == want
ultra_file.write_text(json.dumps({"session_titles":False,"workspaces":{str(repo):{"ultrafast_mode":True}}}))
t = Terminal(model="openai/fixture",extra_env=ultra_env,flags=("ask","--json","--no-save","Workspace speed."),
             first_output=b"Fixture speed reply.")
t.close(finished=True)
assert ultrafast_requests[-1]["providerOptions"]==ultra_options
before = len(ultrafast_requests)
t = Terminal(model="openai/plain",extra_env=ultra_env,flags=("ask","--ultrafast","--json","Unsupported."),
             first_output=b"UltrafastUnavailable")
assert len(ultrafast_requests)==before
assert os.waitstatus_to_exitcode(os.waitpid(t.pid,0)[1])==1
os.close(t.fd)

# A live chat session switches to the native Gateway protocol and completes a tool turn.
(repo / "gateway-fixture.txt").write_text("native file contents")
gateway_env = {"GX_HOME": str(tmp / "gateway-turn-state"), "AI_GATEWAY_API_KEY": "native-fixture",
               "VERCEL_OIDC_TOKEN": "", "GX_GATEWAY_BASE_URL": f"http://127.0.0.1:{server.server_port if server else 80}"}
def check_title_trace():
    start=len(other_requests)
    state=tmp/"title-trace-profile"
    state.mkdir()
    (state/"settings.json").write_text(json.dumps({"session_titles":True}))
    env=dict(gateway_env,GX_HOME=str(state),TMPDIR=str(state),GX_PROVIDER="gateway",AI_GATEWAY_API_KEY="other-fixture")
    t=Terminal(model="native-model",flags=("--ask",),extra_env=env,second_http=True)
    def snapshot():
        before=set(state.glob("gx-trace-*.jsonl"))
        t.send(b"/trace")
        t.expect(b"Review and redact it before sharing.")
        report,=set(state.glob("gx-trace-*.jsonl"))-before
        return [json.loads(line) for line in report.read_text().splitlines()]
    rows=snapshot()
    idle,=[r for r in rows if r["type"]=="session_title"]
    assert idle["setting"] and idle["generation"]=={"status":"none"} and "title" not in idle
    other_replies.extend([
        [{"type":"tool-call","toolCallId":"fixture-read","toolName":"read_file","input":{"path":"gateway-fixture.txt"}},
         {"type":"finish","finishReason":{"unified":"tool-calls"}}],
        [{"type":"text-delta","delta":"Finished title fixture."},{"type":"finish","finishReason":{"unified":"stop"}}]])
    t.send(b"Read the fixture for the title trace.")
    t.expect(b"Allow? [y/N]")
    assert title_trace_refused.wait(5)
    t.send(b"n")
    t.expect(b"Finished title fixture.")
    t.send(b"/rename Debug titles PASSWORD=private-title-fixture")
    t.expect(b"gx> ")
    rows=snapshot()
    record,=[r for r in rows if r["type"]=="session_title"]
    failure,=[r for r in rows if r["type"]=="problem" and r["kind"]=="session_title"]
    assert record["title"]=="Debug titles PASSWORD=[redacted]",record
    generation=record["generation"]
    assert generation["session"] and generation["model"] and generation["elapsed_ms"]>=0
    assert (generation["status"],generation["reason"],generation["detail"])==("failed","provider_failure","forbidden"),generation
    assert failure["reason"]==generation["reason"] and failure["detail"]=="forbidden"
    t.close()
    t=Terminal(model="native-model",extra_env=env,second_http=True)
    other_replies.append([{"type":"text-delta","delta":"Finished before title."},{"type":"finish","finishReason":{"unified":"stop"}}])
    try:
        t.send(b"Hold the generated title until the reply finishes.")
        t.expect(b"Finished before title.")
        assert late_title_started.wait(5)
        running,=[r for r in snapshot() if r["type"]=="session_title"]
        assert running["generation"]["status"]=="running"
        late_title_release.set()
        t.expect(b"gx / Late interactive title\x1b\\")
        saved,=state.glob("sessions/*/"+running["generation"]["session"]+".json")
        t.wait_for(lambda: json.loads(saved.read_text()).get("Title")=="Late interactive title","late title installation")
        installed,=[r for r in snapshot() if r["type"]=="session_title"]
        assert installed["generation"]["status"]=="installed" and installed["title"]=="Late interactive title"
    finally:
        late_title_release.set()
        t.close()
    del other_requests[start:], other_choices[start:]

check_title_trace()
def check_interrupted_tool_display():
    state = tmp / "interrupted-tool-display"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"session_titles":False}))
    env = dict(gateway_env, GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture", GX_HOME=str(state))
    start = len(other_requests)
    def reply(text):
        return [{"type":"text-delta","delta":text},{"type":"finish","finishReason":{"unified":"stop"}}]
    def read(cid, prefix):
        return [{"type":"tool-input-start","id":cid,"toolName":"read_file"},
                {"type":"tool-input-delta","id":cid,"delta":prefix}]
    target = "gateway-fixture.txt"
    other_replies.extend([
        read("interrupted", '{"path":"notes'),
        reply("After network recovery."),
        read("regenerated", json.dumps({"path":target})),
        [{"type":"tool-call","toolCallId":"regenerated","toolName":"read_file","input":{"path":target}},
         {"type":"finish","finishReason":{"unified":"tool-calls"}}],
        reply("After regenerated read."),
        read("cut", '{"path":"cut.txt","extra":') + [{"type":"finish","finishReason":{"unified":"length"}}],
        reply("After cut."),
        reply("Later prompt works.")])
    t = Terminal(model="native-model", extra_env=env, flags=("--full-access",))
    try:
        t.send(b"Read notes after a connection failure.")
        t.expect(b"After network recovery.")
        t.expect(b"gx> ")
        notice = b"Connection interrupted before"
        assert notice in t.output, t.output[-1400:]
        t.send(b"Read the fixture again.")
        t.expect(b"After regenerated read.")
        t.expect(b"gx> ")
        t.send(b"Read cut.txt.")
        t.expect(b"Cut off at the output limit before cut.txt ran")
        t.expect(b"After cut.")
        t.expect(b"gx> ")
        t.send(b"Confirm another prompt works.")
        t.expect(b"Later prompt works.")
        t.expect(b"gx> ")
        assert t.output.count(notice)==1 and b"UnknownToolLifecycleIdentity" not in t.output
        assert len(other_requests)==start+8 and not other_replies
        assert "native file contents" in json.dumps(other_requests[start+4][-1])
    finally:
        t.close()
    del other_requests[start:], other_choices[start:]
check_interrupted_tool_display()

def check_gateway_termination():
    state = tmp / "termination-profile"
    env = dict(gateway_env, GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="termination-fixture",
               GX_TRACE="1", GX_TRACE_SCOPES="stream,gateway", GX_HOME=str(state))
    t = Terminal(model="native-model", extra_env=env, flags=("ask","--json","--no-save","--full-access","Check stream recovery."),
                 first_output=b"next try in 1s")
    t.expect(b"next try in 2s")
    t.expect(b"next try in 4s")
    t.expect(b"Replacement answer.")
    t.close(finished=True)
    assert len(termination_requests) == 4
    assert termination_requests[0] == termination_requests[1] == termination_requests[2]
    assert termination_requests[3][:-1] == termination_requests[0]
    assert "gx did not execute that call" in json.dumps(termination_requests[3][-1])
    assert not (repo / "discarded-finish.txt").exists()
    lines = (state / "logs" / "trace.log").read_text().splitlines()
    events = [line for line in lines if "[gateway] event=sse_termination" in line]
    assert len(events) == 4 and all("turn_id=" in line and "step_id=" in line for line in events)
    assert [line.split("termination cause=")[1] for line in lines if "termination cause=" in line] == [
        "eof_without_finish finish_reason=(none)", "done_without_finish finish_reason=(none)",
        "invalid_finish finish_reason=(none)", "valid_finish finish_reason=stop",
    ]

check_gateway_termination()
def check_gateway_other():
    state = tmp / "other-profile"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    trace = tmp / "other.trace"
    env = dict(gateway_env, GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               GX_HOME=str(state), GX_TRACE_LOG=str(trace), GX_TRACE_SCOPES="agent")
    checkout = tmp / "other-checkout"
    subprocess.run(["git","init","-q","-b","main",str(checkout)],check=True)
    (checkout/"gateway-fixture.txt").write_text("fixture contents")
    nudge = "Your last reply had no text and no tool call."
    def finish(reason="other", raw="UNEXPECTED_TOOL_CALL"):
        return {"type":"finish","finishReason":{"unified":reason,"raw":raw}}
    def text(value):
        return {"type":"text-delta","id":"text","delta":value}
    def ask(prompt, expected, *, flags=(), limit=0, failed=False):
        t = Terminal(model="native-model", workdir=checkout, extra_env=dict(env, GX_MAX_AGENT_STEPS=str(limit)),
                     flags=("ask","--json","--full-access",*flags,prompt), first_output=expected.encode())
        if failed:
            assert os.waitstatus_to_exitcode(os.waitpid(t.pid,0)[1]) == 1
            os.close(t.fd)
        else:
            t.close(finished=True)
        assert b"Done." not in t.output
        assert not other_replies
        return t.output

    read = {"type":"tool-call","toolCallId":"separate-stalls","toolName":"read_file","input":{"path":"gateway-fixture.txt"}}
    def change_branch():
        subprocess.run(["git","symbolic-ref","HEAD","refs/heads/changed"],cwd=checkout,check=True)
        return [text("  "), finish()]
    other_replies.extend([change_branch, [read,finish("tool-calls")],
                          [{"type":"reasoning-start","id":"r"},{"type":"reasoning-delta","id":"r","delta":"thinking"},{"type":"reasoning-end","id":"r"},finish()],
                          [text("Finished both stalls."),finish()]])
    output = ask("Finish the fixture.", "Finished both stalls.")
    result = json.loads(next(line for line in output.splitlines() if line.startswith(b'{"')))
    assert result["final_output"] == "Finished both stalls."
    assert len(other_requests) == 4 and nudge in json.dumps(other_requests[1][-1]) and nudge in json.dumps(other_requests[3][-1])
    recovery_request = json.dumps(other_requests[1])
    assert recovery_request.index("git_branch: changed") < recovery_request.index(nudge)
    assert other_requests[2][-1]["role"] == "tool"
    successful_prompt = other_requests[-1]
    other_replies.append([text("Resumed."),finish()])
    ask("Continue the fixture.", "Resumed.", flags=("--resume",result["session_id"]))
    assert other_requests[-1][:len(successful_prompt)] == successful_prompt

    other_replies.extend([[finish(raw=22)], [finish(raw="BAD\x07REASON"+"X"*80)]])
    output = ask("Two consecutive stalls.", "Continue with a follow-up prompt if needed.", failed=True)
    assert output.count(b"Asking it to continue.") == 1
    assert b"finish reason: other" in output and b"BAD?REASON"+b"X"*38 in output and b"X"*39 not in output
    other_replies.append([finish()])
    output = ask("One step only.", "Continue with a follow-up prompt if needed.", limit=1, failed=True)
    assert b"Asking it to continue." not in output
    assert trace.read_text().count("event=empty_reply_nudge ") == 3
    assert trace.read_text().count("event=empty_reply_failed ") == 2

    other_replies.extend([[read,finish()]])
    ask("Reject a call with an other finish.", "RequestFailed", failed=True)
    assert other_requests[-1][-1]["role"] == "user"

    before = set(state.glob("sessions/*/*.json"))
    sent, release = threading.Event(), threading.Event()
    def hold():
        sent.set()
        release.wait(15)
    other_replies.extend([[finish()], hold])
    t = Terminal(model="native-model", workdir=checkout, extra_env=env,
                 flags=("ask","--json","--full-access","Interrupt the stalled request."),first_output=b"Asking it to continue.")
    try:
        assert sent.wait(10)
        interrupted = other_requests[-1]
        assert json.dumps(interrupted).count(nudge) == 1
        t.close(kill=True)
    finally:
        release.set()
    snapshot, = set(state.glob("sessions/*/*.json")) - before
    other_replies.append([text("Recovered after interruption."),finish()])
    ask("Continue after interruption.", "Recovered after interruption.", flags=("--resume",snapshot.stem))
    assert other_requests[-1][:len(interrupted)] == interrupted

check_gateway_other()
def check_streamed_rejection():
    state = tmp / "streamed-rejection-profile"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture")
    rejection = {"type":"error", "error":{"type":"error","message":"wrapper prose","error":{
        "type":"invalid_request_error", "message":"messages.1.content: field required (other-fixture)"}}}
    sentinel = repo / "stream-rejected.txt"
    tool = {"type":"tool-call","toolCallId":"discard-on-rejection","toolName":"write_file",
            "input":{"path":str(sentinel),"content":"discarded"}}
    why = b"invalid_request_error: messages.1.content: field required ([redacted])"
    for final in ([], [{"type":"finish","finishReason":{"unified":"error"}}]):
        start = len(other_requests)
        other_replies.append([tool, {"type":"error","code":"server_error","message":"older failure"}, rejection, *final])
        t = Terminal(model="native-model",extra_env=env,flags=("ask","--json","--full-access","--no-save","Reject this request."),
                     first_output=why)
        assert os.waitstatus_to_exitcode(os.waitpid(t.pid,0)[1]) == 1
        os.close(t.fd)
        assert len(other_requests) == start + 1 and not sentinel.exists()
        assert b"other-fixture" not in t.output and b"older failure" not in t.output and b"next try in" not in t.output
        result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
        assert result["exit_code"] == 1 and not result["tool_calls"]
    start = len(other_requests)
    other_replies.extend([(503,{}), (400,{"error":{"message":"bad request body (other-fixture)"}})])
    t = Terminal(model="native-model",extra_env=env,flags=("ask","--json","--full-access","--no-save","Retry and reject."),
                 first_output=b"bad request body ([redacted])")
    assert os.waitstatus_to_exitcode(os.waitpid(t.pid,0)[1]) == 1
    os.close(t.fd)
    result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
    assert result["recovery"] == {"state":"failed","attempt":2,"cause":"server"} and len(other_requests) == start+2
    assert b"other-fixture" not in t.output
    other_replies.append([tool, rejection])
    t = Terminal(model="native-model",extra_env=env)
    t.send(b"Reject my interactive request.")
    t.expect(why)
    t.expect(b"The provider rejected this request")
    assert not sentinel.exists()
    snapshot, = state.glob("sessions/*/*.json")
    assert why in snapshot.read_bytes() and b"other-fixture" not in snapshot.read_bytes()
    previous = other_requests[-1]
    other_replies.append([{"type":"text-delta","delta":"Request accepted."},{"type":"finish","finishReason":{"unified":"stop"}}])
    os.write(t.fd,b"\r")
    t.expect(b"Request accepted.")
    t.expect(b"gx> ")
    assert other_requests[-1] == previous and not sentinel.exists()
    t.close()

check_streamed_rejection()
# fx tui-usage B1828. A failed root prompt gives the borrowed composer back.
def check_failed_usage_prompt():
    for mode in ("empty", "filtered", "browsed", "occupied", "help"):
        state = tmp / ("failed-usage-" + mode)
        state.mkdir()
        (state / "settings.json").write_text(json.dumps({"session_titles":False,"shortcuts":{"f10":"/usage","f8":"/help"}}))
        env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
                   GX_TRACE_LOG=str(state / "trace.log"), GX_TRACE_SCOPES="worker")
        held, release = threading.Event(), threading.Event()
        def reject():
            held.set()
            assert release.wait(15)
            return [{"type":"error","error":{"code":"invalid_request_error","message":"bad input"}},
                    {"type":"finish","finishReason":{"unified":"error","raw":"provider_error"}}]
        other_replies.append(reject)
        before = len(other_requests)
        t = Terminal(model="native-model",extra_env=env,second_http=True)
        try:
            t.send(b"restore my failed prompt")
            t.wait_for(held.is_set,"wait for prompt before opening usage")
            if mode in ("empty","filtered"):
                t.send(b"/usage")
            else:
                os.write(t.fd,b"keep my draft")
                t.expect(b"gx> keep my draft")
                if mode == "browsed":
                    os.write(t.fd,b"\x01\x1b[A")
                    t.expect(b"gx> restore my failed prompt")
                    os.write(t.fd,b"\x15")
                os.write(t.fd,b"\x1b[19~" if mode == "help" else b"\x1b[21~")
            t.expect(b"tab category" if mode == "help" else b"tab period")
            if mode == "filtered":
                os.write(t.fd,b"sol")
                t.expect("┃ sol".encode())
            release.set()
            t.expect(b"invalid_request_error: bad input")
            t.expect(b"gx> ")
            if mode == "browsed":
                os.write(t.fd,b"\x1b[B")
            os.write(t.fd,b"Z")
            t.expect(b"gx> restore my failed promptZ" if mode in ("empty","filtered") else b"gx> keep my draftZ")
            assert len(other_requests) == before + 1
            if mode in ("occupied","browsed","help"):
                trace = (state / "trace.log").read_text()
                assert "restore_failed_prompt_skipped reason=composer_occupied" in trace
                assert "keep my draft" not in trace
        finally:
            release.set()
            t.close(terminate=True)

check_failed_usage_prompt()

# fx tui-gateway-stream-lifecycle. The second stream exceeds the JSON depth limit.
def check_terminal_retry_draft():
    for occupied in (False,True):
        state = tmp / ("failed-retry-" + str(occupied))
        state.mkdir()
        (state / "settings.json").write_text('{"session_titles":false}')
        env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture")
        nested = []
        for _ in range(300):
            nested = [nested]
        before = len(other_requests)
        other_replies.extend([[],[nested]])
        t = Terminal(model="native-model",extra_env=env)
        try:
            t.send(b"Recover the stalled response.")
            if occupied:
                os.write(t.fd,b"another draft")
            t.expect(b"stopped after 2 attempts")
            t.expect(b"gx> another draft" if occupied else b"gx> Recover the stalled response.")
            assert len(other_requests)==before+2
            assert b"unreadable reply" in t.output and b"InvalidGatewaySseEvent" not in t.output
        finally:
            t.close(terminate=True)

check_terminal_retry_draft()

# fx tui-gateway-stream-lifecycle. A resize replays gx's retained transcript.
def check_restarted_answer():
    for name, partial, keep in (
        ("midline","Obsolete **bold",False),
        ("short","Obsolete short answer.",False),
        ("medium","\n\n".join("Obsolete line %d." % i for i in range(6)),False),
        ("tall","\n\n".join("Obsolete line %d." % i for i in range(80)),True),
        ("code","Obsolete introduction.\n\n```js\nconst kept = 1;\n```\n\nMore words",True),
    ):
        state = tmp / ("restart-" + name)
        state.mkdir()
        (state / "settings.json").write_text('{"session_titles":false}')
        env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
                   TERM_PROGRAM="fixture", NO_COLOR="1")
        before = len(other_requests)
        retries = 9 if name == "short" else 0
        first = [{"type":"text-delta","delta":partial}]
        if name == "midline":
            first.append({"type":"finish","finishReason":{"unified":"error","raw":"provider_error"}})
        other_replies.extend([first,
            *[(503,{},{"Retry-After":"1"})]*retries,
            [{"type":"text-delta","delta":"Replacement once."},{"type":"finish","finishReason":{"unified":"stop"}}]])
        t = Terminal(model="native-model",extra_env=env)
        try:
            t.send(b"Recover this answer.")
            t.expect(b"Obsolete")
            t.expect(b"next try in")
            os.write(t.fd,b"keep this draft")
            t.expect(b"Replacement once.")
            t.expect(b"gx> keep this draft")
            assert len(other_requests)==before+2+retries
            marker = "↻ Restarted the answer".encode()
            assert t.output.count(marker)==int(keep), t.output[-1500:]
            # Check the actual screen before resize can mask a failed erase.
            tape = state / "restart.fxtape"
            grid = state / "screen.txt"
            tape.write_bytes(struct.pack("<5sHHqB",b"FXTP\x01",100,32,1,2)+b"gx"+
                             struct.pack("<iBI",0,1,len(t.output))+t.output)
            subprocess.check_output([binary,"replay",tape,"--golden",grid])
            screen = grid.read_text()
            assert screen.count("Replacement once.") == 1 and "gx> keep this draft" in screen, screen
            assert ("Obsolete" in screen) == keep, screen
            if name == "midline":
                assert "**" not in screen and "bold" not in screen, screen
            fcntl.ioctl(t.fd,termios.TIOCSWINSZ,struct.pack("HHHH",34,96,0,0))
            t.expect(b"\x1b[2J\x1b[3J\x1b[H")
            transcript = t.expect(b"gx> keep this draft")
            assert transcript.count(b"Replacement once.")==1
            assert (b"Obsolete" in transcript)==keep, transcript
            if name == "midline":
                assert b"**" not in transcript and b"bold" not in transcript, transcript
            if keep:
                assert transcript.index(b"Obsolete") < transcript.index(marker) < transcript.index(b"Replacement once.")
        finally:
            t.close(terminate=True)

check_restarted_answer()

def check_midline_interrupt():
    state = tmp / "midline-interrupt"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", TERM="xterm-256color", NO_COLOR=None)
    release_midline.clear()
    other_replies.extend([release_midline,
                          [{"type":"text-delta","delta":"After cancel answer."},{"type":"finish","finishReason":{"unified":"stop"}}]])
    t = Terminal(model="native-model",extra_env=env,second_http=True)
    try:
        t.send(b"Cancel mid line.")
        t.expect(b"bold")
        assert b"\x1b[1mbold" in t.output and b"**" not in t.output, t.output[-1000:]
        os.write(t.fd,b"\x1b")
        t.expect(b"esc again to interrupt")
        os.write(t.fd,b"\x1b")
        t.expect(b"Interrupted.")
        release_midline.set()
        t.expect(b"gx> ")
        t.send(b"Next prompt.")
        t.expect(b"After cancel answer.")
        t.expect(b"gx> ")
    finally:
        release_midline.set()
        t.close(terminate=True)
    resumed = Terminal(model="native-model",resume=True,extra_env=env)
    resumed.close(terminate=True)
    for output in (t.output,resumed.output):
        clean = re.sub(rb"\x1b\[[0-9;]*m",b"",output)
        assert clean.count(b"Streaming bold")==1 and b"**" not in clean, clean[-2000:]
        assert clean.index(b"Streaming bold") < clean.index(b"Next prompt.") < clean.index(b"After cancel answer.")

check_midline_interrupt()

def check_unstarted_tool_recovery():
    state = tmp / "unstarted-tool"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", NO_COLOR="1")
    before = len(other_requests)
    other_replies.extend([
        [{"type":"tool-input-start","id":"read_1","toolName":"read_file"},
         {"type":"finish","finishReason":{"unified":"error","raw":"provider_error"}}],
        [{"type":"text-delta","delta":"Recovered after tool start."},{"type":"finish","finishReason":{"unified":"stop"}}]])
    t = Terminal(model="native-model",extra_env=env)
    try:
        t.send(b"Fail after tool start.")
        t.expect(b"Recovered after tool start.")
        t.expect(b"gx> ")
        assert len(other_requests)==before+2 and other_choices[-2:]==["auto","auto"]
        assert b"What should gx do?" not in t.output and b"Allow?" not in t.output
        assert "read_1" not in json.dumps(other_requests[-1])
    finally:
        t.close(terminate=True)

check_unstarted_tool_recovery()

def check_saved_search_rows(cancel):
    state = tmp / ("cancel-search-rows" if cancel else "saved-search-rows")
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", NO_COLOR="1")
    path = repo/"reference-notes.md"
    path.write_text("alpha beta gamma\n" + ("reference line "*10+"\n")*350)
    release = threading.Event()
    def searches():
        handle = re.search(r"result-[0-9a-f]{64}\.txt", json.dumps(other_requests[-1]))[0]
        frames = [{"type":"text-delta","delta":"Searching the notes."}]
        for word in ("alpha","beta","gamma"):
            args = {"handle":handle,"query":word}
            frames.extend([{"type":"tool-input-start","id":word,"toolName":"read_tool_result"},
                           {"type":"tool-input-delta","id":word,"delta":json.dumps(args)},
                           {"type":"tool-input-end","id":word},
                           {"type":"tool-call","toolCallId":word,"toolName":"read_tool_result","input":args}])
        return (release,frames,None if cancel else {"type":"finish","finishReason":{"unified":"tool-calls"}})
    other_replies.extend([
        [{"type":"tool-call","toolCallId":"source","toolName":"read_file","input":{"path":path.name}},
         {"type":"finish","finishReason":{"unified":"tool-calls"}}],searches])
    if not cancel:
        other_replies.append([{"type":"text-delta","delta":"Searches complete."},{"type":"finish","finishReason":{"unified":"stop"}}])
    t = Terminal(model="native-model",extra_env=env)
    suffix = b' reference-notes.md output for "alpha", "beta", "gamma"'
    try:
        t.send(b"Read the notes, then search them.")
        t.expect(b"Searching"+suffix)
        if cancel:
            os.write(t.fd,b"\x1b")
            t.expect(b"esc again to interrupt")
            os.write(t.fd,b"\x1b")
            t.expect(b"Interrupted.")
            for word in ("alpha","beta","gamma"):
                label = 'Cancelled reference-notes.md output for "' + word + '"'
                assert (("└ " if word=="gamma" else "├ ")+label).encode() in t.output
                assert ("▪ "+label+" · What can gx do differently?").encode() in t.output
        else:
            release.set()
            t.expect(b"Searched"+suffix)
            t.expect(b"Searches complete.")
        t.expect(b"gx> ")
        assert b"result-" not in t.output
        if not cancel:
            fcntl.ioctl(t.fd,termios.TIOCSWINSZ,struct.pack("HHHH",64,180,0,0))
            os.write(t.fd,b"\x0f")
            t.expect(b"Full transcript")
            details = t.expect(b"Ctrl+O or Esc close")
            for word in ("alpha","beta","gamma"):
                assert ('/reference-notes.md output for "'+word+'"').encode() in details, details[-2600:]
            assert b'output for "alpha", "beta"' not in details
    finally:
        release.set()
        t.close(terminate=True)
        path.unlink()
    resumed = Terminal(model="native-model",resume=True,extra_env=env)
    resumed.close(terminate=True)
    if cancel:
        assert b"Searching the notes." in resumed.output and b"Cancelled reference-notes" not in resumed.output
        assert "▪ Cancelled · What can gx do differently?".encode() in resumed.output, resumed.output[-1500:]
    else:
        assert b"Searched"+suffix in resumed.output, resumed.output[-1500:]
    assert b"result-" not in resumed.output

check_saved_search_rows(False)
check_saved_search_rows(True)

def check_command_summary():
    state = tmp / "command-summary"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", NO_COLOR="1", GX_MODE="full-access")
    nested = repo/"vercel/packages/cli/test/fixtures/unit/commands/git/connect/unlink"
    nested.mkdir(parents=True)
    commands = ["cd . && printf TOOL_SUMMARY_FIRST_COMMAND",f"cd {nested} && pwd","printf TOOL_SUMMARY_THIRD_COMMAND"]
    before = len(other_requests)
    calls = [{"type":"tool-call","toolCallId":f"summary_{i}","toolName":"shell",
              "input":{"request":{"action":"run","yield_time_ms":30000,"command":command}}}
             for i,command in enumerate(commands)]
    other_replies.extend([[*calls,{"type":"finish","finishReason":{"unified":"tool-calls"}}],
                          [{"type":"text-delta","delta":"TOOL_SUMMARY_FINAL"},{"type":"finish","finishReason":{"unified":"stop"}}]])
    row = "● Ran pwd, printf · 3 calls ✓".encode()
    for resume in (False,True):
        t = Terminal(model="native-model",extra_env=env,resume=resume)
        try:
            if not resume:
                t.send(b"Run the prepared command summary fixture.")
                t.expect("● Running pwd, printf · 3 calls".encode())
                response = t.expect(b"gx> ")
                # A progress tick may paint and erase the line below the cursor
                # between streamed text chunks. Keep all response bytes intact.
                redraw = rb"\x1bD\x1b7\r\x1b\[2K[^\r\n\x1b]*\x1b8\x1b\[A\x1b7\x1b\[B\r\x1b\[2K\x1b8"
                assert b"TOOL_SUMMARY_FINAL" in re.sub(redraw, b"", response), response[-1600:]
                assert "Running pwd, printf · 3 calls ✓".encode() not in t.output
            assert row in t.output and str(repo).encode() not in t.output, t.output[-1700:]
            fcntl.ioctl(t.fd,termios.TIOCSWINSZ,struct.pack("HHHH",60,100,0,0))
            t.expect(row)
            os.write(t.fd,b"\x0f")
            t.expect(b"Full transcript")
            details = t.expect(b"Ctrl+O or Esc close")
            for command in commands:
                label = command.removeprefix("cd . && ").replace(str(repo),".")
                assert ("● Ran "+label).encode() in details, details[-2500:]
            assert b"Ran cd . &&" not in details and str(repo).encode() not in details, details[-2500:]
        finally:
            t.close(terminate=True)
    assert len(other_requests)==before+2
    outputs = [part for msg in other_requests[-1] if msg["role"]=="tool" for part in msg["content"]]
    assert [part["toolCallId"] for part in outputs]==["summary_0","summary_1","summary_2"]
    assert str(nested) in json.dumps(outputs[1])

check_command_summary()

def check_shell_syntax():
    state = tmp / "shell-syntax"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", NO_COLOR="1", GX_MODE="full-access")
    cases = [
        ("echo $(echo 1)#2; printf ok","echo, printf","1#2"),
        ("cat <\\\n<'EOF'\nThe model's notes\nEOF\nwc -c /dev/null","cat, wc","The model's notes"),
    ]
    before = len(other_requests)
    for i,(command,_,_) in enumerate(cases):
        other_replies.append([{"type":"tool-call","toolCallId":f"script_{i}","toolName":"shell",
                               "input":{"request":{"action":"run","yield_time_ms":30000,"command":command}}},
                              {"type":"finish","finishReason":{"unified":"tool-calls"}}])
        other_replies.append([{"type":"text-delta","delta":f"Script {i} done."},
                              {"type":"finish","finishReason":{"unified":"stop"}}])
    for resume in (False,True):
        t = Terminal(model="native-model",extra_env=env,resume=resume)
        try:
            for i,(_,summary,_) in enumerate(cases):
                if not resume:
                    t.send(f"Run script {i}.".encode())
                    t.expect(f"Script {i} done.".encode())
                    t.expect(b"gx> ")
                assert ("● Ran "+summary+" ✓").encode() in t.output, t.output[-1500:]
            assert b"The model's notes" not in t.output and b"$(echo" not in t.output
        finally:
            t.close(terminate=True)
    assert len(other_requests)==before+2*len(cases)
    for i,(_,_,output) in enumerate(cases):
        assert output in json.dumps(other_requests[before+2*i+1][-1])

check_shell_syntax()

def check_read_ranges():
    state = tmp / "read-ranges"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", NO_COLOR="1")
    source = repo/"range.go"
    source.write_text("first\nmiddle\nlast\n")
    before = len(other_requests)
    def read(n):
        return {"type":"tool-call","toolCallId":"range_"+str(n),"toolName":"read_file",
                "input":{"path":source.name,"start_line":n,"line_count":1}}
    finish = {"type":"finish","finishReason":{"unified":"tool-calls"}}
    stop = {"type":"finish","finishReason":{"unified":"stop"}}
    other_replies.extend([[read(2),finish],[{"type":"text-delta","delta":"One range complete."},stop],
                          [read(1),read(3),finish],[{"type":"text-delta","delta":"Both ranges complete."},stop]])
    try:
        for resume in (False,True):
            t = Terminal(model="native-model",extra_env=env,resume=resume)
            try:
                if not resume:
                    t.send(b"Read the middle line.")
                    t.expect(b"One range complete.")
                    t.expect(b"gx> ")
                    t.send(b"Read the first and last lines.")
                    t.expect(b"Both ranges complete.")
                    t.expect(b"gx> ")
                clean = plain_file_links(t.output)
                assert b"Read range.go L2-2" in clean and "Read range.go · 2 parts".encode() in clean, clean[-2000:]
                assert b"Read range.go L2-2" in clean.split(b"One range complete.")[0]
                assert b"Read range.go L3-3" not in clean
                fcntl.ioctl(t.fd,termios.TIOCSWINSZ,struct.pack("HHHH",80,120,0,0))
                os.write(t.fd,b"\x0f")
                t.expect(b"Full transcript")
                details = t.expect(b"Ctrl+O or Esc close")
                assert re.findall(rb"Read range.go L(\d+-\d+)",details)==[b"2-2",b"1-1",b"3-3"], details[-2400:]
            finally:
                t.close(terminate=True)
        assert len(other_requests)==before+4
        single = json.dumps(other_requests[before+1][-1])
        assert "middle" in single and "first" not in single and "last" not in single, single
    finally:
        source.unlink()

check_read_ranges()

def check_running_search_group():
    state = tmp / "running-search"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", NO_COLOR="1")
    gate = threading.Event()
    start, finish = [], []
    for word in ("alpha","beta","gamma","delta"):
        event = {"toolCallId":"query_"+word,"toolName":"exa_search","providerExecuted":True}
        start.append(dict(event,type="tool-call",input={"query":"github "+word,"include_domains":["github.com"]}))
        finish.append(dict(event,type="tool-result",result={"results":[]}))
    finish.extend([{"type":"text-delta","delta":"Four searches done."},{"type":"finish","finishReason":{"unified":"stop"}}])
    other_replies.append((gate,start,finish))
    t = Terminal(model="native-model",extra_env=env)
    rows = " GitHub · 4 queries\r\n├ alpha\r\n├ beta\r\n├ gamma\r\n└ delta".encode()
    try:
        t.send(b"Search four terms.")
        t.expect("● Searching".encode()+rows)
        fcntl.ioctl(t.fd,termios.TIOCSWINSZ,struct.pack("HHHH",40,40,0,0))
        t.expect("● Searching".encode()+rows)
        gate.set()
        t.expect(b"Four searches done.")
        t.expect(b"gx> ")
        assert "● Searched".encode()+rows in t.output, t.output[-1800:]
    finally:
        gate.set()
        t.close(terminate=True)
    resumed = Terminal(model="native-model",extra_env=env,resume=True)
    resumed.close(terminate=True)
    assert "● Searched".encode()+rows in resumed.output and b"Searching GitHub" not in resumed.output

check_running_search_group()

def check_search_rows():
    state = tmp / "search-rows"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", NO_COLOR="1")
    src = repo/"desktop/src"
    src.mkdir(parents=True,exist_ok=True)
    (src/"window.ts").write_text("createWindow()\n")
    before = len(other_requests)
    calls = [{"type":"tool-call","toolCallId":"local_"+str(i),"toolName":name,
              "input":{"path":path,"pattern":pattern}} for i,(name,path,pattern) in enumerate([
                  ("grep_files","desktop/src","createWindow"),("grep_files","desktop","createWindow"),
                  ("glob_files","desktop","*.ts")])]
    hosted = []
    for i,query in enumerate(("github zig tls client","github zig tls client","a\u009b31mred")):
        args = {"query":query}
        if i<2:
            args.update(include_domains=["github.com"],num_results=5)
        event = {"toolCallId":"hosted_"+str(i),"toolName":"exa_search","providerExecuted":True}
        hosted.extend([dict(event,type="tool-call",input=args),dict(event,type="tool-result",result={"results":[]})])
    event = {"toolCallId":"hosted_failed","toolName":"exa_search","providerExecuted":True}
    hosted.extend([dict(event,type="tool-call",input={"query":"github broken lookup","include_domains":["github.com"],"num_results":7}),
                   dict(event,type="tool-result",result={"error":{"type":"tool_execution_failed","message":"search provider limit"}})])
    stop = {"type":"finish","finishReason":{"unified":"stop"}}
    other_replies.extend([[*calls,{"type":"finish","finishReason":{"unified":"tool-calls"}}],
                          [{"type":"text-delta","delta":"Local results complete."},stop],
                          [*hosted,{"type":"text-delta","delta":"Hosted results complete."},stop]])
    for resume in (False,True):
        t = Terminal(model="native-model",extra_env=env,resume=resume)
        try:
            if not resume:
                for kind in ("Local","Hosted"):
                    t.send((kind+" search fixture.").encode())
                    t.expect((kind+" results complete.").encode())
                    t.expect(b"gx> ")
            for label in ("Couldn't search broken lookup","Searched createWindow in src, desktop","Matched *.ts","Searched GitHub for zig tls client · 2 calls",
                          r"Searched the web for a\u{009b}31mred"):
                assert label.encode() in t.output, (label,t.output[-1900:])
            fcntl.ioctl(t.fd,termios.TIOCSWINSZ,struct.pack("HHHH",80,120,0,0))
            os.write(t.fd,b"\x0f")
            t.expect(b"Full transcript")
            details = t.expect(b"Ctrl+O or Esc close")
            assert b"Couldn't search broken lookup" in details and b"num_results: 7" in details
            assert b"search provider limit" not in details and details.count(b'include_domains: ["github.com"]')==3
            for label in (b"Searched createWindow",b"Searched GitHub for zig tls client",b"query: github zig tls client",
                          b"num_results: 5"):
                assert details.count(label)==2, (label,details[-2300:])
            assert b"Matched *.ts" in details and rb"Searched the web for a\u{009b}31mred" in details
            assert b"\xc2\x9b" not in t.output
        finally:
            t.close(terminate=True)
    assert len(other_requests)==before+3

check_search_rows()

def check_missing_result():
    state = tmp / "missing-result"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", NO_COLOR="1", GX_TRACE_LOG=str(state/"trace.log"),
               GX_RECORD=str(state/"session.fxtape"), GX_RECORD_INPUT="1")
    before = len(other_requests)
    expected = ("read_tool_result failed for handle unknown-dogfood-handle: ResultHandleNotFound. "
                "No exact match exists in the active tool-result store; handles are session-scoped "
                "and must be copied exactly from the tool result preview.")
    other_replies.extend([
        [{"type":"tool-call","toolCallId":"read_result_unknown_1","toolName":"read_tool_result",
          "input":{"handle":"unknown-dogfood-handle","start_byte":1,"byte_count":64}},
         {"type":"finish","finishReason":{"unified":"tool-calls"}}],
        [{"type":"text-delta","delta":"Read failure handled."},{"type":"finish","finishReason":{"unified":"stop"}}]])
    t = Terminal(model="native-model",extra_env=env)
    try:
        t.send(b"Exercise the unavailable tool-result handle.")
        t.expect(b"Read failure handled.")
        t.expect(b"gx> ")
    finally:
        t.close(terminate=True)
    assert len(other_requests)==before+2
    snapshot, = state.glob("sessions/*/*.json")
    saved = json.loads(subprocess.check_output([binary,"session",snapshot.stem,"--json"],cwd=repo,env={**os.environ,**env}))
    assert b"Couldn't read more output" in t.output, t.output[-1500:]
    assert expected in json.dumps(other_requests[-1]), other_requests[-1][-1]
    result, = saved["history"][0]["execution"]["tool_steps"][0]["tool_results"]
    assert result["status"]=="failure" and result["output"]==expected, result
    assert (state/"session.fxtape").stat().st_size and (state/"trace.log").stat().st_size

check_missing_result()

def check_cancel_recovery():
    state = tmp / "cancel-recovery"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               TERM_PROGRAM="fixture", NO_COLOR="1")
    before = len(other_requests)
    failure = [{"type":"error","error":{"code":"provider_error","message":"route failed"}},
               {"type":"finish","finishReason":{"unified":"error","raw":"provider_error"}}]
    other_replies.extend([failure,[{"type":"text-delta","delta":"partial recovery output"},*failure],failure,
                          [{"type":"text-delta","delta":"must not send"},{"type":"finish","finishReason":{"unified":"stop"}}]])
    t = Terminal(model="native-model",extra_env=env)
    try:
        t.send(b"Cancel during provider recovery backoff.")
        t.expect(b"partial recovery output")
        t.expect(b"attempt 3")
        os.write(t.fd,b"\x1b")
        t.expect(b"esc again to interrupt")
        os.write(t.fd,b"\x1b")
        t.expect(b"What can gx do differently?")
        t.expect(b"gx> ")
        assert len(other_requests)==before+3 and len(other_replies)==1
        for unexpected in (b"Cancelled",b"Cancelling",b"ModelError",b"must not send"):
            assert unexpected not in t.output
    finally:
        t.close(terminate=True)
        other_replies.clear()

check_cancel_recovery()

def check_gateway_retry_trace():
    state = tmp / "retry-trace-profile"
    trace = tmp / "retry-trace.log"
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="other-fixture",
               GX_TRACE_LOG=str(trace), GX_TRACE_SCOPES="agent")
    def event(code, message):
        return {"type":"error","providerError":{"type":code,"message":message}}
    def finish(reason):
        return {"type":"finish","finishReason":{"unified":reason}}
    def records(name):
        return [line for line in trace.read_text().splitlines() if "event="+name+" " in line]
    def ask(label, expected, ok, *flags):
        t = Terminal(model="native-model",extra_env=env,flags=("ask","--json","--full-access","--no-save",*flags,label),first_output=expected)
        if ok:
            t.close(finished=True)
        else:
            assert os.waitstatus_to_exitcode(os.waitpid(t.pid,0)[1]) == 1
            os.close(t.fd)
        return json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
    partial = {"type":"text-delta","delta":"private partial text"}
    tool = {"type":"tool-input-start","id":"private-tool-id","toolName":"write_file"}
    start = len(other_requests)
    other_replies.extend([[event("provider_error","first route failure"),finish("error")],
                          [partial,tool,event("gateway_stream_timeout","exceeded duration (other-fixture)")],
                          [{"type":"text-delta","delta":"Stream recovered."},finish("stop")]])
    result = ask("Recover from the gateway failures.",b'"final_output":"Stream recovered."',True,"--fast")
    assert result["recovery"] == {"state":"recovered","attempt":3,"cause":"dropped"}
    rows = records("route_failure")
    assert len(other_requests) == start+3 and len(rows) == 2
    assert "selected_model=native-model route=native-model fast_mode=true attempt=1 http_status=200" in rows[0]
    assert rows[0].endswith("finish_reason=error saw_content=false saw_tool_start=false retry=true detail=provider_error: first route failure")
    assert rows[1].endswith("attempt=2 http_status=200 finish_reason=error saw_content=true saw_tool_start=true retry=true detail=gateway_stream_timeout: exceeded duration ([redacted])")
    assert other_requests[start] == other_requests[start+1] == other_requests[start+2][:-1]
    note = other_requests[start+2][-1]
    assert note["role"] == "user" and "gx did not execute that call" in json.dumps(note)
    block = event("invalid_request_error","Output blocked by content filtering policy")
    other_replies.extend([[tool,block]]*4)
    result = ask("Exercise automatic filter retries.",b'"exit_code":1',False)
    rows = records("route_failure")[2:]
    assert len(rows)==4 and len(other_requests)==start+7
    for i,row in enumerate(rows,1):
        assert f"attempt={i} http_status=200 finish_reason=content-filter" in row
        assert ("retry=true" in row) == (i<4) and "saw_tool_start=true" in row
    resends = records("content_filter_resend")
    assert len(resends)==3 and all(f"attempt={i} model=native-model" in row for i,row in enumerate(resends,2))
    other_replies.append([event("provider_down","earlier"),event("invalid_request_error","bad input")])
    ask("Reject the final attempt.",b"invalid_request_error: bad input",False)
    assert len(records("route_failure"))==7 and records("route_failure")[-1].endswith("retry=false detail=invalid_request_error: bad input")
    # A manual retry after the fourth block must not be counted as an automatic resend.
    before_wait = len(other_requests)
    other_replies.extend([[block]]*4)
    t = Terminal(model="native-model",extra_env=env)
    t.send(b"Wait for manual retry.")
    t.expect(b"Enter to retry> ")
    assert len(other_requests) == before_wait+4 and "retry=false" in records("route_failure")[-1]
    assert len(records("content_filter_resend")) == 6
    other_replies.append([{"type":"text-delta","delta":"Approved retry recovered."},finish("stop")])
    os.write(t.fd,b"\r")
    t.expect(b"Approved retry recovered.")
    t.expect(b"gx> ")
    t.close()
    assert len(other_requests) == before_wait+5 and len(records("route_failure")) == 11
    assert len(records("content_filter_resend")) == 6
    log = trace.read_text()
    assert all(value not in log for value in ("private partial text","private-tool-id","other-fixture"))

    target = repo / "regenerate-edit.txt"
    target.write_text("original line\n")
    args = {"path":target.name,"old_string":"original line","new_string":"updated line"}
    edit = {"type":"tool-call","toolCallId":"replacement","toolName":"edit_file","input":args}
    start = len(other_requests)
    other_replies.extend([
        [{"type":"tool-input-start","id":"abandoned","toolName":"edit_file"},
         {"type":"tool-input-delta","id":"abandoned","delta":json.dumps(args)[:-2]}],
        [edit,finish("tool-calls")],
        [{"type":"text-delta","delta":"Edit recovered."},finish("stop")],
    ])
    result = ask("Update the original line.",b'"final_output":"Edit recovered."',True)
    assert len(other_requests) == start+3
    assert other_requests[start+1] == [*other_requests[start],note]
    assert other_requests[start+2][-1]["role"] == "tool" and note not in other_requests[start+2]
    assert len(result["tool_calls"]) == 1 and target.read_text() == "updated line\n"

    before = set(state.glob("sessions/*/*.json"))
    other_replies.append([tool,event("provider_error","lost request"),finish("error")])
    t = Terminal(model="native-model",extra_env=env)
    t.send(b"Resume the provisional call after restart.")
    t.expect(b"next try in 1s")
    t.close(kill=True)
    saved, = set(state.glob("sessions/*/*.json")) - before
    other_replies.append([{"type":"text-delta","delta":"Recovered after restart."},finish("stop")])
    t = Terminal(model="native-model",extra_env=env,flags=("--resume",saved.stem),first_output=b"Recovered after restart.")
    t.expect(b"gx> ")
    t.close()
    assert other_requests[-1][-1] == note

    for name, explicit in [("exa_search",True),("parallel_search",False),("perplexity_search",True),("web_search",True)]:
        search = {"type":"tool-input-start","id":"search","toolName":name}
        if explicit:
            search["providerExecuted"] = True
        other_replies.extend([[search], [{"type":"text-delta","delta":"Search recovered."},finish("stop")]])
        ask("Recover a provider search.", b'"final_output":"Search recovered."', True)
        assert other_choices[-2:] == ["auto","auto"]
        assert "search was running at the provider" in json.dumps(other_requests[-1][-1])

    unknown = {"type":"tool-call","toolCallId":"hosted","toolName":"provider_action","input":{},"providerExecuted":True}
    other_replies.extend([[unknown,search], (503,{}), [{"type":"text-delta","delta":"Reviewed."},finish("stop")]])
    ask("Review the uncertain provider action.", b'"final_output":"Reviewed."', True)
    assert other_choices[-3:] == ["auto","none","none"]
    assert other_requests[-2] == other_requests[-1]
    assert "Reconcile the available tool evidence" in json.dumps(other_requests[-1][-1])

    sentinel = repo / "unexpected-reconciliation-call"
    forbidden = {"type":"tool-call","toolCallId":"unexpected","toolName":"write_file","input":{"path":sentinel.name,"content":"unexpected"}}
    other_replies.extend([[unknown], [forbidden,finish("tool-calls")]])
    result = ask("Try a tool during reconciliation.", b'"exit_code":1', False)
    assert other_choices[-2:] == ["auto","none"] and not sentinel.exists() and not result["tool_calls"]
    assert result["recovery"] == {"state":"failed","attempt":2,"cause":"dropped","message":"⚠ Tool state needs review · unexpected tool call during reconciliation · context preserved"}
    malformed = {"type":"finish","finishReason":{"unified":"error","raw":"MALFORMED_FUNCTION_CALL"}}
    other_replies.extend([[unknown], [malformed]])
    result = ask("Handle a malformed tool during review.", b'"exit_code":1', False)
    assert other_choices[-2:] == ["auto","none"] and "malformed tool call during reconciliation" in result["recovery"]["message"]

    before = set(state.glob("sessions/*/*.json"))
    other_replies.append([unknown])
    t = Terminal(model="native-model",extra_env=env)
    t.send(b"Resume an uncertain provider operation.")
    t.expect(b"next try in 1s")
    t.close(kill=True)
    saved, = set(state.glob("sessions/*/*.json")) - before
    other_replies.append([{"type":"text-delta","delta":"Reviewed after restart."},finish("stop")])
    t = Terminal(model="native-model",extra_env=env,flags=("--resume",saved.stem),first_output=b"Reviewed after restart.")
    t.expect(b"gx> ")
    t.close()
    assert other_choices[-1] == "none" and "Reconcile the available tool evidence" in json.dumps(other_requests[-1][-1])

    call = {"type":"tool-call","toolCallId":"confirmed-search","toolName":"exa_search","input":{"query":"zig"},"providerExecuted":True}
    confirmed = {"type":"tool-result","toolCallId":"confirmed-search","result":{"content":"exact provider-side result"}}
    failed_search = [call,confirmed,event("provider_error","route failed"),finish("error")]
    repeat = [call,dict(confirmed,result={"content":"discard repeated result"}),finish("tool-calls")]
    before = len(other_requests)
    other_replies.extend([failed_search, repeat, [{"type":"text-delta","delta":"Used existing result."},finish("stop")]])
    ask("Use the confirmed result.",b'"final_output":"Used existing result."',True)
    assert len(other_requests) == before+3
    for prompt in other_requests[-2:]:
        wire = json.dumps(prompt)
        assert wire.count("exact provider-side result") == 1 and "discard repeated result" not in wire
        evidence, = [m for m in prompt if m["role"]=="tool" and m["content"][0]["toolCallId"]=="confirmed-search"]
        assert evidence["content"][0]["output"] == {"type":"text","value":'{"content":"exact provider-side result"}'}
    assert "Continue from the confirmed tool result" in json.dumps(other_requests[-2][-1])
    assert "Continue from the confirmed tool result" not in json.dumps(other_requests[-1])
    assert len(records("provider_tool_recovery_materialized"))==1
    assert len(records("provider_tool_recovery_duplicate_suppressed"))==1

    before = set(state.glob("sessions/*/*.json"))
    other_replies.append(failed_search)
    t = Terminal(model="native-model",extra_env=env)
    t.send(b"Keep the search result through restart.")
    t.expect(b"next try in 1s")
    t.close(kill=True)
    saved, = set(state.glob("sessions/*/*.json")) - before
    other_replies.append([{"type":"text-delta","delta":"Evidence recovered."},finish("stop")])
    reports=tmp/"recovered-search-trace"
    reports.mkdir()
    t = Terminal(model="native-model",extra_env=dict(env,TMPDIR=str(reports)),flags=("--resume",saved.stem),first_output=b"Evidence recovered.")
    t.expect(b"gx> ")
    t.send(b"/trace")
    t.expect(b"Review and redact it before sharing.")
    report,=reports.glob("gx-trace-*.jsonl")
    rows=[json.loads(line) for line in report.read_text().splitlines()]
    assert [r for r in rows if r["type"]=="web_search_call"]==[{"type":"web_search_call","status":"ok"}]
    assert next(r for r in rows if r["type"]=="tool_calls")["web_search_retained"]==1
    t.close()
    assert "exact provider-side result" in json.dumps(other_requests[-1])
    assert "confirmed tool result" in json.dumps(other_requests[-1][-1])

    inspected = subprocess.check_output([binary,"session",saved.stem,"--json"],cwd=repo,env=dict(os.environ,GX_HOME=str(state)))
    turn = json.loads(inspected)["history"][-1]
    step, = turn["execution"]["tool_steps"]
    admitted, = step["tool_results"]
    recorded, = step["tool_calls"]
    assert admitted["tool_call_id"] == recorded["id"] == "confirmed-search"
    assert admitted["provider_native"] and admitted["status"] == "success" and admitted["created_at_ms"] > 0
    assert json.loads(admitted["output"]) == confirmed["result"] and recorded["provider_result"] == admitted["output"]

    other_replies.extend([failed_search, [call,confirmed,confirmed,finish("tool-calls")]])
    failed = ask("Reject an ambiguous repeated result.",b'"exit_code":1',False)
    assert not failed["tool_calls"] and len(records("provider_tool_recovery_duplicate_suppressed"))==1
    assert "exact provider-side result" in json.dumps(other_requests[-1])

    partial = {"type":"text-delta","delta":"obsolete answer fragment"}
    other_replies.extend([failed_search, [partial], [call,confirmed,{"type":"text-delta","delta":"Answer with existing evidence."},finish("tool-calls")]])
    result = ask("Use the evidence after an interrupted retry.",b'"final_output":"Answer with existing evidence."',True)
    assert result["final_output"] == "Answer with existing evidence."
    assert json.dumps(other_requests[-1]).count("exact provider-side result") == 1
    assert "obsolete answer fragment" not in json.dumps(other_requests[-1])

check_gateway_retry_trace()
def check_gateway_malformed_calls():
    state = tmp / "malformed-calls-profile"
    trace = tmp / "malformed-calls.log"
    env = dict(gateway_env,GX_HOME=str(state),GX_PROVIDER="gateway",AI_GATEWAY_API_KEY="other-fixture",
               GX_TRACE_LOG=str(trace),GX_TRACE_SCOPES="agent")
    def ask(label, expected, ok=True):
        t = Terminal(model="native-model",extra_env=env,flags=("ask","--json","--full-access","--no-save",label),first_output=expected.encode())
        if ok:
            t.close(finished=True)
        else:
            assert os.waitstatus_to_exitcode(os.waitpid(t.pid,0)[1]) == 1
            os.close(t.fd)
        assert not other_replies and b"next try in" not in t.output and b"Asking it to try again." in t.output
        return json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))

    recorded = (root/"tests/integration/testdata/gemini-malformed-function-call.sse").read_text()
    frames = [json.loads(line[6:]) for line in recorded.splitlines() if line.startswith("data: {")]
    malformed = frames[-1]
    finished = [{"type":"text-delta","delta":"Read after correction."},{"type":"finish","finishReason":{"unified":"stop"}}]
    read = {"type":"tool-call","toolName":"read_file","toolCallId":"accepted","input":{"path":"malformed-source.txt"}}
    (repo / "malformed-source.txt").write_text("alpha\nbeta\n")
    sentinel = repo / "malformed-discarded.txt"
    discarded = {"type":"tool-call","toolName":"write_file","toolCallId":"dropped","input":{"path":sentinel.name,"content":"discard"}}
    start = len(other_requests)
    other_replies.extend([frames,[read,{"type":"finish","finishReason":{"unified":"tool-calls"}}],[discarded,malformed],finished])
    result = ask("Read the malformed-call fixture.",'"final_output":"Read after correction."')
    assert len(other_requests)==start+4 and other_choices[start:]==["auto"]*4
    assert [call["name"] for call in result["tool_calls"]]==["read_file"] and not sentinel.exists()
    first = other_requests[start+1][-1]
    assert first["role"]=="user" and "Your last tool call could not be read" in json.dumps(first)
    assert "I will read" not in json.dumps(other_requests[start+1])
    assert first in other_requests[-1] and "beta" in json.dumps(other_requests[-1])
    assert "Your last tool call to write_file could not be read" in json.dumps(other_requests[-1][-1])

    start = len(other_requests)
    unknown = dict(discarded,toolName="provider_supplied_name")
    other_replies.extend([[unknown,malformed],[malformed],[malformed]])
    result = ask("Stop after three malformed calls.",'"exit_code":1',False)
    assert len(other_requests)==start+3 and not result["tool_calls"] and not sentinel.exists()
    last = other_requests[-1]
    assert "Your last tool call could not be read" in json.dumps(last[-2])
    assert "make smaller calls" in json.dumps(last[-1]) and "provider_supplied_name" not in json.dumps(last)
    assert "could not be read 3 times in a row" in json.dumps(result)
    log = trace.read_text()
    assert log.count("event=malformed_tool_call_feedback ")==4 and log.count("event=malformed_tool_call_failed ")==1
    assert "count=1 tool=write_file tool_call_count=1" in log and "count=3 tool= tool_call_count=0" in log

    seen, release = threading.Event(), threading.Event()
    def hold():
        seen.set()
        release.wait(15)
    other_replies.extend([[discarded,malformed],hold])
    t = Terminal(model="native-model",extra_env=env)
    t.send(b"Resume a correction after restart.")
    try:
        t.wait_for(seen.is_set, "provider received the correction before restart")
        t.close(kill=True)
    finally:
        release.set()
    saved, = state.glob("sessions/*/*.json")
    other_replies.extend([[malformed],finished])
    t = Terminal(model="native-model",extra_env=env,flags=("--resume",saved.stem),first_output=b"Read after correction.")
    t.expect(b"gx> ")
    t.close()
    wire = json.dumps(other_requests[-1])
    assert wire.count("Your last tool call to write_file") == 1 and wire.count("make smaller calls") == 1
    assert not sentinel.exists()

check_gateway_malformed_calls()
def check_gateway_tool_events():
    env = dict(gateway_env,GX_HOME=str(tmp/"tool-events"),GX_PROVIDER="gateway",AI_GATEWAY_API_KEY="other-fixture")
    def finish(reason):
        return {"type":"finish","finishReason":{"unified":reason}}
    def run(frames,mode="--full-access",success=True,workdir=None):
        other_replies.extend(frames)
        t = Terminal(model="native-model",extra_env=env,workdir=workdir,flags=("ask","--stream-events",mode,"--no-save","Exercise tool events."),first_output=b'"turn_start"')
        t.expect(b'"type":"result"')
        if success:
            t.close(finished=True)
        else:
            assert os.waitstatus_to_exitcode(os.waitpid(t.pid,0)[1])==1
            os.close(t.fd)
        rows = [json.loads(line) for line in t.output.splitlines() if line.startswith(b'{"')]
        assert not other_replies and rows[0]["type"]=="turn_start" and rows[-1]["type"]=="result"
        assert rows[0]["session_id"]==rows[-1]["session_id"]
        return rows[1:-1], rows[-1]

    final = [{"type":"text-delta","delta":"Settled."},finish("stop")]
    malformed = {"type":"finish","finishReason":{"unified":"error","raw":"MALFORMED_FUNCTION_CALL"}}
    sentinel = repo / "abandoned-stream-event.txt"
    start = {"type":"tool-input-start","id":"abandoned","toolName":"write_file"}
    call = {"type":"tool-call","toolCallId":"abandoned","toolName":"write_file","input":{"path":sentinel.name,"content":"written"}}
    events, result = run([[start,call,malformed],final])
    assert events==[] and not sentinel.exists() and not result["tool_calls"], events

    def partial(cid, name, prefix):
        return [{"type":"tool-input-start","id":cid,"toolName":name},
                {"type":"tool-input-delta","id":cid,"delta":prefix}]
    carried_start, carried_delta = partial("carried","toolbox",'{"run":"glob_files","arguments":{"pattern":"*.go","extra":')
    events, result = run([[carried_start,
        *partial("read","read_file",'{"path":"notes.txt","extra":'), carried_delta,
        *partial("hidden","toolbox",'{"run":"glob_files","arguments":'),
        *partial("custom","mcp_custom","{"),
        *partial("provider-search","web_search",'{"query":"weather"}'), malformed],final])
    assert [(e["call_id"],e["type"]) for e in events]==[(cid,kind) for cid in ("read","carried") for kind in ("tool_start","tool_end")], events
    assert all(e["target"]=="" for e in events if e["type"]=="tool_start")
    ends = [(e["call_id"],e["name"],e["error"]) for e in events if e["type"]=="tool_end"]
    assert ends==[(cid,name,"Connection interrupted before "+target+" ran") for cid,name,target in [
        ("read","read_file","notes.txt"),("carried","glob_files","*.go")]], ends
    assert not result["tool_calls"]

    # Repeated partial starts with one ID settle through the accepted execution.
    events, result = run([[start,malformed],[start,malformed],[start,call,finish("tool-calls")],final])
    assert [(e["type"],e["call_id"]) for e in events] == [("tool_start","abandoned"),("tool_end","abandoned")]
    assert events[0]["target"]==sentinel.name and events[1]["status"]=="completed" and "error" not in events[1]
    assert sentinel.read_text()=="written" and len(result["tool_calls"])==1

    alias = tmp / "stream-workspace-link"
    alias.symlink_to(repo, target_is_directory=True)
    outside = tmp / "stream-external.txt"
    outside.write_text("outside")
    long_name = "a"*115 + "☃tail.txt"
    escape_name = "control-\x1b[2J.txt"
    calls = [
        ("read-real", "read_file", {"path":str(sentinel)}, sentinel.name),
        ("read-link", "read_file", {"path":str(alias / sentinel.name)}, sentinel.name),
        ("write-link", "write_file", {"path":str(alias / "new-event.txt"),"content":"ok"}, "new-event.txt"),
        ("write-long", "write_file", {"path":str(alias / long_name),"content":"ok"}, "a"*115+"..."),
        ("write-escape", "write_file", {"path":str(repo / escape_name),"content":"ok"}, r"control-\x1b[2J.txt"),
        ("grep-pattern", "grep_files", {"path":str(sentinel),"pattern":str(repo)}, str(repo)),
        ("glob-pattern", "glob_files", {"path":str(repo),"pattern":"*.txt"}, "*.txt"),
        ("read-outside", "read_file", {"path":str(outside)}, str(outside)),
    ]
    frames = [{"type":"tool-call","toolCallId":cid,"toolName":name,"input":args} for cid,name,args,_ in calls]
    events, _ = run([[*frames,finish("tool-calls")],final],workdir=alias)
    targets = {e["call_id"]:e["target"] for e in events if e["type"]=="tool_start"}
    assert targets == {cid:want for cid,_,_,want in calls}, targets
    assert (repo / "new-event.txt").read_text()=="ok"

    hosted = {"type":"tool-call","toolCallId":"lookup","providerExecuted":True,"toolName":"exa_search","input":{"query":"release notes"}}
    hosted_result = {"type":"tool-result","toolCallId":"lookup","result":{"results":[]}}
    events, _ = run([[hosted,hosted_result,*final]])
    assert [(e["type"],e.get("target")) for e in events]==[("tool_start","release notes"),("tool_end",None)], events

    # A root agent has no parent. Its start event still identifies the attempted message.
    message = {"request":{"action":"message","agent":"parent","message":"  check\n the tests  "}}
    subagent = {"type":"tool-call","toolCallId":"message","toolName":"subagent","input":message}
    events, _ = run([[subagent,finish("tool-calls")],final])
    assert events[0]["target"]=="· check the tests", events

    lookups = [
        ("toolbox", {"search":"files"}, "files"),
        ("toolbox", {"search":"","server":"example"}, "example"),
        ("toolbox", {"open":str(repo / "skills" / "review" / "SKILL.md")}, "review"),
        ("toolbox", {"open":"review","resource":"README.md"}, "README.md"),
        ("monitor", {"action":"list"}, "list"),
    ]
    frames = [{"type":"tool-call","toolCallId":f"lookup-{i}","toolName":name,"input":args} for i,(name,args,_) in enumerate(lookups)]
    events, _ = run([[*frames,finish("tool-calls")],final])
    assert [e["target"] for e in events if e["type"]=="tool_start"]==[target for _,_,target in lookups], events

    # Project only the displayed command. The shell receives the quoted absolute path and newlines.
    output_path = repo / "shell event output"
    command = f'cd . && printf "%s\\n" "{sentinel}" > "{output_path}"\n   printf done >> "{output_path}"'
    shell_call = {"type":"tool-call","toolCallId":"run","toolName":"shell","input":{"action":"run","command":command}}
    events, _ = run([[shell_call,finish("tool-calls")],final])
    expected = command.removeprefix("cd . && ").replace(str(repo),".").replace("\n   "," ")
    assert events[0]["target"]==expected and output_path.read_text()==str(sentinel)+"\ndone", events

    def stop_job():
        session_id = re.search(r"shell-[A-Za-z0-9_-]{22}", json.dumps(other_requests[-1])).group()
        stop = {"type":"tool-call","toolCallId":"stop","toolName":"shell","input":{"action":"stop","session_id":session_id}}
        return [stop,finish("tool-calls")]
    shell_call["input"]={"command":"cd . && sleep 60","yield_time_ms":0}
    events, _ = run([[shell_call,finish("tool-calls")],stop_job,final])
    assert [(e["call_id"],e["target"]) for e in events if e["type"]=="tool_start"]==[("run","sleep 60"),("stop","sleep 60")], events
    assert events[-1]["status"]=="completed", events

    shell = {"type":"tool-call","toolCallId":"deny","toolName":"shell","input":{"command":"echo nope"}}
    events, result = run([[shell,finish("tool-calls")]],mode="--ask",success=False)
    assert [e["type"] for e in events]==["tool_start","tool_end"] and events[-1]["status"]=="denied" and events[-1]["error"]
    assert result["error"]=="NonInteractivePermissionRequired" and result["steps"]==1

check_gateway_tool_events()
def check_google_daily_limit():
    state = tmp / "google-daily-limit"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false,"experimental":{"google":true}}')
    account = dict(subject="123", email="user@example.test", client_id="gx-fixture",
                   access_token="plan-access", access_token_expires_at_s=int(time.time()) + 3600,
                   refresh_token="refresh", refresh_token_expires_at_s=int(time.time()) + 7200,
                   dpop_private_key=base64.urlsafe_b64encode(bytes(31) + b"\x01").decode().rstrip("="),
                   granted_scopes=[])
    login = state / "google-auth.json"
    login.write_text(json.dumps(dict(schema_version=1, active_account_sub="123", accounts={"123":account})))
    login.chmod(0o600)
    env = dict(GX_HOME=str(state), GX_PROVIDER="google", GX_FIXTURE_GOOGLE="1", GX_DISABLE_KEYCHAIN="1", GEMINI_API_KEY="")
    def launch(resume=False):
        return Terminal(resume=resume, model="gemini-4-neon", extra_env=env, second_http=True)
    prompt = b"Continue the Gemini task."
    t = launch()
    os.write(t.fd, b"/provider google pla\t")
    t.expect(b"gx> /provider google plan")
    t.send(b"")
    t.expect(b"Provider: google")
    t.expect(b"gx> ")
    assert b"sign in with Google" not in t.output and not google_daily_calls
    parked = login.with_suffix(".parked")
    login.rename(parked)
    try:
        status_env = dict(os.environ, **env)
        status_env["GEMINI_API_KEY"] = "unused-key-fixture"
        status_env.pop("GX_FIXTURE_GOOGLE", None)
        raw = subprocess.check_output([binary, "--provider", "google", "status", "--json"], env=status_env, cwd=repo)
        status = json.loads(raw)
        assert status["auth"] == "API key", status
    finally:
        parked.rename(login)
    t.send(prompt)
    t.expect(b"resets in 5 h 18 min")
    t.expect(b"Switch models: /model")
    t.expect(b"Use a Gemini API key: /provider google api-key")
    t.expect(b"[2] Use a Gemini API key")
    t.close(terminate=True)
    t = launch(resume=True)
    t.expect(b"[2] Use a Gemini API key")
    assert len(google_daily_calls) == 1
    os.write(t.fd, b"2")
    t.expect(b"Gemini API key (hidden)> ")
    t.expect(b"Paste or type a key")
    t.expect(b"/provider google api-key")
    t.expect(b"enter saves")
    t.expect(b"Saves to profile file")
    os.write(t.fd,b"fixture-daily-key")
    t.expect("•".encode()*17)
    fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 18, 105, 0, 0))
    t.expect("•".encode()*17)
    t.expect(b"esc cancels")
    t.send(b"")
    t.expect(b"Gemini API key saved.")
    t.expect(b"Provider: google")
    t.expect(b"gx> " + prompt)
    assert b"fixture-daily-key" not in t.output and len(google_daily_calls) == 1
    os.write(t.fd, b"\r")
    t.expect(b"[1] Switch to another model")
    t.expect(b"[2] Cancel this turn")
    os.write(t.fd, b"1")
    t.expect(b"Choose a model.")
    t.expect(b"1M context   64K output")
    os.write(t.fd, b"\x1b")
    t.expect(b"gx> " + prompt)
    assert [p for p, _ in google_daily_calls] == ["/v1beta/interactions:createPerUserQuota", "/v1beta/interactions"]
    os.write(t.fd, b"\x15")
    t.send(b"Delegate Gemini review")
    t.expect(b"reviewer: Daily limit reached")
    t.expect(b"[2] Open reviewer's screen")
    t.expect(b"[3] Stop reviewer")
    os.write(t.fd, b"2")
    t.expect(b"Enter to change model")
    t.send(b"/model")
    t.expect(b"Model [")
    t.send(b"Gemini 4 Carbon")
    t.expect(b"Reasoning [")
    t.send(b"high")
    t.expect(b"Gemini review finished.")
    child_models = [body["model"] for _,body in google_daily_calls if "You are the subagent" in body["system_instruction"]]
    assert child_models == ["gemini-4-neon", "gemini-4-carbon"], child_models
    t.close(terminate=True)

check_google_daily_limit()

def check_gateway_credit_recovery():
    env = dict(gateway_env, GX_PROVIDER="gateway", GX_HOME=str(tmp / "credit-wait"),
               AI_GATEWAY_API_KEY="recover-credit-fixture")
    Path(env["GX_HOME"]).mkdir()
    (Path(env["GX_HOME"]) / "settings.json").write_text(json.dumps({"session_titles": False}))
    card = b"Out of credits. What should gx do?"
    t = Terminal(model="native-model", extra_env=env)
    t.send(b"Retry the credit fixture.")
    t.expect(card)
    t.expect(b"I added credits, retry")
    t.close(terminate=True)
    t = Terminal(True, model="native-model", extra_env=env)
    t.expect(card)
    assert len(credit_turns) == 1
    os.write(t.fd, b"\r")
    t.expect(b"Credit recovery succeeded.")
    t.expect(b"gx> ")
    assert len(credit_turns) == 2
    t.send(b"Cancel the credit fixture.")
    t.expect(card)
    os.write(t.fd, b"3")
    t.expect(b"Interrupted.")
    t.expect(b"gx> ")
    assert len(credit_turns) == 3
    t.close()
    t = Terminal(True, model="native-model", extra_env=env)
    prompt = b"Switch the credit fixture."
    t.send(prompt)
    t.wait_for(lambda: len(credit_turns)==4, "pending credit request")
    os.write(t.fd,b"KEEP MY DRAFT")
    t.expect(b"gx> KEEP MY DRAFT")
    credit_release.set()
    t.expect(card)
    assert b"Resuming the interrupted request" not in t.output
    assert len(credit_turns) == 4 and prompt.decode() in json.dumps(credit_turns[-1][1][-1])
    os.write(t.fd, b"2")
    t.expect(b"Choose a model.")
    t.expect(b"Model [")
    t.send(b"alternate")
    t.expect(b"Credit recovery succeeded.")
    t.expect(b"gx> KEEP MY DRAFT")
    assert "KEEP MY DRAFT" not in json.dumps(credit_turns[-1])
    os.write(t.fd,b"\x15")
    assert len(credit_turns) == 5 and credit_turns[-1][0] == "alternate"
    assert prompt.decode() in json.dumps(credit_turns[-1][1][-1])
    t.close()

    # Dismissing the recovery picker must not resend the pending request.
    t = Terminal(model="native-model", extra_env=env)
    t.send(b"Dismiss the credit picker.")
    t.expect(card)
    os.write(t.fd, b"2")
    t.expect(b"Choose a model.")
    os.write(t.fd, b"\x1b")
    t.expect(b"Interrupted.")
    t.expect(b"gx> ")
    t.close()
    assert len(credit_turns) == 6


check_gateway_credit_recovery()

def check_child_credit_recovery():
    state = tmp / "child-credit-wait"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"session_titles": False,"experimental":{"hooks":True},
        "shortcuts":{"f5":"/model","f6":"/effort high","f7":"/effort low","f8":"/fast off",
        "f9":{"provider":"gateway","model":child_speed_model,"effort":"high","fast_mode":True},
        "f10":{"provider":"gateway","model":child_speed_model,"effort":"low","fast_mode":False},
        "f11":{"provider":"gateway","model":"absent-model","effort":"auto","fast_mode":False},
        "f12":{"provider":"codex","model":child_speed_model,"effort":"high","fast_mode":True}}}))
    env = dict(gateway_env, GX_PROVIDER="gateway", GX_HOME=str(state), AI_GATEWAY_API_KEY="child-credit-fixture")
    gate = ('payload=$(cat); echo "$payload" >> "$GX_HOME/events"; '
            'if test -f "$GX_HOME/hold" && echo "$payload" | grep -q PreModelSwitch; '
            'then echo $$ > "$GX_HOME/entered"; while test -f "$GX_HOME/hold"; do sleep .05; done; fi; '
            'if test -s "$GX_HOME/block" && echo "$payload" | grep -Fq "$(cat "$GX_HOME/block")"; '
            'then echo credit-choice-locked >&2; exit 2; fi')
    post = json.dumps({"systemMessage":"child model switch observed","hookSpecificOutput":{
        "hookEventName":"PostModelSwitch","additionalContext":"context for payer only"}})
    (state / "hooks.json").write_text(json.dumps({"hooks":{
        "ConfigChange":[{"hooks":[{"type":"command","command":gate}]}],
        "PreModelSwitch":[{"hooks":[{"type":"command","command":gate}]}],
        "PreToolUse":[{"matcher":"read_file","hooks":[{"type":"command","id":"busy-before-read",
            "command":'if grep -q child-speed.txt; then exit 0; fi; touch "$GX_HOME/parent-busy"; while ! test -f "$GX_HOME/parent-release"; do sleep .05; done'}]}],
        "PostModelSwitch":[{"hooks":[{"type":"command","id":"credit-post",
              "command":'cat >> "$GX_HOME/events"; echo >> "$GX_HOME/events"; while ! test -f "$GX_HOME/post-release"; do sleep .05; done; printf %s '+shlex.quote(post)}]}]}}))
    subprocess.run([binary,"hook","trust"],cwd=repo,env=dict(os.environ,**env),capture_output=True,check=True)
    def events():
        return [json.loads(line) for line in (state / "events").read_text().splitlines()]
    def select_child():
        os.write(t.fd,b"2")
        t.expect(b"Model [")
        t.send(child_speed_model.encode())
        t.expect(b"Reasoning [")
        t.send(b"high")
        t.expect(b"Speed [")
        t.send(b"fast")
    t = Terminal(model=child_initial_model, extra_env=env, second_http=True)
    t.send(b"Delegate the credit fixture.")
    t.expect(b"Parent finished.")
    draft = b"Unsent parent draft"
    os.write(t.fd, draft)
    t.expect(draft)
    os.write(t.fd, b"\x0f")
    t.expect(b"Full transcript")
    release_child_credit.set()
    card = b"payer: Out of credits"
    t.expect(card)
    os.write(t.fd, b"2")
    t.expect(b"Model [")
    os.write(t.fd, b"\x1b")
    t.expect(card)
    assert child_credit_turns == [child_initial_model]
    for block, expected in [("effort", ["effort"]), ("fast_mode", ["effort","fast_mode"]),
                            ("PreModelSwitch", ["effort","fast_mode","PreModelSwitch"])]:
        (state / "events").write_text("")
        (state / "block").write_text(block)
        select_child()
        t.expect(b"credit-choice-locked")
        t.expect(card)
        assert [row.get("key",row["hook_event_name"]) for row in events()] == expected
        assert child_credit_turns == [child_initial_model]
    (state / "block").unlink()
    (state / "hold").touch()
    select_child()
    t.wait_for(lambda: (state / "entered").exists(), "child hook started")
    t.expect(b"Checking hooks for the model change")
    os.write(t.fd,b"x")
    draft += b"x"
    t.expect(draft)
    os.write(t.fd,b"\x1b")
    t.expect(b"esc again to interrupt")
    os.write(t.fd,b"\x1b")
    t.expect(b"The model change was cancelled.")
    t.expect(card)
    assert child_credit_turns == [child_initial_model]
    (state / "hold").unlink()
    (state / "events").write_text("")
    os.write(t.fd, b"2")
    t.expect(b"Model [")
    t.send(child_speed_model.encode())
    t.expect(b"Reasoning [")
    t.send(b"high")
    t.expect(b"Speed [")
    os.write(t.fd, b"\x1b[D")
    t.expect(b"Reasoning [")
    os.write(t.fd, b"\r")
    t.expect(b"Speed [")
    assert child_credit_turns == [child_initial_model]
    t.send(b"fast")
    t.expect(f"payer continues with {child_speed_model} (effort: high, speed: fast)".encode())
    t.expect(b"Running the model switch hooks")
    t.wait_for(lambda:len(child_credit_turns)==2, "the child resends while the post-switch hook runs")
    (state / "post-release").touch()
    t.expect(b"Hook credit-post: child model switch observed")
    assert [row.get("key",row["hook_event_name"]) for row in events()] == ["effort","fast_mode","PreModelSwitch","PostModelSwitch"]
    assert len({row["session_id"] for row in events()}) == 1
    assert all(row["fx_surface"]=="subagent" for row in events())
    t.expect(draft)
    t.send(b"")
    t.expect(b"Parent finished.")
    assert child_credit_turns == [child_initial_model, child_speed_model]
    assert parent_draft_received.wait(5)
    assert set(parent_credit_models) == {child_initial_model}
    os.write(t.fd,b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd,b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
    t.expect(f"{child_speed_model} · high · ⚡︎ fast".encode())
    t.send(b"/fast off")
    t.expect(b"fast: off")
    t.send(b"/usage")
    t.expect(b"updated just now")
    t.expect(child_speed_model.encode())
    os.write(t.fd,b"sol\r")
    t.expect(b"model 1 of 1")
    t.expect(b"esc back")
    os.write(t.fd,b"\x03")
    t.expect(b"model 1 of 1")
    t.expect(b"esc back")
    os.write(t.fd,b"\x1b")
    t.expect(b"enter detail")
    os.write(t.fd,b"sol\x1b[C\t")
    t.expect(b"Usage 1  [today]  7d  month")
    os.write(t.fd,b"\x1b[Z")
    t.expect(b"Usage 1  today  7d  [month]")
    os.write(t.fd,b"\x1b")
    t.expect(b"Ctrl+X agents")
    # Ctrl+P replaces the effort query with a fresh child model search.
    t.send(b"/effort")
    t.expect(b"Effort [3/3]> ")
    os.write(t.fd,b"lo")
    t.expect(f"Effort 1  {child_speed_model}".encode())
    os.write(t.fd,b"\x10")
    t.expect(b"Choose a model for payer.")
    t.expect(b"Model [")
    t.send(b"sol")
    t.expect(f"Reasoning for {child_speed_model}".encode())
    os.write(t.fd,b"\x1b")
    t.expect(b"Ctrl+X agents")
    t.send(b"/effort")
    t.expect(b"Effort [3/3]> ")
    os.write(t.fd,b"lo")
    t.expect(f"Effort 1  {child_speed_model}".encode())
    os.write(t.fd,b"\x1b")
    t.expect(b"Ctrl+X agents")
    t.send(b"/effort")
    t.expect(b"Effort [3/3]> ")
    os.write(t.fd,b"\x1b[A\r")
    t.expect(b"Reasoning effort: low")
    t.send(b"/effort")
    t.expect(b"Effort [2/3]> ")
    os.write(t.fd,b"def\x14")
    t.expect(b"Reasoning effort: high")
    os.write(t.fd,b"keep my draft\x14")
    t.expect(b"Reasoning effort: auto")
    t.expect(child_speed_model.encode())
    t.expect(b"keep my draft")
    os.write(t.fd,b"\x14")
    t.expect(b"Reasoning effort: low")
    t.expect(b"keep my draft")
    os.write(t.fd,b"\x1b[15~")
    t.expect(b"Choose a model for payer.")
    t.expect(b"Model [")
    os.write(t.fd,b"\x1b")
    t.expect(b"keep my draft")
    for key, effort in [(b"\x1b[17~", b"high"), (b"\x1b[18~", b"low")]:
        os.write(t.fd,key)
        t.expect(b"Reasoning effort: " + effort)
        t.expect(b"keep my draft")
    before = len(child_credit_options)
    os.write(t.fd,b"\x1b[24~")
    t.expect(b"Shortcut requires provider codex.")
    os.write(t.fd,b"\x1b[23~")
    t.expect(b"Shortcut model is missing from the active catalog: absent-model")
    (state / "block").write_text("fast_mode")
    os.write(t.fd,b"\x1b[20~")
    t.expect(b"credit-choice-locked")
    (state / "block").unlink()
    t.expect(b"keep my draft")
    os.write(t.fd,b"\x1b[20~")
    t.expect(f"{child_speed_model} · high · ⚡︎ fast".encode())
    t.expect(b"keep my draft")
    os.write(t.fd,b"\x1b[21~")
    t.expect(f"{child_speed_model} · low".encode())
    t.expect(b"keep my draft")
    assert len(child_credit_options) == before
    os.write(t.fd,b"\x15")
    os.write(t.fd,b"\x1b")
    t.expect(b"gx> ")
    (repo / "child-speed.txt").write_text("Child speed probe")
    release_child_credit.clear()
    t.send(b"Deliver the post-switch context")
    t.wait_for(lambda:len(child_credit_turns)==3, "the next child turn receives the post-switch context")
    try:
        os.write(t.fd,b"\x18")
        t.expect(b"Agents 2")
        os.write(t.fd,b"\x1b[B\r")
        t.expect(b"Ctrl+X agents")
        t.send(b"/fast on")
        t.expect(b"fast: on")
        t.send(b"/effort high")
        t.expect(b"Reasoning effort: high")
        (state / "block").write_text("fast_mode")
        t.send(b"/fast off")
        t.expect(b"credit-choice-locked")
        os.write(t.fd,b"pending speed draft\x1b[19~")
        t.expect(b"credit-choice-locked")
        t.expect(b"pending speed draft")
        os.write(t.fd,b"\x15")
        (state / "block").unlink()
        os.write(t.fd,b"\x18")
        t.expect(b"Agents 2")
        os.write(t.fd,b"main\r")
        t.expect(b"gx> ")
    finally:
        release_child_credit.set()
    assert "context for payer only" not in json.dumps(child_credit_options[1][2])
    assert "context for payer only" in json.dumps(child_credit_options[2][2])
    t.expect(b"Parent finished.")
    t.wait_for(lambda: len(child_credit_followups) == 1, "the child continued after its read")
    _, tool_options, tool_prompt = child_credit_followups[0]
    assert "Child speed probe" in json.dumps(tool_prompt)
    assert not tool_options.get("gateway", {}).get("speed"), tool_options
    t.close()
    t = Terminal(True, model=child_initial_model, extra_env=env, second_http=True)
    release_child_credit.clear()
    t.send(b"Reopen the saved payer")
    t.wait_for(lambda: len(child_credit_turns) == 4, "the resumed child uses its saved model options")
    assert child_credit_turns[-1] == child_speed_model
    assert "context for payer only" not in json.dumps(child_credit_options[3][2])
    effort, options, prompt = child_credit_options[2]
    assert effort == "low" or any(part.get("providerOptions", {}).get("openai", {}).get("reasoningEffortUpdate") == "low"
                                  for part in prompt), (effort, prompt)
    assert not child_credit_options[2][1].get("gateway", {}).get("speed"), child_credit_options[2][1]
    for effort, options, _ in [child_credit_options[1], child_credit_options[3]]:
        assert effort == "high" and options["gateway"]["speed"] == "fast", (effort, options)
    try:
        os.write(t.fd,b"\x18")
        t.expect(b"Agents 2")
        os.write(t.fd,b"\x1b[B\r")
        t.expect(b"Ctrl+X agents")
        t.expect(f"{child_speed_model} · high · ⚡︎ fast".encode())
        t.send(b"/ultrafast on")
        t.expect(b"ultrafast: on")
        t.expect(f"{child_speed_model} · high · ⚡︎ ultrafast".encode())
        os.write(t.fd,b"\x18")
        t.expect(b"Agents 2")
        os.write(t.fd,b"main\r")
        t.expect(b"gx> ")
    finally:
        release_child_credit.set()
    t.expect(card)
    os.write(t.fd, b"2")
    t.expect(b"Model [")
    os.write(t.fd, b"\r")
    t.expect(b"Reasoning [")
    t.expect("⚡︎ ultrafast".encode())
    os.write(t.fd,b"\r")
    t.expect(b"Speed [")
    os.write(t.fd,b"\x1b[D")
    t.expect(b"Reasoning [")
    t.expect("⚡︎ ultrafast".encode())
    t.send(b"low")
    t.expect(b"Speed [")
    t.send(b"ultrafast")
    t.expect(f"payer continues with {child_speed_model} (effort: low, speed: ultrafast)".encode())
    t.wait_for(lambda: len(child_credit_options) == 5, "the child retries at ultrafast speed")
    effort, options, prompt = child_credit_options[-1]
    assert options["openai"]["serviceTier"] == "ultrafast" and options["gateway"]["only"] == ["openai"]
    assert effort == "high" and any(part.get("providerOptions", {}).get("openai", {}).get("reasoningEffortUpdate") == "low"
                                    for part in prompt), (effort, prompt)
    assert all(not effort and not opts.get("gateway", {}).get("speed") and not opts.get("openai", {}).get("serviceTier")
               for effort,opts in parent_credit_options)
    (repo / "parent-read.txt").write_text("Parent finished reading.")
    t.send(b"Close the waiting payer")
    t.expect(card)
    (state / "entered").unlink()
    (state / "hold").touch()
    os.write(t.fd,b"2")
    t.expect(b"Model [")
    t.send(child_initial_model.encode())
    t.wait_for(lambda:(state / "entered").exists() and (state / "entered").stat().st_size>0, "close during the pre-switch check")
    t.wait_for(lambda:(state / "parent-busy").exists(), "parent is between scheduler admissions")
    hook_pid=int((state / "entered").read_text().strip())
    os.write(t.fd,b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd,b"\x1b[B")
    t.expect(b"Delete close")
    os.write(t.fd,b"\x1b[3~")
    t.expect(b"Press Delete again")
    os.write(t.fd,b"\x1b[3~")
    t.expect("› main".encode())
    os.kill(hook_pid,0)
    (state / "parent-release").touch()
    t.expect(b"The model change was dropped: its agent closed while its hooks ran.")
    def hook_stopped():
        try:
            os.kill(hook_pid,0)
            return False
        except ProcessLookupError:
            return True
    t.wait_for(hook_stopped,"closed child's hook process exited")
    assert len(child_credit_turns)==6
    os.write(t.fd,b"\x1b")
    t.expect(b"\x1b[?1000l")
    t.expect(b"gx> ")
    t.close()


check_child_credit_recovery()

def check_sibling_credit_waits():
    state = tmp / "sibling-credit-waits"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"session_titles": False,"experimental":{"hooks":True}}))
    env = dict(gateway_env, GX_PROVIDER="gateway", GX_HOME=str(state), AI_GATEWAY_API_KEY="sibling-credit-fixture")
    (state / "hooks.json").write_text(json.dumps({"hooks":{"PreModelSwitch":[{"hooks":[
        {"type":"command","id":"hold-sibling-choice","command":'touch "$GX_HOME/holding"; exec sleep 30'}]}]}}))
    subprocess.run([binary,"hook","trust"],cwd=repo,env=dict(os.environ,**env),capture_output=True,check=True)
    t = Terminal(model="native-model", extra_env=env, second_http=True)
    t.send(b"Delegate two credit tasks.")
    t.wait_for(sibling_credit_started.is_set, "parent reached the Gateway before delegating")
    os.write(t.fd, b"Retained sibling draft")
    t.expect(b"Retained sibling draft")
    sibling_credit_delegate.set()
    blocked = rb"state=blocked:kind=question:id=subagent/([A-Za-z0-9_][A-Za-z0-9_-]{11}):app=gx:title=([A-Za-z0-9+/=]+):msg=([A-Za-z0-9+/=]+)"
    def blocked_records():
        return {base64.b64decode(title).decode(): ident for ident, title, msg in re.findall(blocked, t.output)
                if b"Out of credits" in base64.b64decode(msg)}
    t.wait_for(lambda: set(blocked_records()) == set(sibling_credit_attempts), "two simultaneous child credit records")
    ids = blocked_records()
    assert len(set(ids.values())) == 2
    card = re.search(rb"(asker[12]): Out of credits", t.output)
    assert card
    first = card[1].decode()
    second, = set(ids) - {first}
    os.write(t.fd,b"2")
    t.expect(b"Choose a model for "+first.encode())
    t.expect(b"Model [")
    mark=len(t.output)
    t.send(b"alternate")
    t.wait_for(lambda: (state / "holding").exists(), "first child's model hook started")
    t.wait_for(lambda: b"state=working:id=subagent/"+ids[first] in t.output[mark:], "the checked child is working")
    os.write(t.fd,b"!")
    t.expect(b"Retained sibling draft!")
    assert second.encode()+b": Out of credits" not in t.output[mark:]
    os.write(t.fd,b"\x1b")
    t.expect(b"esc again to interrupt")
    os.write(t.fd,b"\x1b")
    t.expect(b"The model change was cancelled.")
    t.expect(first.encode()+b": Out of credits")
    assert sibling_credit_attempts=={"asker1":1,"asker2":1}
    os.write(t.fd, b"1")
    t.wait_for(lambda: sibling_credit_attempts[first] == 2, "retry the first child")
    assert sibling_credit_attempts[second] == 1
    t.expect(second.encode() + b": Out of credits")
    os.write(t.fd, b"1")
    for name, ident in ids.items():
        t.wait_for(lambda: b"state=clear:id=subagent/"+ident+b"\x1b\\" in t.output, "clear the record for "+name)
    assert sibling_credit_attempts == {"asker1": 2, "asker2": 2}
    t.send(b"")
    t.wait_for(sibling_draft_received.is_set, "submit the original parent draft")
    t.expect(b"Parent answered.")
    t.send(b"Stop the child credit fixture")
    t.expect(b"stopper: Out of credits")
    t.wait_for(lambda: "stopper" in blocked_records(), "the third child waits")
    stopper = blocked_records()["stopper"]
    stop_credit_visible.set()
    t.expect(b"Stop acknowledged.")
    t.wait_for(lambda: b"state=clear:id=subagent/"+stopper+b"\x1b\\" in t.output, "clear the stopped child record")
    assert len(stop_credit_attempts) == 1
    t.close()


check_sibling_credit_waits()

def check_rejected_child():
    state = tmp / "rejected-child"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"session_titles": False}))
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="rejected-fixture")
    t = Terminal(model="native-model", extra_env=env, second_http=True)
    t.send(b"Reject my root request")
    t.expect(b"unsupported parameter")
    t.expect(b"The provider rejected this request")
    assert len(rejected_root_calls)==1
    os.write(t.fd,b"\r")
    t.expect(b"Root recovered.")
    t.expect(b"gx> ")
    assert len(rejected_root_calls)==2
    t.send(b"Reject my root request again")
    t.expect(b"Your team has restricted access")
    t.expect(b"The provider rejected this request")
    os.write(t.fd,b"\x1b")
    t.expect(b"Interrupted.")
    t.expect(b"gx> ")
    assert len(rejected_root_calls)==3
    t.send(b"Start reviewer")
    t.expect(b"Parent ready.")
    draft = b"Parent draft remains private"
    os.write(t.fd, draft)
    t.expect(draft)
    release_rejection.set()
    card = b"reviewer: The provider rejected this request"
    t.expect(card)
    t.expect(b"Open reviewer's screen")
    t.expect(b"Stop reviewer")
    os.write(t.fd, b"\x18")
    t.expect(b"Agents 2")
    t.expect(b"waiting")
    os.write(t.fd, b"\x1b")
    t.expect(card)
    os.write(t.fd, b"\x1b")
    t.expect(draft)
    assert len(rejected_child_calls) == 1
    assert all(draft.decode() not in json.dumps(prompt) for _, prompt in rejected_parent_calls)
    os.write(t.fd,b"\x15")
    t.send(b"Start reviewer again")
    t.expect(card)
    t.close(terminate=True)
    t = Terminal(True, model="native-model", extra_env=env, second_http=True)
    t.expect(card)
    assert len(rejected_child_calls)==2
    os.write(t.fd,b"\x0f")
    t.expect(b"Full transcript")
    os.write(t.fd,b"\x0f")
    t.expect(b"\x1b[?1049l")
    t.expect(card)
    os.write(t.fd,b"1\r")
    t.wait_for(lambda:len(rejected_child_calls)==3,"retry sends one child request")
    # The third request is held. Cross a terminal frame boundary before
    # releasing it so the next match belongs to the new rejection.
    os.write(t.fd,b"\x0f")
    t.expect(b"Full transcript")
    os.write(t.fd,b"\x0f")
    t.expect(b"\x1b[?1049l")
    release_rejected_retry.set()
    t.expect(card)
    os.write(t.fd,b"4")
    t.expect(b"Enter to retry")
    os.write(t.fd,b"\r")
    t.wait_for(lambda:len(rejected_child_calls)==4,"retry from the child conversation")
    t.expect(b"Enter to retry")
    os.write(t.fd,b"\x0f")
    t.expect(card)
    assert len(rejected_child_calls)==4
    os.write(t.fd,b"2")
    t.expect(card)
    assert len(rejected_child_calls)==4
    os.write(t.fd,b"3")
    t.expect(b"Model [")
    t.send(b"alternate")
    t.wait_for(lambda:len(rejected_child_calls)==5,"retry the rejected request on the selected model")
    assert rejected_child_calls[-1][0]=="alternate"
    assert all(model=="native-model" for model,_ in rejected_parent_calls)
    t.close()

    # A change from the child's own screen survives a process restart. The
    # following rejection and its retry use the newer choice on this child.
    (state / "settings.json").write_text(json.dumps({"session_titles":False,"experimental":{"hooks":True}}))
    (state / "hooks.json").write_text(json.dumps({"hooks":{"PreModelSwitch":[{"hooks":[{
        "type":"command","command":'cat >> "$GX_HOME/child-model-events"; if test -f "$GX_HOME/block-switch"; then echo child-model-denied >&2; exit 2; fi'}]}]}}))
    subprocess.run([binary,"hook","trust"],cwd=repo,env=dict(os.environ,**env),capture_output=True,check=True)
    t = Terminal(True, model="native-model", extra_env=env, second_http=True)
    t.send(b"Hold parent during model selection")
    t.wait_for(parent_model_hold.is_set,"parent request is in flight")
    os.write(t.fd,b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd,b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
    for command in ("/new", "/resume", "/fork", "/clear", "/reset"):
        t.send(command.encode())
        t.expect((command + " works on main's screen").encode())
    assert len(rejected_child_calls) == 5
    child_draft = b"Unsent reviewer draft"
    os.write(t.fd,child_draft)
    t.expect(child_draft)
    os.write(t.fd,b"\x10")
    t.expect(b"Choose a model for reviewer")
    t.expect(b"Model [")
    os.write(t.fd,b"\x1b")
    t.expect(b"Ctrl+X agents")
    t.expect(child_draft)
    assert all(child_draft.decode() not in json.dumps(prompt) for _,prompt in rejected_child_calls)
    os.write(t.fd,b"\x15")
    t.send(b"/model native-model invalid-effort")
    t.expect(b"usage: /model")
    assert len(rejected_child_calls)==5
    child_state = next(state.glob("session-files/*/agents/sessions/*/*.json"))
    (state / "block-switch").touch()
    t.send(b"/model native-model")
    t.wait_for(lambda:(state / "child-model-events").exists() and (state / "child-model-events").stat().st_size>0,
               "run the child model hook")
    # Wait for the refused command to hand back control of the child screen.
    t.expect(b"child-model-denied")
    assert json.loads(child_state.read_text())["AgentProfile"]["Model"]=="alternate"
    (state / "block-switch").unlink()
    t.send(b"/model native-model")
    t.wait_for(lambda:json.loads(child_state.read_text())["AgentProfile"]["Model"]=="native-model",
               "save the idle child's model")
    assert len(rejected_child_calls)==5
    assert not release_parent_model.is_set()
    t.expect(b"Model: native-model")
    os.write(t.fd,b"\x10")
    t.expect(b"Model [")
    release_parent_model.set()
    t.expect(b"Parent ready.")
    t.expect(b"Model [")
    t.send(b"native-model")
    t.expect(b"Ctrl+X agents")
    os.write(t.fd,b"\x0f")
    t.expect(b"gx> ")
    t.close()
    t = Terminal(True, model="native-model", extra_env=env, second_http=True)
    release_rejected_retry.clear()
    t.send(b"Start reviewer after the model change")
    t.expect(card)
    os.write(t.fd,b"1")
    t.wait_for(lambda:len(rejected_child_calls)==7,"retry keeps the child's saved model")
    # The recovery card can redraw while its first request settles. Hold the
    # retry and leave/reenter the transcript before waiting for its new card.
    os.write(t.fd,b"\x0f")
    t.expect(b"Full transcript")
    os.write(t.fd,b"\x0f")
    t.expect(b"\x1b[?1049l")
    release_rejected_retry.set()
    t.expect(card)
    assert [m for m,_ in rejected_child_calls[5:7]]==["native-model","native-model"]
    os.write(t.fd,b"4")
    t.expect(b"Enter to retry")
    t.send(b"/model alternate")
    t.wait_for(lambda:len(rejected_child_calls)==8,"child screen changes model and continues its wait")
    assert rejected_child_calls[-1][0]=="alternate"
    assert all("/model " not in json.dumps(prompt) for _,prompt in rejected_child_calls)
    assert all(model=="native-model" for model,_ in rejected_parent_calls)
    # The provider records the retry before sending its reply. Finish the
    # child turn before returning to the parent and restarting the process.
    t.expect(b"Reviewer recovered.")
    root_state, = state.glob("sessions/*/*.json")
    def reviewer_retry_finished():
        child = json.loads(child_state.read_text())
        parent = json.loads(root_state.read_text())
        return (not child.get("TurnRunning") and not parent.get("ChildTasks")
                and not parent.get("TurnRunning"))
    t.wait_for(reviewer_retry_finished, "child retry and parent report settled")
    os.write(t.fd,b"\x0f")
    t.expect(b"gx> ")
    # This is a process-restart check. The parent can still be rendering its
    # report, so end the process through the normal termination signal.
    t.close(terminate=True)

    # Keep the picker open while the parent delegates new work to its target.
    # Confirming the stale choice must leave the live request and profile alone.
    release_parent_model.clear()
    parent_model_hold.clear()
    t = Terminal(True, model="native-model", extra_env=env, second_http=True)
    t.send(b"Start reviewer: Hold parent during model selection")
    t.wait_for(parent_model_hold.is_set, "parent has not delegated yet")
    os.write(t.fd,b"\x18")
    t.expect(b"Agents 2")
    os.write(t.fd,b"\x1b[B\r")
    t.expect(b"Ctrl+X agents")
    t.send(b"/model")
    t.expect(b"Model [")
    try:
        release_parent_model.set()
        t.wait_for(reviewer_started_during_pick.is_set, "parent starts its child with the picker open")
        t.send(b"native-model")
        t.expect(b"This child is working")
        assert json.loads(child_state.read_text())["AgentProfile"]["Model"]=="alternate"
        assert rejected_child_calls[-1][0]=="alternate"
    finally:
        release_parent_model.set()
        release_reviewer_model.set()
    os.write(t.fd,b"\x0f")
    t.expect(b"gx> ")
    t.close()

    env["GX_HOME"] = str(tmp / "rejected-close")
    Path(env["GX_HOME"]).mkdir()
    (Path(env["GX_HOME"]) / "settings.json").write_text('{"session_titles":false}')
    t = Terminal(model="native-model", extra_env=env, second_http=True)
    t.send(b"Start reviewer")
    t.expect(card)
    os.write(t.fd,b"5")
    t.expect(b"gx> ")
    t.send(b"/agents")
    t.expect(b"Agents 1")
    os.write(t.fd,b"\x1b")
    t.expect(b"gx> ")
    assert len(rejected_child_calls)==10
    reply_to_rejection.set()
    t.send(b"Start reviewer with feedback")
    t.wait_for(lambda:len(rejected_child_calls)==13,"parent feedback follows the retried request")
    assert rejected_child_calls[10] == rejected_child_calls[11]
    assert "revise the request" in json.dumps(rejected_child_calls[-1][1][-1])
    t.wait_for(lambda: any("Completed the follow-up." in json.dumps(p[-1]) for _,p in rejected_parent_calls),
               "parent received the follow-up result")
    t.close()

    reply_to_rejection.clear()
    state = tmp / "rejected-login"
    state.mkdir()
    env.update(GX_HOME=str(state), AI_GATEWAY_API_KEY="", GX_OAUTH_CLIENT_ID="gx-fixture",
               GX_TEST_OAUTH_ISSUER_URL=gateway_env["GX_GATEWAY_BASE_URL"])
    (state / "settings.json").write_text('{"session_titles":false}')
    login = state / "vercel-auth.json"
    login.write_text(json.dumps(dict(login_id="a"*32, issuer=env["GX_TEST_OAUTH_ISSUER_URL"],
                                    client_id="gx-fixture", access_token="rejected-fixture",
                                    expires_at=int(time.time())+3600)))
    login.chmod(0o600)
    rejection_login.set()
    try:
        t = Terminal(model="native-model", extra_env=env, second_http=True)
        t.send(b"Start reviewer sign-in")
        t.expect(card)
        os.write(t.fd,b"2")
        t.expect(b"verify code ABCD-EFGH")
        t.expect(b"Choose a Vercel team")
        os.write(t.fd,b"2")
        t.wait_for(lambda:len(rejected_child_calls)==15,"fresh login continues the waiting child")
        assert json.loads(login.read_text())["team_id"] == "team_two"
        t.expect(b"Parent ready.")
        t.send(b"Start reviewer with oversized input")
        t.expect(b"reviewer: Still too long after compacting")
        t.expect(b"Open reviewer's screen")
        assert len(oversized_child_requests) == 2
        assert "compacted_conversation" in json.dumps(oversized_child_requests[1])
        t.close(terminate=True)
        t = Terminal(True, model="native-model", extra_env=env, second_http=True)
        t.expect(b"reviewer: Still too long after compacting")
        assert len(oversized_child_requests) == 2
        os.write(t.fd, b"3")
        t.expect(b"Enter to retry")
        os.write(t.fd, b"\r")
        t.wait_for(lambda: len(oversized_child_requests) == 3, "user retries the compacted child request")
        t.expect(b"Oversized request recovered.")
        os.write(t.fd, b"\x1b")
        t.expect(b"gx> ")
        t.send(b"Check the oversized root request")
        t.expect(b"Still too long after compacting")
        os.write(t.fd, b"\x1b")
        t.expect(b"Interrupted.")
        assert len(oversized_root_requests) == 2
        t.send(b"Start reviewer with a filtered reply")
        card = b"reviewer: Blocked by the content filter"
        t.expect(card)
        t.expect(b"[2] Open reviewer's screen")
        t.expect(b"[3] Stop reviewer")
        assert len(filtered_child_requests) == 4
        t.close(terminate=True)
        t = Terminal(True, model="native-model", extra_env=env, second_http=True)
        t.expect(card)
        os.write(t.fd, b"2")
        t.expect(b"Blocked by the content filter")
        t.expect(b"Enter to retry")
        assert len(filtered_child_requests) == 4
        os.write(t.fd, b"\x10\r")
        t.expect(b"Filtered child recovered.")
        assert len(filtered_child_requests) == 5
        os.write(t.fd, b"\x1b")
        t.expect(b"gx> ")
        t.close()
    finally:
        rejection_login.clear()

check_rejected_child()

# fx tui-host-switch S5e. A child's rejection card owns picker keys while
# the slash menu remains open behind it on main.
def check_child_card_over_slash_menu():
    state = tmp / "rejection-slash-menu"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"session_titles": False}))
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="rejected-fixture")
    release_rejection.clear()
    before = len(rejected_child_calls)
    t = Terminal(model="native-model", extra_env=env, second_http=True)
    try:
        t.send(b"Start reviewer")
        t.expect(b"Parent ready.")
        os.write(t.fd,b"/")
        t.expect("❯ /help".encode())
        release_rejection.set()
        t.expect(b"reviewer: The provider rejected this request")
        t.expect(b"[5] Stop reviewer")
        os.write(t.fd,b"\x0b\x0b\x0a\x0b\x1b[106;5u")
        os.write(t.fd,b"5")
        t.expect(b"gx> /")
        os.write(t.fd,b"\t")
        t.expect(b"gx> /help")
        assert len(rejected_child_calls) == before + 1
    finally:
        release_rejection.set()
        t.close(terminate=True)

check_child_card_over_slash_menu()

# fx tui-usage. Another terminal rotates the login during the first report.
def check_usage_rotation():
    state = tmp / "usage-rotation"
    state.mkdir()
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="",
               GX_TEST_OAUTH_ISSUER_URL=gateway_env["GX_GATEWAY_BASE_URL"])
    login = state / "vercel-auth.json"
    login.write_text(json.dumps(dict(login_id="b"*32, issuer=env["GX_TEST_OAUTH_ISSUER_URL"],
        client_id="gx-fixture", access_token="signin-usage-launch", expires_at=int(time.time())+3600, team_id="team_one")))
    login.chmod(0o600)
    t = Terminal(model="native-model", extra_env=env, second_http=True)
    try:
        t.send(b"/usage")
        t.expect(b"team_one (gx login)")
        t.expect(b"updated just now")
        t.expect(b"rotated/model")
        assert rotating_usage_tokens[0] == "Bearer signin-usage-launch"
        assert len(rotating_usage_tokens) in (4,5)
        assert set(rotating_usage_tokens[1:]) == {"Bearer signin-usage-rotated"}
    finally:
        t.close(terminate=True)

check_usage_rotation()

def check_gateway_signin_recovery():
    for refresh in ("signin-valid", "signin-invalid"):
        state = tmp / refresh
        state.mkdir()
        (state / "settings.json").write_text('{"session_titles":false}')
        env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="", VERCEL_OIDC_TOKEN="",
                   GX_TEST_OAUTH_ISSUER_URL=gateway_env["GX_GATEWAY_BASE_URL"])
        def save_login(token, team, login_id):
            record = dict(login_id=login_id * 32, issuer=env["GX_TEST_OAUTH_ISSUER_URL"], client_id="gx-fixture",
                          access_token=token, refresh_token=refresh, expires_at=int(time.time())+3600, team_id=team)
            pending = state / "new-login"
            pending.write_text(json.dumps(record))
            pending.chmod(0o600)
            pending.replace(state / "vercel-auth.json")
        save_login("signin-refused","team_one","a")
        signin_requests.clear()
        signin_refreshes.clear()
        t = Terminal(model="native-model", extra_env=env)
        t.send(b"Recover this saved login.")
        if refresh == "signin-invalid":
            t.expect(b"Sign-in expired")
            t.expect(b"[2] Sign in")
            assert len(signin_requests) == 1 and signin_refreshes == [refresh]
            assert b"signin-refused" not in t.output
            t.close(terminate=True)
            t = Terminal(True, model="native-model", extra_env=env)
            t.expect(b"[2] Sign in")
            assert len(signin_requests) == 1
            save_login("signin-another","team_two","b")
        t.expect(b"Answered after sign-in.")
        t.close()
        assert signin_refreshes == [refresh]
        expected = ("signin-refreshed","team_one") if refresh == "signin-valid" else ("signin-another","team_two")
        assert [(token,team) for token,team,_ in signin_requests] == [("signin-refused","team_one"), expected]
        assert all(any(m["role"] == "user" and "Recover this saved login." in json.dumps(m["content"]) for m in prompt) for _,_,prompt in signin_requests)
        assert b"signin-refused" not in t.output

check_gateway_signin_recovery()

def check_codex_signin_recovery():
    state = tmp / "codex-signin-recovery"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(GX_HOME=str(state), GX_PROVIDER="codex", GX_BASE_URL="", GX_API_KEY="",
               GX_FIXTURE_SUBSCRIPTION_URL=gateway_env["GX_GATEWAY_BASE_URL"])

    def save_login(token, account):
        pending = state / "new-login"
        pending.write_text(json.dumps(dict(access_token=token, refresh_token="codex-test-refresh",
                                           account_id=account, expires_at="2099-01-01T00:00:00Z")))
        pending.chmod(0o600)
        pending.replace(state / "codex-auth.json")

    save_login("first-login", "first-account")
    t = Terminal(extra_env=env, second_http=True)
    t.send(b"Recover my Codex turn.")
    t.expect(b"waiting for Codex sign-in")
    assert len(codex_signin_requests) == 2
    assert codex_signin_requests[0] == ("Bearer first-login", "first-account")
    assert codex_signin_requests[1][0].startswith("Bearer fixture.")
    t.close(terminate=True)
    t = Terminal(True, extra_env=env, second_http=True)
    t.expect(b"waiting for Codex sign-in")
    assert len(codex_signin_requests) == 2
    save_login("unrelated", "second-account")
    os.write(t.fd, b"\r")
    metadata = next((state / "sessions").glob("*/*.json"))
    def waiting_after_retry():
        retry = json.loads(metadata.read_text()).get("RequestRetry") or {}
        return retry.get("Attempt") == 2 and retry.get("SignInProvider") == "codex"
    t.wait_for(waiting_after_retry, "manual retry still needs the original Codex account")
    t.expect(b"waiting for Codex sign-in")
    assert len(codex_signin_requests) == 2
    save_login("replacement", "first-account")
    t.expect(b"Codex turn resumed.")
    t.close()
    assert codex_signin_requests[2:] == [("Bearer replacement", "first-account")]

check_codex_signin_recovery()

def check_grok_signin_recovery():
    for refresh in ("grok-valid", "grok-revoked"):
        state = tmp / refresh
        state.mkdir()
        (state / "settings.json").write_text('{"session_titles":false}')
        env = dict(GX_HOME=str(state), GX_PROVIDER="grok", GX_BASE_URL="", GX_API_KEY="",
                   GX_FIXTURE_SUBSCRIPTION_URL=gateway_env["GX_GATEWAY_BASE_URL"])

        def save_login(token, account):
            pending = state / "new-login"
            pending.write_text(json.dumps(dict(version=1, access_token=token, refresh_token=refresh,
                                               account_id=account, expires_at_ms=int(time.time()+3600)*1000)))
            pending.chmod(0o600)
            pending.replace(state / "grok-auth.json")

        grok_signin_requests.clear()
        grok_signin_refreshes.clear()
        save_login("first-login", "first-account")
        t = Terminal(extra_env=env, second_http=True)
        t.send(b"Recover my Grok turn.")
        t.expect(b"waiting for Grok sign-in")
        expected = [("Bearer first-login", "first-account")]
        if refresh == "grok-valid":
            expected.append(("Bearer refreshed-login", "first-account"))
        else:
            assert not (state / "grok-auth.json").exists()
        assert grok_signin_requests == expected
        assert grok_signin_refreshes == [refresh]
        t.close(terminate=True)
        t = Terminal(True, extra_env=env, second_http=True)
        t.expect(b"waiting for Grok sign-in")
        assert grok_signin_requests == expected
        save_login("replacement", "first-account")
        t.expect(b"Grok turn resumed.")
        t.close()
        assert grok_signin_requests == expected + [("Bearer replacement", "first-account")]
        assert grok_signin_refreshes == [refresh]

check_grok_signin_recovery()

def check_repeated_child_rejection():
    state = tmp / "repeated-child-rejection"
    state.mkdir()
    (state / "settings.json").write_text('{"session_titles":false}')
    env = dict(gateway_env, GX_HOME=str(state), GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="repeat-wait")
    def launch(resume=False):
        return Terminal(resume, model="native-model", extra_env=env, second_http=True)
    t = launch()
    t.send(b"Start repeat reviewer")
    t.wait_for(repeat_wait_feedback.is_set, "parent queued a message after the second rejection")
    assert len(repeat_wait_calls) == 2
    assert repeat_wait_calls[0] == repeat_wait_calls[1]
    t.close(terminate=True)
    t = launch(True)
    t.expect(b"reviewer: The provider rejected this request")
    assert len(repeat_wait_calls) == 2
    os.write(t.fd, b"4")
    t.expect(b"Enter to retry")
    os.write(t.fd, b"\r")
    t.expect(b"Repeated rejection recovered.")
    t.wait_for(lambda: len(repeat_wait_calls) == 4, "queued feedback delivered after the user retry")
    assert "First parent retry note" not in json.dumps(repeat_wait_calls[2])
    feedback = json.dumps(repeat_wait_calls[3][-1])
    assert feedback.index("First parent retry note") < feedback.index("Second parent retry note")
    t.close(terminate=True)

check_repeated_child_rejection()

def check_scheduled_checkpoint():
    state = tmp / "scheduled-checkpoint"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"session_titles": False}))
    env = dict(gateway_env, GX_PROVIDER="gateway", GX_HOME=str(state), AI_GATEWAY_API_KEY="checkpoint-fixture")
    t = Terminal(model="openai/gpt-6.1-sol", extra_env=env)
    t.send(b"/compact")
    t.expect(b"No context to compact.")
    t.expect(b"gx> ")
    os.write(t.fd, b"\x1b")
    t.expect(b"gx> ")
    assert not checkpoint_requests
    t.send(b"/effort high")
    t.expect(b"Reasoning effort: high")
    exchange(t, "Remember checkpoint turn 1.")
    t.send(b"/effort low")
    t.expect(b"Reasoning effort: low")
    for n in range(2, 6):
        exchange(t, f"Remember checkpoint turn {n}.")
    def schedule():
        t.send(b"/compact")
        t.expect(b"Context will be compacted before your next message.")
        t.expect(b"gx> ")
    schedule()
    schedule()
    assert len(checkpoint_requests) == 5 and t.output.count(b"Compaction can drop the saved thinking") == 1
    os.write(t.fd, b"\x1b")
    t.expect(b"Compaction cancelled. Try /compact again when ready.")
    t.expect(b"gx> ")
    exchange(t, "Remember checkpoint turn 6.")
    assert len(checkpoint_requests) == 6
    schedule()
    exchange(t, "Remember checkpoint turn 7.")
    assert len(checkpoint_requests) == 8
    block, turn = checkpoint_requests[-2:]
    assert block["providerOptions"]["openai"]["compactionTrigger"]
    assert "checkpoint turn 3." in json.dumps(block["prompt"]) and "checkpoint turn 4." not in json.dumps(block["prompt"])
    assert "scheduled-cmp" in json.dumps(turn["prompt"]) and "checkpoint turn 7." in json.dumps(turn["prompt"])
    t.close(terminate=True)
    t = Terminal(resume=True, model="openai/gpt-6.1-sol", extra_env=env)
    exchange(t, "Remember checkpoint turn 8.")
    resumed = checkpoint_requests[-1]
    def effort_updates(req):
        return [(m["providerOptions"]["openai"]["reasoningEffortUpdate"], req["prompt"][i+1]["content"][0]["text"].split("\n", 1)[0])
                for i, m in enumerate(req["prompt"]) if "reasoningEffortUpdate" in m.get("providerOptions", {}).get("openai", {})]
    assert all(req.get("reasoning") == "high" for req in checkpoint_requests)
    assert effort_updates(block) == [("low", "Remember checkpoint turn 2.")]
    assert effort_updates(turn) == effort_updates(resumed) == [("low", "Remember checkpoint turn 7.")]
    def switch(model):
        level = " low" if model == "openai/gpt-6.1-sol" else ""
        t.send(("/model " + model + level).encode())
        t.expect(("Model: " + model).encode())
        t.expect(b"gx> ")
    claude = "anthropic/claude-fable-5.2"
    switch(claude)
    exchange(t, "Remember checkpoint turn 9.")
    switched = checkpoint_requests[-1]["prompt"]
    cached_system = [m["content"] for m in switched if m.get("providerOptions", {}).get("anthropic", {}).get("cacheControl") == {"type":"ephemeral"}]
    assert cached_system and all("model: openai/gpt-6.1-sol" not in text for text in cached_system)
    assert any("model: openai/gpt-6.1-sol" in m["content"] for m in switched if m["role"] == "system" and "providerOptions" not in m)
    assert switched[-1]["role"] == "user"
    switched_text = switched[-1]["content"][0]["text"]
    assert switched_text.startswith("Remember checkpoint turn 9.\n\n<fx-context-update>") and f"model: {claude}" in switched_text
    exchange(t, "Remember checkpoint turn 10.")
    assert "checkpoint-sig" in json.dumps(checkpoint_requests[-1]["prompt"])
    switch("openai/gpt-6.1-sol")
    schedule()
    exchange(t, "Remember checkpoint turn 11.")
    assert checkpoint_requests[-2]["providerOptions"]["openai"]["compactionTrigger"]
    t.close(terminate=True)
    t = Terminal(resume=True, model=claude, extra_env=env)
    switch(claude)
    exchange(t, "Remember checkpoint turn 12.")
    tail = [m for m in checkpoint_requests[-1]["prompt"] if m["role"] != "system"]
    assert tail[0]["role"] == "user" and "<compacted_conversation>" in json.dumps(tail[0])
    assert "checkpoint turn 10." in json.dumps(tail[1:])
    assert "checkpoint-sig" not in json.dumps(tail) and "scheduled-cmp" not in json.dumps(tail)
    exchange(t, "Remember checkpoint turn 13.")
    assert "checkpoint-sig" in json.dumps(checkpoint_requests[-1]["prompt"])
    schedule()
    before = len(checkpoint_requests)
    exchange(t, "Remember checkpoint turn 14.")
    requests_after_switch = checkpoint_requests[before:]
    assert any("compaction" in r.get("providerOptions", {}).get("anthropic", {}) for r in requests_after_switch)
    local_prompt = requests_after_switch[-1]["prompt"]
    local_context = "\n".join(m["content"] for m in local_prompt if m["role"] == "system")
    assert f"model: {claude}" in local_context and "model: openai/gpt-6.1-sol" not in local_context
    handoff = next(m for m in local_prompt if m["role"] != "system")
    assert handoff["role"] == "user" and "<compacted_conversation>" in json.dumps(handoff)
    assert "scheduled-cmp" not in json.dumps(local_prompt) and "checkpoint-sig" not in json.dumps(local_prompt)
    exchange(t, "Remember checkpoint turn 15.")
    assert checkpoint_requests[-1]["prompt"][:len(local_prompt)] == local_prompt
    t.close(terminate=True)

    checkout = tmp / "branch-context"
    subprocess.run(["git", "init", "-q", "-b", "main", checkout], check=True)
    t = Terminal(model="openai/gpt-6.1-sol", workdir=checkout, extra_env=env, flags=("--full-access",))
    exchange(t, "Switch to the context-test branch.")
    after_tool = checkpoint_requests[-1]["prompt"]
    assert any("git_branch: main" in m["content"] for m in after_tool if m["role"] == "system")
    assert after_tool[-1]["role"] == "tool"
    assert "git_branch: context-test" in after_tool[-1]["content"][0]["output"]["value"]
    t.close(terminate=True)
    t = Terminal(resume=True, model="openai/gpt-6.1-sol", workdir=checkout, extra_env=env, flags=("--full-access",))
    exchange(t, "Which branch is checked out?")
    assert checkpoint_requests[-1]["prompt"][:len(after_tool)] == after_tool
    t.close(terminate=True)

check_scheduled_checkpoint()
def check_idle_cache_warming():
    state = tmp / "warming"
    state.mkdir()
    (state / "settings.json").write_text(json.dumps({"session_titles": False}))
    trace = state / "warming.log"
    env = dict(gateway_env, GX_PROVIDER="gateway", GX_HOME=str(state), AI_GATEWAY_API_KEY="warming-fixture",
               GX_TEST_CACHE_WARMING_TTL_MS="1500", GX_TRACE_LOG=str(trace), GX_TRACE_SCOPES="cache_warming")
    t = Terminal(model="anthropic/claude-fable-5.2", extra_env=env)
    exchange(t, "Keep this conversation warm.")
    t.wait_for(lambda: trace.exists() and "event=stopped reason=missed" in trace.read_text(), "idle ping completed")
    (real, session_id), (ping, ping_session) = warming_requests
    assert session_id and ping_session == session_id and real["maxOutputTokens"] == 64000
    assert ping == dict(real, maxOutputTokens=1)
    exchange(t, "Continue after the idle ping.")
    t.close()
    assert len(warming_requests) == 3
    saved, = (state / "sessions").glob("*/" + session_id + ".json")
    assert json.loads(saved.read_text())["ImportedUsage"] == {
        "input_tokens": 99, "output_tokens": 1, "cache_read_tokens": 0, "cache_write_tokens": 92}

    (state / "settings.json").write_text(json.dumps({"session_titles": False, "cache_warming": False}))
    armed = trace.read_text().count("event=armed")
    t = Terminal(resume=True, model="anthropic/claude-fable-5.2", extra_env=env)
    exchange(t, "Continue with warming disabled.")
    time.sleep(1.7)
    t.close()
    assert len(warming_requests) == 4 and trace.read_text().count("event=armed") == armed

check_idle_cache_warming()

search_state = tmp / "gateway-search-state"
search_state.mkdir()
(search_state / "settings.json").write_text(json.dumps({"session_titles": False}))
search_env = dict(gateway_env, GX_PROVIDER="gateway", AI_GATEWAY_API_KEY="search-fixture", GX_HOME=str(search_state))
def check_editor_gateway_search():
    with editor_process(repo, search_state, server.server_port if server else 80,
                        provider="gateway", model="native-model", extra_env=search_env) as (_, send, receive):
        send("session/new", {"cwd": str(repo)}, 2)
        sid = receive(2)[0]["result"]["sessionId"]
        send("session/prompt", {"sessionId": sid, "prompt": [{"type":"text", "text":"Receive preliminary search results."}]}, 3)
        reply, updates = receive(3)
        assert reply["result"]["stopReason"] == "end_turn", reply
        cards = [u for u in updates if u.get("toolCallId") == "direct_search"]
        assert cards == [
            {"sessionUpdate":"tool_call", "toolCallId":"direct_search", "status":"pending", "kind":"search", "name":"web_search",
             "title":"Searching web", "rawInput":{}, "_meta":{"fx":{"toolCall":{"internal":False}}}},
            {"sessionUpdate":"tool_call_update", "toolCallId":"direct_search", "status":"completed",
             "content":[{"type":"content","content":{"type":"text","text":"Web search completed"}}]},
        ], cards
        assert len(hosted_search_requests) == 2 and "https://example.com/release" in json.dumps(updates), updates
        assert "PRELIMINARY_ONLY" not in json.dumps(updates)
    hosted_search_requests.clear()

check_editor_gateway_search()
def check_search_admission():
    t = Terminal(model="native-model", extra_env=search_env, flags=("ask","--auto","--json","--no-save","Receive preliminary search results."),first_output=b"Searching web")
    t.expect(b"https://example.com/release")
    t.close(finished=True)
    assert len(hosted_search_requests)==2
    expected_tools = ["read_file", "glob_files", "grep_files", "edit_file", "write_file", "shell",
                      "toolbox", "ask_user_question", "web_fetch", "exa_search", "read_tool_result", "vision"]
    for request in hosted_search_requests:
        assert [tool["name"] for tool in request["tools"]] == expected_tools
        assert request["prompt"][1]["role"] == "system"
        assert request["prompt"][1]["content"].startswith("Use the web search tool for current public information")
    prompt=json.dumps(hosted_search_requests[-1]["prompt"])
    assert "https://example.com/release" in prompt and "PRELIMINARY_ONLY" not in prompt
    hosted_search_requests.clear()
    t=Terminal(model="native-model",extra_env=search_env,flags=("--tool-placement","web_search=toolbox"))
    t.send(b"Use conflicting domain filters.")
    t.expect(b"See ")
    t.close()
    assert len(hosted_search_requests)==2
    assert "web_search accepts only one non-empty domain filter" in json.dumps(hosted_search_requests[-1]["prompt"])
    hosted_search_requests.clear()
    t=Terminal(model="native-model",extra_env=search_env,flags=("-mode","full-access"))
    t.send(b"Receive a duplicate write batch.")
    t.expect(b"See ")
    t.close()
    assert len(hosted_search_requests)==2
    assert (repo / "duplicate-side-effect.txt").read_text()=="duplicate"
    assert (repo / "second-side-effect.txt").read_text()=="second"
    messages=hosted_search_requests[-1]["prompt"]
    calls=[p["toolCallId"] for m in messages if m["role"]=="assistant" for p in m["content"] if p["type"]=="tool-call"]
    results=[p["toolCallId"] for m in messages if m["role"]=="tool" for p in m["content"] if p["type"]=="tool-result"]
    assert calls==results==["duplicate","gx_call_1"], (calls,results)
    signatures=[p["providerOptions"]["vertex"]["thoughtSignature"] for m in messages if m["role"]=="assistant"
                for p in m["content"] if p["type"]=="tool-call"]
    assert signatures==["first","second"], signatures
    hosted_search_requests.clear()

def check_gateway_message_resume():
    t=Terminal(model="native-model",extra_env=search_env,flags=("ask","--auto","--json","Show two provider messages."),first_output=b"Checking sources.")
    t.close(finished=True)
    result=json.loads(t.output[t.output.index(b"{"):])
    assert result["output"]=="Checking sources.\n\nFound the answer.", result["output"]
    assert b"private-replay" not in t.output
    saved=json.loads(subprocess.check_output([binary,"session",result["session_id"],"--json"],cwd=repo,
                                             env={**os.environ, **search_env}))
    assert "model_calls" not in saved["history"][0].get("execution", {})
    call,=journal_calls(search_state,result["session_id"])[0]
    assert call["generation_id"]=="gen_01ARZ3NDEKTSV4RRFFQ69G5FAV", call
    t=Terminal(model="native-model",extra_env=search_env,flags=("ask","--auto","--json","--resume",result["session_id"],"Recall the provider messages."),first_output=b"release notes")
    t.close(finished=True)
    assert len(hosted_search_requests)==2 and b"private-replay" not in t.output
    parts=next(msg["content"] for msg in hosted_search_requests[1]["prompt"] if msg["role"]=="assistant")
    assert [p["type"] for p in parts]==["text","reasoning","text"], parts
    assert [p["text"] for p in parts if p["type"]=="text"]==["Checking sources.","Found the answer."]
    assert parts[1]["providerOptions"]["anthropic"]=={"id":"private-replay-id","signature":"private-replay-signature"}
    hosted_search_requests.clear()

check_gateway_message_resume()
check_search_admission()
t = Terminal(model="native-model", extra_env=search_env, flags=("ask", "--auto", "--json", "Find the release notes."),
             first_output=b"Searching web")
t.expect(b"https://example.com/release")
t.close(finished=True)
assert len(hosted_search_requests) == 2
for request in hosted_search_requests:
    assert [tool["id"] for tool in request["tools"] if tool["type"] == "provider"] == ["gateway.exa_search"]
assert "https://example.com/release" in json.dumps(hosted_search_requests[-1]["prompt"])
assert re.search(rb'"tool_calls"\s*:\s*\[\]', t.output)
hosted_search_requests.clear()
t = Terminal(model="native-model", extra_env=search_env)
t.send(b"Find the release notes.")
t.expect(b"Searching GitHub for release notes")
t.expect(b"Searched GitHub for release notes")
t.expect(b"See ")
t.close()
assert len(hosted_search_requests) == 2
t = Terminal(model="native-model", extra_env=search_env, resume=True, first_output=b"Searched GitHub for release notes")
t.expect(b"See ")
t.close()
assert len(hosted_search_requests) == 2
hosted_search_requests.clear()
t = Terminal(model="native-model", extra_env=search_env, flags=("--tool-placement", "web_search=toolbox"))
t.send(b"Search from the toolbox.")
t.expect(b"Couldn't search fixture releases")
t.expect(b"See ")
t.close()
assert len(hosted_search_requests) == 2
assert "no local runtime" in json.dumps(hosted_search_requests[-1]["prompt"])
t = Terminal(model="native-model", extra_env=search_env, resume=True, first_output=b"Couldn't search fixture releases")
t.expect(b"See ")
t.close()
hosted_search_requests.clear()
t = Terminal(model="native-model", extra_env=search_env)
t.send(b"Search the large fixture.")
t.expect(b"See ")
t.close()
assert len(hosted_search_requests) == 2
assert "tool_result_preview" in json.dumps(hosted_search_requests[1]["prompt"])
assert "final-fixture-entry" not in json.dumps(hosted_search_requests[1]["prompt"])
t = Terminal(model="native-model", extra_env=search_env, resume=True)
t.send(b"Read the saved range.")
t.expect(b"Read more output")
assert b"final-fixture-entry" not in t.output
t.expect(b"See ")
t.close()
assert len(hosted_search_requests) == 4
assert "final-fixture-entry" in json.dumps(hosted_search_requests[-1]["prompt"][-1])
hosted_search_requests.clear()
(search_state / "settings.json").write_text(json.dumps({"session_titles":False,"permission":{"web_fetch":{"domain:example.org":"deny"}}}))
for resume_search in (False, True):
    t = Terminal(model="native-model", extra_env=search_env, resume=resume_search,
                 first_output=b"Searched GitHub" if resume_search else None)
    if not resume_search:
        t.send(b"Search and fetch pages.")
    t.expect(b"See ")
    t.close()
    assert b"Searched GitHub, searched " in t.output, t.output[-6000:]
    assert b"1 denied" in t.output
    assert b"Denied updates " in t.output
    assert b"Couldn't fetch https://[redacted]@/docs" in t.output
    assert 'Searched web results for “"results"”'.encode() in t.output
    assert b"fixture-secret" not in t.output
assert len(hosted_search_requests) == 3
hosted_search_requests.clear()
t = Terminal(model="native-model", extra_env=search_env)
t.send(b"Show the streaming target.")
t.wait_for(lambda: len(hosted_search_requests) == 1, "first request reached Gateway")
assert b"Fetching page" not in t.output
preview_target.set()
t.expect("● Fetching topic · docs.example.org".encode())
assert len(hosted_search_requests) == 1 and b"fixture-secret" not in t.output
preview_finish.set()
t.expect(b"Couldn't fetch topic")
t.expect(b"See ")
t.close()
assert len(hosted_search_requests) == 2
if sys.platform.startswith("linux"):
    # Both the built-in Gateway and a configured endpoint may be named vercel.
    collision_home = tmp / "provider-name-collision"
    collision_home.mkdir()
    endpoint = {"protocol": "openai-chat-completions", "base_url": "http://127.0.0.1:80/v1",
                "auth": {"type": "none"}, "model_metadata": {"fixture": {}}}
    (collision_home / "settings.json").write_text(json.dumps({
        "experimental": {"mods": True}, "providers": {"vercel": endpoint}}))
    collision_env = {"GX_HOME": str(collision_home), "GX_FIXTURE_CONFIGURED_HTTP": "1"}
    mod_dir = tmp / "provider-picker-pack"
    mod_dir.mkdir()
    (mod_dir / "mod.json").write_text(json.dumps({"name": "picker-pack", "version": "1.0.0",
                                                 "providers": {"lab-model": endpoint}}))
    subprocess.run([str(binary), "mod", "add", str(mod_dir), "--yes"], cwd=repo,
                   env=dict(os.environ, **collision_env), capture_output=True, check=True)
    collision = Terminal(extra_env=collision_env)
    os.write(collision.fd, b"/provider vercel")
    collision.expect(b"gx> /provider vercel")
    collision.expect(b"settings")
    os.write(collision.fd, b"\x1b[C")
    collision.expect(b"gx> /provider gateway ")
    os.write(collision.fd, b"\x1b[D")
    collision.expect(b"gx> /provider ")
    os.write(collision.fd, b"vercel\x1b[B\t\r")
    collision.expect(b"Provider: vercel")
    collision.expect(b"gx> ")
    os.write(collision.fd, b"/login vercel")
    collision.expect("settings · current".encode())
    os.write(collision.fd, b"\x15/provider lab-model")
    collision.expect(b"mod picker-pack")
    os.write(collision.fd, b"\r")
    collision.expect(b"Provider: lab-model")
    collision.expect(b"gx> ")
    os.write(collision.fd, b"/login lab-model")
    collision.expect("mod picker-pack · current".encode())
    os.write(collision.fd, b"\x15/provider\r")
    collision.expect("lab-model · mod picker-pack (current)".encode())
    collision.close(terminate=True)
    gemini_home = tmp / "gemini-key-profile"
    gemini_home.mkdir()
    (gemini_home / "settings.json").write_text('{"experimental":{"google":true}}')
    gemini_env = {"GX_HOME": str(gemini_home), "GX_DISABLE_KEYCHAIN": "1", "GEMINI_API_KEY": ""}
    login = Terminal(extra_env=gemini_env, flags=("login", "google", "--api-key"),
                     first_output=b"Paste Gemini API key (input hidden): ")
    # Empty Enter keeps the prompt open. Delete erases a mask and controls add no bytes.
    os.write(login.fd, b"\rX\x7f\t\x01")
    login.expect("•\b \b".encode())
    login.send(b"  gemini-paste-fixture  ")
    login.expect(b"Saved Gemini API key to profile file.")
    login.close(finished=True)
    gemini_key = gemini_home / "gemini-api-key"
    assert b"gemini-paste-fixture" not in login.output
    assert gemini_key.read_bytes() == b"gemini-paste-fixture" and gemini_key.stat().st_mode & 0o777 == 0o600
    cancelled = Terminal(extra_env=gemini_env, flags=("login", "google", "--api-key"),
                         first_output=b"Paste Gemini API key (input hidden): ")
    os.write(cancelled.fd, b"do-not-save\x1b")
    cancelled.expect("•".encode() * len(b"do-not-save"))
    cancelled.expect(b"gx login google: API key was not saved")
    assert os.waitstatus_to_exitcode(os.waitpid(cancelled.pid, 0)[1]) == 1
    assert termios.tcgetattr(cancelled.fd) == cancelled.original_mode
    os.close(cancelled.fd)
    assert b"do-not-save" not in cancelled.output and gemini_key.read_bytes() == b"gemini-paste-fixture"
    picker = Terminal(extra_env=gemini_env)
    os.write(picker.fd, b"/login google api-key")
    picker.expect(b"gx> /login google api-key")
    picker.expect("❯ api-key".encode())
    os.write(picker.fd, b"\x1b")
    picker.expect(b"gx> /login google api-key")
    os.write(picker.fd, b" x")
    picker.expect(b"gx> /login google api-key x")
    os.write(picker.fd, b"\x15")
    picker.expect(b"gx> ")
    for action in ("cancel", "invalid", "inline"):
        if action == "inline":
            os.write(picker.fd, b"\x1b[200~/login google\tapi\x1b[201~")
            picker.expect("❯ api-key".encode())
            os.write(picker.fd, b"\x1b[H\x1b[C\t")
            picker.expect(b"gx> /login google api-key")
            os.write(picker.fd, b"\x1b[D")
            picker.expect("❯ google".encode())
            os.write(picker.fd, b"\x1b[C")
            picker.expect(b"gx> /login google ")
            os.write(picker.fd, b"api\x1b[C")
        else:
            picker.send(b"/provider")
            picker.expect(b"Choose a provider")
            picker.send(b"google")
            picker.expect(b"Paste Gemini API key")
            picker.send(b"paste")
        picker.expect(b"Gemini API key (hidden)> ")
        if action in ("cancel", "inline"):
            os.write(picker.fd, b"cancel-fixture-key\x03")
        else:
            picker.send(b"   ")
            picker.expect(b"invalid Gemini API key")
        picker.expect(b"gx> ")
        assert gemini_key.read_bytes() == b"gemini-paste-fixture"
    picker.close()
    assert b"cancel-fixture-key" not in picker.output
    for expected in (b"Signed out of Google.", b"No Google API key found."):
        logout = subprocess.run([binary, "logout", "google"], cwd=repo, env=dict(os.environ, **gemini_env),
                                check=True, capture_output=True)
        assert logout.stdout.strip() == expected and not gemini_key.exists()
    gateway_env.update(AI_GATEWAY_API_KEY="", GX_DISABLE_KEYCHAIN="")
    login = Terminal(extra_env=gateway_env, flags=("login", "vercel", "--api-key"),
                     first_output=b"Paste AI Gateway API key (input hidden): ")
    login.send(b"native-fixture")
    login.expect(b"Saved API key to profile file.")
    login.close(finished=True)
    assert b"native-fixture" not in login.output
    assert (Path(gateway_env["GX_HOME"]) / "api-key").stat().st_mode & 0o777 == 0o600
    gateway_env.update(GX_OAUTH_CLIENT_ID="gx-fixture", GX_TEST_OAUTH_ISSUER_URL=gateway_env["GX_GATEWAY_BASE_URL"])
    keys_home = tmp / "gateway-key-methods"
    keys_env = dict(gateway_env, GX_HOME=str(keys_home), AI_GATEWAY_API_KEY="native-fixture", GX_DISABLE_KEYCHAIN="")
    empty = Terminal(extra_env=dict(keys_env, AI_GATEWAY_API_KEY=""))
    empty.send(b"/provider gateway api-key")
    empty.expect(b"Gateway API key (hidden)> ")
    empty.expect(b"Paste or type a key")
    empty.expect(b"/provider gateway api-key")
    empty.expect(b"esc cancels")
    os.write(empty.fd, b"cancel-me\x04")
    empty.expect(b"gx> ")
    assert b"cancel-me" not in empty.output and not (keys_home / "api-key").exists()
    empty.close(terminate=True)
    keys = Terminal(extra_env=keys_env)
    os.write(keys.fd,b"/provider verc\t")
    keys.expect(b"gx> /provider vercel")
    keys.send(b"")
    keys.expect(b"gx> /provider gateway ")
    os.write(keys.fd, b"api\t ")
    keys.expect(b"gx> /provider gateway api-key ")
    keys.expect(b"AI_GATEWAY_API_KEY")
    os.write(keys.fd, b"\x1b[D")
    keys.expect(b"gx> /provider gateway ")
    os.write(keys.fd, b"\r")
    keys.expect(b"gx> /provider gateway api-key ")
    os.write(keys.fd, b"env\r")
    keys.expect(b"Provider: gateway")
    keys.expect(b"gx> ")
    def selected_key():
        return json.loads((keys_home / "settings.json").read_text())["credential_source"]
    assert selected_key() == "ai_gateway_api_key"
    keys.send(b"/login gateway api-key new")
    keys.expect(b"Gateway API key (hidden)> ")
    key_release.clear()
    try:
        keys.send(b"other-\x0afixture")
        keys.wait_for(key_validation.is_set, "Gateway key validation")
        keys.expect(b"Saving API key")
        os.write(keys.fd, b"draft during validation")
        keys.expect(b"gx> draft during validation")
    finally:
        key_release.set()
    keys.expect(b"Gateway API key saved.")
    keys.expect(b"Provider: gateway")
    keys.expect(b"gx> draft during validation")
    os.write(keys.fd, b"\x15")
    assert b"other-fixture" not in keys.output
    key_file = keys_home / "api-key"
    assert key_file.read_bytes() == b"other-fixture" and selected_key() == "stored_key"
    keys.send(b"/provider gateway api-key new")
    keys.expect(b"Gateway API key (hidden)> ")
    keys.send(b"public-picker-fixture")
    keys.expect(b"AuthenticationRejected")
    keys.expect(b"gx> ")
    assert key_file.read_bytes() == b"other-fixture" and selected_key() == "stored_key"
    keys.send(b"/provider gateway api-key")
    keys.expect("saved by gx · current".encode())
    keys.send(b"env")
    keys.expect(b"Provider: gateway")
    keys.expect(b"gx> ")
    keys.send(b"/provider gateway api-key")
    keys.expect("AI_GATEWAY_API_KEY · current".encode())
    keys.send(b"saved")
    keys.expect(b"Provider: gateway")
    keys.expect(b"gx> ")
    assert selected_key() == "stored_key"
    assert b"other-fixture" not in keys.output and b"public-picker-fixture" not in keys.output
    keys.close(terminate=True)
    oidc_home = tmp / "gateway-inline-oidc"
    oidc_env = dict(gateway_env, GX_HOME=str(oidc_home), VERCEL_OIDC_TOKEN="other-fixture",
                    AI_GATEWAY_API_KEY="public-picker-fixture")
    oidc = Terminal(extra_env=oidc_env)
    oidc.send(b"/login gateway oauth")
    oidc.expect(b"Provider: gateway")
    oidc.expect(b"gx> ")
    assert b"verify code" not in oidc.output and not (oidc_home / "vercel-auth.json").exists()
    assert json.loads((oidc_home / "settings.json").read_text())["credential_source"] == "vercel_oidc_token"
    oidc.send(b"/login gateway oauth")
    oidc.expect(b"verify code ABCD-EFGH.")
    oidc.close(terminate=True)
    inline_home = tmp / "gateway-inline-login"
    inline_env = dict(gateway_env, GX_HOME=str(inline_home), AI_GATEWAY_API_KEY="public-picker-fixture")
    inline = Terminal(extra_env=inline_env)
    inline.send(b"/login vercel oauth")
    inline.expect(b"verify code ABCD-EFGH.")
    inline.expect(b"Choose a Vercel team")
    inline.expect(b"[2] second")
    os.write(inline.fd, b"2")
    inline.expect(b"Provider: gateway")
    inline.expect(b"Vercel Token Pass is active.")
    inline.expect(b"gx> ")
    assert json.loads((inline_home / "settings.json").read_text())["credential_source"] == "fx_login"
    assert json.loads((inline_home / "vercel-auth.json").read_text())["team_id"] == "team_two"
    team_list_status = 503
    try:
        inline.send(b"/login gateway oauth")
        inline.expect(b"Could not reach Vercel to list teams.")
        inline.expect(b"Provider: gateway")
        inline.expect(b"gx> ")
        assert json.loads((inline_home / "vercel-auth.json").read_text())["team_id"] == "team_two"
    finally:
        team_list_status = 200
    try:
        team_credits_body = b'{"token_pass":null}'
        inline.send(b"/login gateway oauth")
        inline.expect(b"Team [2/3]> ")
        inline.send(b"first")
        inline.expect(b"Selected Vercel team: first (first).")
        inline.expect(b"Provider: gateway")
        inline.expect(b"Get $150 of tokens for $30 with \x1b]8;;https://vercel.com/get/token-pass\x1b\\Vercel Token Pass\x1b]8;;\x1b\\.")
        inline.expect(b"gx> ")
        before = len(inline.output)
        inline.send(b"/model")
        inline.expect(b"Model [1/1]> ")
        rows = inline.output[before:]
        assert b"native-model" in rows and b"Token Pass" not in rows, rows
        os.write(inline.fd, b"\x1b")
        inline.expect(b"gx> ")
    finally:
        team_credits_body = b'{"token_pass":{}}'
    inline.close(terminate=True)
    settings = Path(gateway_env["GX_HOME"]) / "settings.json"
    previous = settings.read_bytes() if settings.exists() else None
    refused = Terminal(extra_env=dict(gateway_env, AI_GATEWAY_API_KEY="native-fixture"), flags=("login", "vercel"),
                       first_output=b"verify code ABCD-EFGH.")
    refused.expect("  › 1. first".encode())
    os.write(refused.fd, b"3")
    refused.expect(b"AuthenticationRejected")
    assert os.waitstatus_to_exitcode(os.waitpid(refused.pid, 0)[1]) == 1
    os.close(refused.fd)
    assert (settings.read_bytes() if settings.exists() else None) == previous
    prefs = json.loads(settings.read_text()) if settings.exists() else {}
    settings.write_text(json.dumps(dict(prefs, provider="chat")))
    device = Terminal(extra_env=dict(gateway_env, AI_GATEWAY_API_KEY="public-picker-fixture"), flags=("login",), first_output="  › 1. vercel".encode())
    os.write(device.fd, b"1")
    device.expect(b"verify code ABCD-EFGH.")
    device.expect("  › 3. denied".encode())
    os.write(device.fd, b"\x1b[A")
    device.expect("  › 2. second".encode())
    os.write(device.fd, b"\r")
    device.expect(b"Signed in to Vercel.")
    device.expect(b"Vercel Token Pass is active.")
    selected_model = json.loads(settings.read_text())["models"]["gateway"]
    device.expect(f"New chats now use Vercel AI Gateway with {selected_model}. To go back, run gx provider chat.".encode())
    device.close(finished=True)
    assert all(secret not in device.output for secret in (b"device-fixture", b"refresh-fixture", b"device-native"))
    state = Path(gateway_env["GX_HOME"]) / "vercel-auth.json"
    assert state.stat().st_mode & 0o777 == 0o600
    assert json.loads((state.parent / "settings.json").read_text())["credential_source"] == "fx_login"
    old = json.loads(state.read_text())
    assert (old["team_id"], old["team_slug"]) == ("team_two", "second")
    state.write_text(json.dumps(dict(old, expires_at=1)))
    (state.parent / "api-key").write_text("lower-priority-key")
    team_catalog_queries.clear()
    choose = Terminal(extra_env=dict(gateway_env, GX_PROVIDER="removed-provider", AI_GATEWAY_API_KEY="unused-environment-key"), flags=("teams",), first_output="  › 2. second".encode())
    os.write(choose.fd,b"1")
    choose.expect(b"Selected Vercel team: first (first).")
    choose.expect(b"Vercel Token Pass is active.")
    choose.close(finished=True)
    assert json.loads(state.read_text())["team_id"] == "team_one"

    assert sorted(team_catalog_queries) == ["teamId=team_denied", "teamId=team_one", "teamId=team_two"]
    prior_state, prior_settings = state.read_bytes(), settings.read_bytes()
    team_step_up = True
    try:
        for key, reason in [(b"2", b"the selected team needs its own sign-in"),
                            (b"3", b"selected team could not access AI Gateway"),
                            (b"\x1b", b"no team selected")]:
            picker = Terminal(extra_env=gateway_env, flags=("teams",), first_output="  › 1. first".encode())
            os.write(picker.fd, key)
            picker.expect(b"gx teams: " + reason)
            assert os.waitstatus_to_exitcode(os.waitpid(picker.pid, 0)[1]) == 1
            assert termios.tcgetattr(picker.fd) == picker.original_mode
            os.close(picker.fd)
            assert (state.read_bytes(), settings.read_bytes()) == (prior_state, prior_settings)
    finally:
        team_step_up = False

    team_list_status = 503
    try:
        listing = Terminal(extra_env=gateway_env, flags=("teams",), first_output=b"gx teams: failed to list Vercel teams")
        assert os.waitstatus_to_exitcode(os.waitpid(listing.pid, 0)[1]) == 1
        os.close(listing.fd)
        assert (state.read_bytes(), settings.read_bytes()) == (prior_state, prior_settings)
    finally:
        team_list_status = 200

    busy_home = tmp / "teams-busy-profile"
    busy_home.mkdir()
    busy_state = busy_home / state.name
    busy_state.write_text(json.dumps(dict(json.loads(state.read_text()), access_token="busy-team-fixture")))
    busy_state.chmod(0o600)
    prefs = {"provider": "codex", "models": {"gateway": "profile-model"},
             "workspaces": {str(repo): {"provider": "gateway", "models": {"gateway": "workspace-model"}}}}
    busy_settings = busy_home / "settings.json"
    busy_settings.write_text(json.dumps(prefs))
    choose = Terminal(extra_env=dict(gateway_env, GX_HOME=str(busy_home)), flags=("teams",),
                      first_output="  › 1. first".encode())
    os.write(choose.fd, b"2")
    choose.expect(b"Keeping the current model.")
    choose.close(finished=True)
    assert json.loads(busy_settings.read_text()) == dict(prefs, credential_source="fx_login")
    assert json.loads(busy_state.read_text())["team_id"] == "team_two"
t = Terminal(extra_env=gateway_env, flags=("--full-access",))
if sys.platform.startswith("linux"):
    t.send(b"/provider gateway oauth")
    t.expect(b"Team [1/3]> ")
    t.send(b"first")
else:
    t.send(b"/provider gateway api-key env")
t.expect(b"Provider: gateway")
t.expect(b"gx> ")
if sys.platform.startswith("linux"):
    team_step_up = True
    t.send(b"/login gateway oauth")
    t.expect(b"needs SSO sign-in")
    t.expect(b"no access")
    t.expect(b"Team [1/3]> ")
    os.write(t.fd,b"\x1b")
    t.expect(b"gx> ")
    assert json.loads(state.read_text())["team_id"] == "team_one"
    t.send(b"/login gateway oauth")
    t.expect(b"Team [1/3]> ")
    t.send(b"denied")
    t.expect(b"denied: no access")
    t.expect(b"Team [1/1]> ")
    os.write(t.fd, b"\x1b")
    t.expect(b"gx> ")
    revoke_status = 503
    team_grant_limited = True
    t.send(b"/login gateway oauth")
    t.expect(b"Team [1/3]> ")
    t.send(b"second")
    t.expect(b"verify?team_id=team_two and verify code ABCD-EFGH.")
    t.expect(b"new Vercel login does not grant access")
    t.expect(b"gx> ")
    prior_login = json.loads(state.read_text())
    assert prior_login["access_token"] == "device-native" and prior_login["team_id"] == "team_one"
    denied = [("access_token", "denied-team-grant")]
    assert revoked_tokens == denied
    pending = state.parent / "vercel-revocations.json"
    assert pending.is_file()
    revoke_status = 200
    restarted = Terminal(extra_env=gateway_env)
    deadline = time.monotonic() + 10
    while pending.exists() and time.monotonic() < deadline:
        time.sleep(0.02)
    assert not pending.exists() and revoked_tokens == denied * 2
    restarted.close(terminate=True)
    assert json.loads(state.read_text()) == prior_login
    team_grant_limited = False
    t.send(b"/login gateway oauth")
    t.expect(b"Team [1/3]> ")
    t.send(b"second")
    t.expect(b"verify?team_id=team_two and verify code ABCD-EFGH.")
    t.expect(b"Selected Vercel team: second (second).")
    t.expect(b"Provider: gateway")
    t.expect(b"Vercel Token Pass is active.")
    t.expect(b"gx> ")
t.send(b"/model")
t.expect(b"Token Pass")
t.send(b"")
t.expect(b"gx> ")
t.send(b"/fast on")
t.expect(b"Fast mode bills AI Gateway credits.")
t.expect(b"gx> ")
t.send(b"Read gateway-fixture.txt.")
t.expect(b"Connection lost")
for count in (1, 2, 3):
    t.expect(f"retrying ({count}/3)".encode())
t.expect(b"Enter to retry> ")
assert len(gateway_attempts) == 5
t.send(b"")
t.expect(b"Read the native fixture.")
assert len(gateway_attempts) == 6
regenerated = gateway_attempts[1]["prompt"]
assert regenerated[:-1] == gateway_attempts[0]["prompt"]
assert regenerated[-1]["role"] == "user" and "gx did not execute that call" in json.dumps(regenerated[-1])
assert all(req["prompt"] == regenerated for req in gateway_attempts[2:])
assert not (repo / "gateway-discarded.txt").exists()
t.expect(b"gx> ")
t.send(b"Exercise filter interruption.")
t.expect(b"Enter to retry> ")
assert len(gateway_attempts) == 10
os.write(t.fd, b"\x1b")
t.expect(b"gx> ")
assert len(gateway_attempts) == 10
if sys.platform.startswith("linux"):
    assert json.loads(state.read_text())["expires_at"] > time.time()
    t.send(b"/usage")
    assert usage_week_started.wait(10)
    try:
        t.expect("fetching month usage…".encode())
        os.write(t.fd, b"\t")
        t.expect(b"Usage 1  [today]  7d  month")
        t.expect(b"provider/a")
        os.write(t.fd, b"\t")
        t.expect("fetching 7d usage…".encode())
    finally:
        usage_week_release.set()
    t.expect(b"updated just now")
    before = len(usage_queries)
    assert before in (2, 3)
    os.write(t.fd, b"pa\r")
    t.expect(b"model 1 of 1")
    t.expect(b"input 20")
    t.expect(b"225.0ms")
    assert len(usage_queries) == before
    os.write(t.fd, b"\x12")
    t.expect(b"fetching")
    t.expect(b"updated just now")
    assert len(usage_queries) == before + 1
    os.write(t.fd, b"\x1b")
    t.expect(b"enter detail")
    os.write(t.fd, b"\x1b")
    t.expect(b"gx> ")
    t.send(b"/usage")
    t.expect(b"Usage 1  today  [7d]  month")
    assert len(usage_queries) == before + 1
    os.write(t.fd, b"\x1b")
    t.expect(b"gx> ")
    usage = Terminal(extra_env=dict(gateway_env, GX_PROVIDER="gateway"), flags=("usage","--period=today","--json"), first_output=b'"kind":"usage"')
    usage.close(finished=True)
    report = json.loads(usage.output)
    assert report["status"] == "ready" and report["totals"]["input_tokens"] == 10
    assert report["budget"] == {"limit":50,"spent":12,"period":"monthly"}
    codex_marker = state.parent / "codex-auth.json"
    codex_marker.write_text("{}")
    revoke_status = 503
    t.send(b"/logout vercel")
    t.expect(b"Signed out of Vercel.")
    t.expect(b"gx will retry")
    t.expect(b"gx> ")
    assert not state.exists()
    assert (state.parent / "api-key").read_text() == "lower-priority-key"
    assert codex_marker.read_text() == "{}"
    pending = state.parent / "vercel-revocations.json"
    assert pending.stat().st_mode & 0o777 == 0o600
    revoke_status = 200
    retry = Terminal(extra_env=gateway_env, flags=("logout", "vercel"), first_output=b"No Vercel login session found.")
    retry.close(finished=True)
    assert not pending.exists()
    assert revoked_tokens == denied * 2 + [("refresh_token", "refresh-fixture"), ("access_token", "team-grant")] * 2
t.close(terminate=True)

saved_team_answers = json.loads((Path(gateway_env["GX_HOME"]) / "token-pass.json").read_text())
assert set(saved_team_answers["teams"].values()) == {"has_pass"}

startup_env = dict(gateway_env, GX_HOME=str(tmp / "gateway-start-state"), GX_PROVIDER="gateway",
                   GX_MODEL="", AI_GATEWAY_API_KEY="startup-fixture")
startup_state = Path(startup_env["GX_HOME"])
startup_state.mkdir()
(startup_state / "settings.json").write_text(json.dumps({"provider": "gateway"}))
startup_models = []
for resume, provider_override, expected_model in [
    (False, "gateway", "deepseek/deepseek-v4.1-flash"),
    (True, "", "deepseek/deepseek-v4.1-flash"),
    (True, "gateway", "google/gemini-4-neon"),
]:
    t = Terminal(resume=resume, extra_env=dict(startup_env, GX_PROVIDER=provider_override))
    t.send(b"Confirm startup model.")
    t.expect(b"Startup fixture answered.")
    assert startup_models[-1] == expected_model, (resume, provider_override, startup_models)
    t.expect(b"gx> ")
    t.close(terminate=True)

step_key = "max_agent_steps"
(repo / ".gx.json").write_text('{"max_agent_steps":5}')
assert configure("get", step_key)["entries"][0]["origin"] == "project"
assert configure("set", step_key, "1")["changed"]
os.environ["GX_MAX_AGENT_STEPS"] = "2"
env["GX_MAX_AGENT_STEPS"] = "2"
assert [entry["value"] for entry in configure("list")["entries"] if entry["key"] == step_key] == [5, 1, 2]
assert configure("get", step_key)["entries"][0]["variable"] == "GX_MAX_AGENT_STEPS"
assert configure("get", step_key, "--global")["entries"][0]["value"] == 1
del os.environ["GX_MAX_AGENT_STEPS"]
del env["GX_MAX_AGENT_STEPS"]
steps = [("read_file", {"path": "AGENTS.md"})] * 3
requests.clear()
t = Terminal()
t.send(b"Read the project instructions.")
t.expect(b"Agent step limit reached")
t.expect("\x1b]0;✗ gx / Read the project instructions.\x1b\\".encode())
t.expect(b"\x1b]7501;state=error:app=gx\x1b\\")
assert len(requests) == 1
t.close(terminate=True)
steps = []
t = Terminal(True)
exchange(t, "Continue from the last read.")
messages = requests[-1]["messages"]
assert any(m["role"] == "tool" and marker in m["content"] for m in messages)
assert any(m["role"] == "assistant" and "step limit reached" in m["content"] for m in messages)
t.close(terminate=True)
assert configure("unset", step_key)["changed"]
assert configure("get", step_key)["entries"][0]["value"] == 5

requests.clear()
t = Terminal(flags=("ask", "--json", "--yolo", "--no-save", "Recover the interrupted stream."),
             first_output=b"Restarted the answer")
t.expect(b'"final_output":"Replacement answer."')
t.close(finished=True)
result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
assert result["output"] == result["final_output"] == "Replacement answer.", result
assert result["recovery"] == {"state": "recovered", "attempt": 2, "cause": "dropped"}, result
assert len(requests) == 2 and requests[0] == requests[1]
assert not result["tool_calls"] and not (repo / "discard.txt").exists()

steps = [("read_file", {"path": "AGENTS.md"})] * 2
requests.clear()
t = Terminal(flags=("ask", "--json", "--auto", "Read the instructions twice and summarize."),
             first_output=b'"final_output":"Session continued."')
t.close(finished=True)
result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
assert result["tool_calls"] == [{"name": "read_file", "status": "success"}] * 2, result
assert len(requests) == 4
history = requests[-1]["messages"]
assert history[-1] == {"role": "user", "content": "Summarize what you just did."}
assert [m["role"] for m in history[-5:]] == ["assistant", "tool", "assistant", "tool", "user"]
assert all(marker in m["content"] for m in history if m["role"] == "tool")
t = Terminal(flags=("ask", "--json", "--auto", "--resume", result["session_id"], "Continue after the summary."),
             first_output=b'"final_output":"Session continued."')
t.close(finished=True)
assert len(requests) == 5 and requests[-1]["messages"][:-2] == history
t = Terminal(flags=("--resume", result["session_id"]))
assert b"Session continued." in t.output and b"summary_request>" not in t.output
t.close()
steps = []

# A provider can reuse an ID for a different edit after a terminal restart.
requests.clear()
edit_fixture = repo / "resumed-edit.txt"
edit_fixture.write_text("one\n")
edit_env = {"GX_HOME": str(tmp / "resumed-edit-state"), "GX_MODE": "ask"}
for resume, prompt, before, after in [
    (False, b"Make the first ID fixture edit.", "one", "two"),
    (True, b"Make the second ID fixture edit.", "two", "three"),
]:
    t = Terminal(resume=resume, extra_env=edit_env)
    if resume:
        start = len(t.output)
        t.send(b"Repeat the first ID fixture edit.")
        t.expect(b"Session continued.")
        t.expect(b"gx> ")
        assert b"Apply this change?" not in t.output[start:] and edit_fixture.read_text() == "two\n"
    t.send(prompt)
    t.expect(b"Apply this change?")
    assert edit_fixture.read_text() == before + "\n"
    t.send(b"")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert edit_fixture.read_text() == after + "\n"
    t.close()
history = requests[-1]["messages"]
edit_calls = [c for m in history for c in m.get("tool_calls", [])]
assert [json.loads(c["function"]["arguments"])["new_string"] for c in edit_calls] == ["two", "two", "three"]
edit_ids = [c["id"] for c in edit_calls]
assert edit_ids[:2] == ["edit-id", "edit-id"] and edit_ids[2] != "edit-id", edit_ids
assert [m["tool_call_id"] for m in history if m["role"] == "tool"] == edit_ids

requests.clear()
expected_ids = ["same", "gx_call_2", "gx_call_3", "gx_call_4", "gx_call_5", "gx_call_1"]
for index in range(len(expected_ids)):
    (repo / f"id-fixture-{index}.txt").write_text(f"result-{index}")
t = Terminal(flags=("ask", "--json", "--auto", "Read the call ID fixtures."), first_output=b'"final_output":"Session continued."')
t.close(finished=True)
result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
assert result["tool_calls"] == [{"name": "read_file", "status": "success"}] * len(expected_ids)
assert len(requests) == 2
history = requests[1]["messages"]
calls = next(m["tool_calls"] for m in history if m["role"] == "assistant")
assert [call["id"] for call in calls] == expected_ids
assert [(m["tool_call_id"], m["content"]) for m in history if m["role"] == "tool"] == [
    (call_id, f"<path>id-fixture-{index}.txt</path>\n<content>\n1\tresult-{index}\n</content>") for index, call_id in enumerate(expected_ids)
]
t = Terminal(flags=("ask", "--json", "--auto", "--resume", result["session_id"], "Recall the call ID fixtures."),
             first_output=b'"final_output":"Session continued."')
t.close(finished=True)
assert len(requests) == 3 and requests[-1]["messages"][:-2] == history

requests.clear()
t = Terminal(flags=("--yolo",))
t.send(b"Check the malformed tool batch.")
t.expect(b"invalid provider stream")
t.expect(b"gx> ")
assert len(requests) == 1 and not (repo / "invalid-batch.txt").exists()
assert b"[write_file]" not in t.output
t.close()

requests.clear()
t = Terminal(flags=("ask", "--json", "--auto", "Check the mixed argument batch."),
             first_output=b'"final_output":"Session continued."')
t.close(finished=True)
assert b"never-log-argument" not in t.output
result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
assert [call["status"] for call in result["tool_calls"]] == ["error", "success", "error", "error"]
history = requests[1]["messages"]
snapshot, = (repo.parent / "state" / "sessions").glob("*/" + result["session_id"] + ".json")
assert b"never-log-argument" not in snapshot.read_bytes()
assert "never-log-argument" not in json.dumps(history)
calls = next(m["tool_calls"] for m in history if m["role"] == "assistant")
assert [call["function"]["arguments"] for call in calls] == ["{}", '{"path":"id-fixture-0.txt"}', "{}", "{}"]
outputs = [m["content"] for m in history if m["role"] == "tool"]
assert json.loads(outputs[0])["error"]["details"] == {"failure": "truncated", "received_bytes": 22, "error_offset": 22}
assert outputs[1] == "<path>id-fixture-0.txt</path>\n<content>\n1\tresult-0\n</content>"
assert "JSON object" in json.loads(outputs[2])["error"]["message"]
assert json.loads(outputs[3])["error"]["details"]["failure"] == "rejected_value"
t = Terminal(flags=("ask", "--json", "--auto", "--resume", result["session_id"], "Recall the mixed batch."),
             first_output=b'"final_output":"Session continued."')
t.close(finished=True)
assert len(requests) == 3 and requests[-1]["messages"][:-2] == history

requests.clear()
t = Terminal(flags=("ask", "--json", "--auto", "Read the reasoning fixture."),
             first_output=b'"final_output":"Session continued."')
t.close(finished=True)
result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
assert result["tool_calls"] == [{"name": "read_file", "status": "success"}]
assert b"opaque-signature" not in t.output
history = requests[1]["messages"]
assistant, tool = history[-2:]
assert assistant["reasoning"] == "inspect fixture" and assistant["reasoning_content"] is None
assert assistant["reasoning_details"] == [{"signature": "opaque-signature", "extra": {"large": 18446744073709551616}},
                                         {"data": "opaque-second"}]
assert "_tool_call_ids" not in assistant and assistant["content"] is None
assert assistant["tool_calls"][0]["id"] == tool["tool_call_id"] == "functions/read:0"
assert tool["content"] == "<path>id-fixture-0.txt</path>\n<content>\n1\tresult-0\n</content>"
t = Terminal(flags=("ask", "--json", "--auto", "--resume", result["session_id"], "Recall the reasoning fixture."),
             first_output=b'"final_output":"Session continued."')
t.close(finished=True)
assert len(requests) == 3 and requests[-1]["messages"][:-2] == history

requests.clear()
t = Terminal(flags=("ask", "--json", "--yolo", "Check a damaged frame."), first_output=b"Unreadable reply")
t.expect(b'"final_output":"Identity checked."')
t.close(finished=True)
result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
assert result["recovery"] == {"state": "recovered", "attempt": 2, "cause": "unreadable"}
assert result["served_model"] == r"other\x1b[2J" and not result["tool_calls"]
assert any("requested model" in notice["text"] for notice in result["notices"])
assert len(requests) == 2 and requests[0] == requests[1] and not (repo / "wrong-generation.txt").exists()
sid = result["session_id"]
def recorded_calls(session_id):
    detail = subprocess.check_output([binary, "session", session_id, "--json"], cwd=repo, env=env)
    assert all("model_calls" not in t.get("execution", {}) for t in json.loads(detail)["history"])
    return journal_calls(env["GX_HOME"], session_id)
failed, recovered = recorded_calls(sid)[0]
assert (failed["outcome"], failed["failure"], failed["next_try"]) == ("failed", "unreadable", 2)
assert (recovered["outcome"], recovered["finish"], recovered["resent_as_try"], recovered["recovered_on_try"]) == ("completed", "stop", 2, 2)
assert (recovered["provider"], recovered["model"], recovered["generation_id"]) == ("chat", "fixture", "gen-1")
assert recovered["served_model"] == result["served_model"] and recovered["showed_text"]
assert failed["at_ms"] <= recovered["at_ms"] and recovered["elapsed_ms"] >= 0
t = Terminal(flags=("--resume", sid), extra_env={"NO_COLOR": "1"})
os.write(t.fd, b"\x0f")
t.expect(b"Full transcript")
t.expect(b"retrying (try 2)")
t.expect(b"chat")
t.expect(b"assistant> Identity checked.")
t.expect(b"recovered on try 2")
t.expect(b"gen-1")
t.expect("Turn · ".encode())
t.expect("(↑7 ↓19)".encode())
frame = t.output.rsplit(b"Full transcript", 1)[1]
assert b"Error " not in frame and b"\x1b[2m" not in frame
os.write(t.fd, b"\x1b")
t.expect(b"\x1b[?1049l")
t.close()
for prompt in ("Report the served model.", "Report the snapshot."):
    t = Terminal(flags=("ask", "--json", "--auto", "--resume", sid, prompt), first_output=b'"final_output":"Identity checked."')
    t.close(finished=True)
    result = json.loads(next(line for line in t.output.splitlines() if line.startswith(b'{"')))
    assert not any("requested model" in notice["text"] for notice in result["notices"])
    assert result.get("served_model") == (r"other\x1b[2J" if prompt == "Report the served model." else None)

assert [len(records) for records in recorded_calls(sid)] == [2, 1, 1]
assert all(k not in json.dumps(requests[-1]).lower() for k in ("modelcalls", "model_calls", "elapsed_ms", "recovered_on_try"))
copy = json.loads(subprocess.check_output([binary, "session", "fork", sid, "--json"], cwd=repo, env=env))
assert recorded_calls(copy["fork_id"]) == recorded_calls(sid)

requests.clear()
t = Terminal(flags=("--yolo",), extra_env={"NO_COLOR": "", "TERM": "xterm-256color"})
t.send(b"Check a changed response ID.")
try:
    t.expect(b"Generating (")
    t.expect("(↑8 ↓15)".encode())
    t.expect("Generating (1s) (↑8 ↓15)".encode())
    assert not (repo / "wrong-generation.txt").exists()
finally:
    release_argument_frame.set()
t.expect(b"invalid provider stream")
t.expect(b"gx> ")
assert len(requests) == 1 and not (repo / "wrong-generation.txt").exists()
os.write(t.fd, b"\x0f")
t.expect(b"Full transcript")
t.expect(b"\x1b[2m  Error ")
t.expect(b"\x1b[0m\r\n\x1b[2m    chat")
t.expect(b"\x1b[0m")
os.write(t.fd, b"\x1b")
t.expect(b"\x1b[?1049l")
t.close()

# The transcript opens on the tail and leaves the inline terminal and draft intact.
requests.clear()
viewer_home = {"GX_HOME": str(tmp / "full-transcript-home"), "NO_COLOR": "1"}
(repo / "viewer.txt").write_text("\n".join(f"viewer-line-{i:02}" for i in range(60)))
steps = [("read_file", {"path": "viewer.txt"})]
t = Terminal(extra_env=viewer_home, flags=("--auto",))
exchange(t, "Read the viewer fixture.")
viewer_id = t.status(1, True)
t.close()
t = Terminal(extra_env=viewer_home, flags=("--resume", viewer_id))
os.write(t.fd, b"keep draft\x0f")
t.expect(b"\x1b[?1049h")
t.expect(b"Full transcript")
t.expect(b"viewer-line-59")
t.expect(b"no gen ID returned")
t.expect(b"Esc close")
os.write(t.fd, b"\x1b[H")
t.expect("┃ \x1b[1mRead the viewer fixture.".encode())
t.expect(b"[read_file]")
assert re.search(rb"Read the viewer fixture\.\x1b\[0m\r\n  [A-Z][a-z]{2} [0-9]{1,2} [0-9]{2}:[0-9]{2}:[0-9]{2}", t.output)
t.expect(b"viewer-line-00")
os.write(t.fd, b"\x1b[6~")
t.expect(b"viewer-line-35")
# Both mouse protocols scroll the same three rows as the arrow keys.
t.expect(b"Esc close")
def scroll_viewer(report):
    os.write(t.fd, report)
    t.expect(b"Full transcript")
    t.expect(b"Esc close")
    return re.findall(rb"viewer-line-\d+", t.output.rsplit(b"Full transcript", 1)[1])

arrow_up = scroll_viewer(b"\x1b[A")
arrow_down = scroll_viewer(b"\x1b[B")
assert arrow_up and arrow_down and arrow_up != arrow_down
assert scroll_viewer(b"\x1b[M\x60\xff\xe0") == arrow_up
assert scroll_viewer(b"\x1b[<81;20;8M") == arrow_down
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 16, 50, 0, 0))
t.expect(b"Full transcript")
os.write(t.fd, b"\x1b")
t.expect(b"\x1b[?1049l")
t.expect(b"gx> keep draft")
assert len(requests) == 2 and b"TurnSummary" not in json.dumps(requests).encode()
os.write(t.fd, b"\x15")
steps = []
release_markdown.clear()
t.send(b"Resize the active reply.")
t.expect(b"Partial ")
t.expect(b"Generating (")
t.expect("(↑7 ↓13)".encode())
os.write(t.fd, b"\x1b[111;5u")
try:
    t.expect(b"Full transcript")
    t.expect(b"Partial ")
finally:
    release_markdown.set()
t.expect(b"Partial unbroken reply.")
os.write(t.fd, b"\x03")
t.expect(b"\x1b[?1049l")
t.expect(b"gx> ")
t.close()

budget = "max_tool_result_bytes"
assert configure("get", budget)["entries"][0]["value"] == 65536
(repo / ".gx.json").write_text('{"max_tool_result_bytes":2048}')
assert configure("get", budget)["entries"][0]["origin"] == "project"
assert configure("set", budget, "1_024")["changed"]
invalid = subprocess.run([binary, "config", "set", budget, "1023", "--json"], cwd=repo, env=env, capture_output=True)
assert invalid.returncode == 2 and json.loads(invalid.stdout)["code"] == "InvalidConfigValue"
# The shell result must remain parseable at the smallest configured model
# budget, with the actual failure at the tail and a usable output handle.
shell_home = {"GX_HOME": str(tmp / "shell-output-home")}
# Use the existing workspace setting with an explicit 1024-byte cap.
(repo / ".gx.json").write_text('{"max_tool_result_bytes":1024}')
log = "BUILD_START\n" + ("line αβγ\n" * 600) + "MIDDLE_DIAGNOSTIC\n" + ("line αβγ\n" * 600) + "FAIL: TestAddition\n"
(repo / "build.log").write_text(log)
steps = [("shell", {"command":"cat build.log; exit 1"})]
requests.clear()
shell_terminal = Terminal(extra_env=shell_home, flags=("-mode","full-access"))
exchange(shell_terminal, "Inspect the build failure.")
projected = requests[-1]["messages"][-1]["content"]
preview = json.loads(projected)
assert len(projected.encode()) <= 1024 and preview["exit_code"] == 1 and preview["state"] == "completed", preview
assert preview["output_truncated"] and preview["output_delta"].startswith("BUILD_START") and preview["output_delta"].endswith("FAIL: TestAddition\n")
assert "MIDDLE_DIAGNOSTIC" not in projected and "retry_guidance" not in preview
handle = preview["full_output_handle"]
requests.clear()
steps = [("read_tool_result", {"handle":handle, "query":"MIDDLE_DIAGNOSTIC"})]
exchange(shell_terminal, "Find the middle diagnostic.")
assert "602|MIDDLE_DIAGNOSTIC" in requests[-1]["messages"][-1]["content"]
requests.clear()
steps = [("shell", {"command":"printf 'Usage: compile FILE\\n'; exit 64"})]
exchange(shell_terminal, "Check the compiler invocation.")
assert "required arguments" in json.loads(requests[-1]["messages"][-1]["content"])["retry_guidance"]
requests.clear()
(repo / "build.log").write_text("FIRST_LINE\n" + "log entry\n" * 5000 + "SPILLED_DIAGNOSTIC\n" + "log entry\n" * 5000 + "FINAL_ASSERTION\n")
steps = [("shell", {"command":"cat build.log; exit 1"})]
exchange(shell_terminal, "Inspect the larger log.")
projected = requests[-1]["messages"][-1]["content"]
preview = json.loads(projected)
assert len(projected.encode()) <= 1024 and preview["exit_code"] == 1 and preview["output_truncated"], preview
assert "FIRST_LINE" in preview["output_delta"] and "FINAL_ASSERTION" in preview["output_delta"]
handle = preview["full_output_handle"]
assert "SPILLED_DIAGNOSTIC" not in projected
replay_session=shell_terminal.status(4,True)
shell_terminal.close()
(repo / "build.log").unlink()
requests.clear()
steps = [("read_tool_result", {"handle":handle, "query":"SPILLED_DIAGNOSTIC"})]
shell_terminal = Terminal(extra_env=shell_home, flags=("--resume", replay_session, "-mode","full-access"))
exchange(shell_terminal, "Find the original diagnostic after restart.")
assert "5002|SPILLED_DIAGNOSTIC" in requests[-1]["messages"][-1]["content"]
requests.clear()
steps = [("read_tool_result", {"handle":handle, "start_byte":len("FIRST_LINE\n")+5000*len("log entry\n")+1, "byte_count":18})]
exchange(shell_terminal, "Read the diagnostic by its byte position.")
assert "\nSPILLED_DIAGNOSTIC\n" in requests[-1]["messages"][-1]["content"]
shell_terminal.close()
forked = json.loads(subprocess.check_output([binary, "session", "fork", replay_session, "--json"], cwd=repo, env=dict(env, **shell_home)))
requests.clear()
fork_terminal = Terminal(extra_env=shell_home, flags=("--resume", forked["fork_id"], "-mode","full-access"))
exchange(fork_terminal, "Read the inherited replay.")
assert "\nSPILLED_DIAGNOSTIC\n" in requests[-1]["messages"][-1]["content"]
fork_terminal.close()
requests.clear()
unrelated = Terminal(extra_env=shell_home, flags=("-mode","full-access"))
exchange(unrelated, "Look up this other conversation's replay.")
assert "ResultHandleNotFound" in requests[-1]["messages"][-1]["content"]
requests.clear()
steps = [("shell", {"command":r"printf '\033[31m\000\377END'"})]
exchange(unrelated, "Inspect the binary output.")
binary_result=json.loads(requests[-1]["messages"][-1]["content"])
assert binary_result["output_terminal_safe"] and r"\x00\xffEND" in binary_result["output_delta"]
requests.clear()
steps = [("read_tool_result", {"handle":binary_result["full_output_handle"],"start_byte":6,"byte_count":2})]
exchange(unrelated, "Read the original binary bytes.")
binary_range=requests[-1]["messages"][-1]["content"]
assert 'encoding="base64"' in binary_range and "\nAP8=\n" in binary_range, binary_range
unrelated.close()

# Ctrl-C seals bytes already written by a foreground command, including a
# short delta that never needed to spill and a long delta already on disk.
def check_cancelled_shell_replay(size, writable=True):
    global steps
    requests.clear()
    home = tmp / f"cancelled-output-{size}"
    env = {"GX_HOME": str(home)}
    if not writable:
        home.mkdir()
        (home / "shell-replays").touch()
    ready = repo / f"cancel-ready-{size}"
    body = b"\x00\xff" + b"z" * size + b"END"
    script = (f"import os, time; os.write(2, bytes([0,255]) + b'z' * {size} + b'END'); "
              f"open('{ready.name}', 'w').close(); time.sleep(60)")
    steps = [("shell", {"command": "exec python3 -c " + shlex.quote(script), "yield_time_ms": 30000})]
    t = Terminal(extra_env=env, flags=("-mode", "full-access"))
    t.send(b"Start the command.")
    t.wait_for(ready.exists, "command wrote its bytes")
    os.write(t.fd, b"\x03")
    t.expect(b"Interrupted.")
    t.expect(b"gx> ")
    t.close()
    snapshot, = (home / "sessions").glob("*/*.json")
    op, = json.loads(snapshot.read_text())["Operations"]
    result = json.loads(op["Result"])
    assert op["Status"] == "cancelled" and result["state"] == "stopped", op
    assert op["CommandResult"]["stderr_bytes"] == len(body)
    if not writable:
        assert "full_output_handle" not in result and result["output_delta"].endswith("END")
        assert "Exact output could not be saved" in result["replay_error"]
        t = Terminal(extra_env=env, flags=("--resume", snapshot.stem))
        assert b"Exact output could not be saved" in t.output
        t.close()
        return
    handle = result["full_output_handle"]
    assert op["CommandResult"]["output_file"] == handle
    assert (home / "shell-replays" / handle).read_bytes() == body
    requests.clear()
    steps = [("read_tool_result", {"handle": handle, "start_byte": 1, "byte_count": 2})]
    t = Terminal(extra_env=env, flags=("--resume", snapshot.stem, "-mode", "full-access"))
    assert handle.encode() in t.output and b"Couldn't run" not in t.output
    exchange(t, "Read the first two saved bytes.")
    receipt, = [m["content"] for m in requests[0]["messages"] if m["role"] == "tool"]
    assert receipt.startswith(f"aborted by user\n<command_output_handle>{handle}</command_output_handle>")
    assert "\nAP8=\n" in requests[-1]["messages"][-1]["content"]
    t.close()


check_cancelled_shell_replay(7)
check_cancelled_shell_replay(100000)
check_cancelled_shell_replay(8, writable=False)
(repo / ".gx.json").write_text('{"max_tool_result_bytes":2048}')
requests.clear()

original = "αβγ" * 240 + "\nend of complete result"
(repo / "large.txt").write_text(original)
original = "<path>large.txt</path>\n<content>\n1\t" + original.replace("\n", "\n2\t") + "\n</content>"
end_byte = original.encode().index(b"end of complete result") + 1
steps = [("read_file", {"path": "large.txt"})]
requests.clear()
t = Terminal()
exchange(t, "Read large.txt.")
projected = next(m["content"] for m in requests[-1]["messages"] if m["role"] == "tool")
handle = "result-" + hashlib.sha256(original.encode()).hexdigest() + ".txt"
assert f"<tool_result_handle>{handle}</tool_result_handle>" in projected
assert len(projected.encode()) <= 1024 and "end of complete result" not in projected
detail = subprocess.check_output([binary, "session", t.status(1, True), "--json"], cwd=repo, env=env)
read, = json.loads(detail)["history"][0]["execution"]["files"]
assert read["path"] == "large.txt" and not read["model_view_covers_full_file"] and not read["stale"]
assert "\ufffd" not in projected
requests.clear()
steps = [
    ("read_tool_result", {"handle": handle, "start_byte": end_byte, "byte_count": 3}),
    ("read_tool_result", {"request": {"handle": handle, "query": "complete result"}}),
    ("read_tool_result", {"handle": "../large.txt"}),
]
exchange(t, "Read the omitted bytes and search the result.")
retrieved = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
assert f'start_byte="{end_byte}" end_byte="{end_byte+2}"' in retrieved[-3] and "\nend\n" in retrieved[-3]
assert "4|2\tend of complete result" in retrieved[-2]
assert "ResultHandleNotFound" in retrieved[-1]
t.close(terminate=True)
assert configure("unset", budget)["changed"]
steps = []
t = Terminal(True)
exchange(t, "Recall the end of the tool result.")
assert any(m["role"] == "tool" and m["content"] == original for m in requests[-1]["messages"])
requests.clear()
steps = [("read_tool_result", {"handle": handle, "query": "complete result"})]
exchange(t, "Search again after resuming.")
assert "4|2\tend of complete result" in requests[-1]["messages"][-1]["content"]
t.send(b"/compact")
t.expect(b"Context compacted (")
t.expect(b"gx> ")
t.expect(b"\x1b]7501;state=done:app=gx\x1b\\")
t.close(terminate=True)
t = Terminal(True)
requests.clear()
steps = [("read_tool_result", {"handle": handle, "query": "complete result"})]
exchange(t, "Retrieve archived output after compaction.")
messages = requests[-1]["messages"]
assert any(m["role"] == "user" and m["content"].startswith("<compacted_conversation>")
           and "Read large.txt and verified its contents." in m["content"]
           and "Read large.txt." in m["content"] and handle in m["content"] for m in messages)
assert all(m.get("content") != original for m in messages)
assert any(m["role"] == "user" and m["content"] == "Search again after resuming." for m in messages)
assert "4|2\tend of complete result" in messages[-1]["content"]
t.close(terminate=True)

requests.clear()
t = Terminal()
t.send(b"/compact")
t.expect(b"No context to compact.")
t.expect(b"gx> ")
os.write(t.fd, b"retained")
t.expect(b"gx> retained")
# When the notice expires, the terminal redraws the existing draft on its own.
t.expect(b"gx> retained")
os.write(t.fd, b"\x15")
t.expect(b"gx> ")
exchange(t, "Try the same handle from a fresh session.")
assert "ResultHandleNotFound" in requests[-1]["messages"][-1]["content"]
t.close(terminate=True)

compact_key = "auto_compact_percent"
assert configure("get", compact_key)["entries"][0]["value"] == 80
assert configure("set", compact_key, "65")["changed"]
env["GX_AUTO_COMPACT_PERCENT"] = "81"
assert configure("get", compact_key)["entries"][0]["value"] == 65
env["GX_AUTO_COMPACT_PERCENT"] = "20"
assert configure("get", compact_key)["entries"][0]["value"] == 20
del env["GX_AUTO_COMPACT_PERCENT"]
# Leave space for the tool catalog and checkpoint after the large tool result is compacted.
chat_catalog.append({"id": "fixture", "context_length": 5600, "max_output_tokens": 300})
requests.clear()
steps = [("read_file", {"path": "large.txt"})]
t = Terminal()
exchange(t, "Read the file before automatic compaction.")
assert any(m["role"] == "tool" for m in requests[-1]["messages"])
t.send(b"Continue with earlier work.")
t.expect(b"Context compacted (")
t.expect(b"Session continued.")
t.expect(b"gx> ")
messages = requests[-1]["messages"]
assert messages[-1]["content"] == "Continue with earlier work."
assert not any(m["role"] == "tool" for m in messages)
assert any("Read the file before automatic compaction." in m["content"] and handle in m["content"] for m in messages)
t.close(terminate=True)

# Cancelling an automatic summary records the interruption on the active turn.
requests.clear()
t = Terminal()
exchange(t, "Read a file before cancelling compaction.")
held, write_notes, release = (threading.Event() for _ in range(3))
summary_replies[:] = [(held, write_notes, release)]
t.send(b"Cancel this automatic summary.")
try:
    t.wait_for(held.is_set, "provider received the request")
    write_notes.set()
    t.expect(b"Compacting 83% (")
    os.write(t.fd, b"\x1b")
    t.expect(b"esc again to interrupt")
    os.write(t.fd, b"\x1b")
    t.expect(b"Stopping compaction (")
    t.expect(b"Compaction cancelled.")
    t.expect(b"gx> ")
    os.write(t.fd, b"\x1b")
    # A redraw can repeat the prompt while the notice is still visible.
    # Wait for Escape to produce a frame containing only the prompt.
    t.expect(b"\r\x1b[Jfixture  gx> ")
finally:
    write_notes.set()
    release.set()
cancelled_id = t.status(2, True)
t.close()
history = json.loads(subprocess.check_output([binary, "session", cancelled_id, "--json"], cwd=repo, env=env))["history"]
assert history[-1]["kind"] == "interrupted" and "cancellation_origin" not in history[-1]
snapshot, = Path(env["GX_HOME"]).glob(f"sessions/*/{cancelled_id}.json")
assert any(m.get("TurnSummary", {}).get("CancellationOrigin") == "compaction"
           for m in json.loads(snapshot.read_text())["Messages"])
t = Terminal(flags=("--resume", cancelled_id))
assert b"Compaction cancelled." not in t.output
t.close()

# Once the system prompt and tools alone exceed the usable window, even a
# successful checkpoint cannot make the rebuilt request fit.
chat_catalog[:] = [{"id": "fixture", "context_window": 100, "max_output_tokens": 50}]
requests.clear()
summary_requests.clear()
steps = []
t = Terminal()
exchange(t, "Finish the first turn.")
t.send(b"Continue in this small window.")
t.expect(b"Context compacted (")
t.expect(b"compacted request exceeds the model context window")
t.expect(b"gx> ")
assert len(requests) == 1 and len(summary_requests) == 1
t.close(terminate=True)

# A provider refusal inside the active turn takes the same capacity check.
# The completed tool exchange becomes a checkpoint, with no second submission.
requests.clear()
summary_requests.clear()
overflow_at = 2
steps = [("read_file", {"path": "AGENTS.md"})]
t = Terminal()
t.send(b"Inspect the project instructions.")
t.expect(b"Context compacted (")
t.expect(b"compacted request exceeds the model context window")
t.expect(b"gx> ")
assert len(requests) == 2 and len(summary_requests) == 1
t.close(terminate=True)

# With no advertised context window, a refusal after a tool finishes must
# compact the active turn and retry without repeating the shell command.
chat_catalog[:] = [{"id": "fixture"}]
requests.clear()
overflow_at = 2
steps = [("shell", {"command": "echo done >> overflow-count"})]
t = Terminal()
exchange(t, "Record one completion and report the result.")
assert len(requests) == 3
assert any(m["role"] == "tool" for m in requests[1]["messages"])
retry = requests[2]["messages"]
assert any(m["role"] == "user" and "Record one completion" in m["content"] for m in retry)
assert retry[1]["role"] == "user" and retry[1]["content"].startswith("<compacted_conversation>")
assert "Tool call call0: shell" in retry[1]["content"]
assert not any(m["role"] == "tool" for m in retry)
assert (repo / "overflow-count").read_text() == "done\n"
calls, = recorded_calls(t.status(1, True))
assert [(r["purpose"], r["outcome"]) for r in calls[:3]] == [("turn", "completed"), ("turn", "failed"), ("compaction", "completed")]
assert calls[1]["failure"] == "request_too_large" and calls[-1]["finish"] == "stop"
assert [r["after_tool_step_count"] for r in calls] == [0] + [1] * (len(calls) - 1)
t.close(terminate=True)
overflow_at = None
t = Terminal(True)
exchange(t, "Continue after the recovered request.")
assert "Tool call call0: shell" in json.dumps(requests[-1]["messages"])
assert (repo / "overflow-count").read_text() == "done\n"
t.close(terminate=True)

# A small known window triggers a checkpoint between complete tool batches,
# including when there is only one user prompt in the session.
chat_catalog[:] = [{"id": "fixture", "context_window": 5300}]
requests.clear()
steps = [("read_file", {"path": "large.txt"}), ("read_file", {"path": "AGENTS.md"})]
t = Terminal()
exchange(t, "Read both files in this turn.")
messages = requests[-1]["messages"]
assert len(requests) == 3
assert any(m["role"] == "user" and m["content"] == "Read both files in this turn." for m in messages)
assert any("Tool call call0: read_file" in (m.get("content") or "") for m in messages)
assert [m["tool_call_id"] for m in messages if m["role"] == "tool"] == ["call1"]
t.close(terminate=True)

# Force two manual checkpoints. The second can fold the first while the
# reopened session can still retrieve the earlier turn, call and ledger.
chat_catalog[:] = [{"id": "fixture"}]
requests.clear()
steps = [("read_file", {"path": "large.txt"})]
t = Terminal()
exchange(t, "First archived turn: inspect the large file.")
exchange(t, "Second archived turn: retain the decision.")
exchange(t, "Keep this turn live.")
summary_requests.clear()
summary_replies[:] = [
    'Inspected the file.\nTurn 1\nIn between: Read the large file.\nRules:\nR1 (M1): "inspect the large file."\nFacts:\nF1 (T1): original result is archived.\nOpen:\nO1 (M1): verify the contents.',
    'Earlier: Inspected the file.\nDecision recorded.\nStatus:\nS1 (M2): verification finished; replaces O1.',
]
for _ in range(2):
    t.send(b"/compact")
    t.expect(b"Context compacted (")
    t.expect(b"gx> ")
t.close(terminate=True)
requests.clear()
assert len(summary_requests) == 2
assert "Earlier compaction (saved as L1)" in json.dumps(summary_requests[1])
assert "First archived turn" in json.dumps(summary_requests[1])
steps = [("read_tool_result", {"request": {"search": ["end of complete result", "Second archived turn"]}}),
         ("read_tool_result", {"handle": "l1"}),
         ("read_tool_result", {"request": {"handle": "M1"}}),
         ("read_tool_result", {"handle": "T1", "query": "end of complete result"})]
t = Terminal(True)
exchange(t, "Inspect the saved records.")
assert b"Re-reading 3 earlier results" in t.output
assert b"Re-read 3 earlier results from before compaction" in t.output
sent = requests[0]["messages"]
assert "First archived turn" not in json.dumps(sent)
assert "Second archived turn" in json.dumps(sent) and "L1" in json.dumps(sent)
checkpoint = next(m["content"] for m in sent if "Rules of the session:" in (m["content"] or ""))
assert 'R1 (M1): "inspect the large file."' in checkpoint
assert "O1 (M1): verify the contents. (replaced by S1)" in checkpoint
assert "S1 (M2): verification finished; replaces O1." in checkpoint
assert "F1 (T1):" not in checkpoint and "[check:" not in checkpoint
assert "R2 F2 D1 S1 O2" in json.dumps(summary_requests[1])
records = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
found = records.pop(0)
assert "<saved_search" in found and "T1 read_file" in found and "M2 turn" in found
assert "L1 earlier compaction" in records[0] and "First archived turn" in records[0]
assert "F1 (T1): original result is archived." in records[0]
assert "M1 turn" in records[1] and "[T1 read_file]" in records[1]
assert "end of complete result" in records[2] and "(no matches)" not in records[2]
t.close(terminate=True)
t = Terminal(True, first_output=b"Re-read 3 earlier results from before compaction")
t.close(terminate=True)


# Ask can reopen the same compacted session and keeps failures visible.
requests.clear()
steps = [("read_tool_result", {"handle": "T1"}), ("read_tool_result", {"request": json.dumps({"handle": "M1"})}),
         ("read_tool_result", {"handle": "T99999"}), ("read_tool_result", {"handle": "L1"})]
t = Terminal(flags=("ask", "--resume", "last", "--yolo", "--no-color", "Review the archived records."),
             first_output=b"gx ask --help", extra_env={"TERM": "xterm-256color"})
t.expect(b"Reopened earlier read of large.txt")
t.expect(b"Re-reading 2 earlier results")
t.expect(b"Re-read 2 earlier results from before compaction")
t.expect(b"Couldn't reopen an earlier tool call")
t.expect(b"Reopened an earlier summary")
t.expect(b"Session continued.")
t.close(finished=True)

requests.clear()
steps = [("read_tool_result", {"search": "complete result"})]
t = Terminal()
exchange(t, "Search the new session.")
assert "(no saved turns or tool calls match)" in requests[-1]["messages"][-1]["content"]
t.close(terminate=True)

# A shell completing the tool protocol with a nonzero exit code is a failed
# command. A model-written success claim must remain qualified after resume.
requests.clear()
steps = [("shell", {"command": "exit 7"})]
t = Terminal()
exchange(t, "Run the failing command.")
exchange(t, "Keep this recent turn.")
summary_replies[:] = [
    "Turn 1\nIn between: Checked the command.\nT1 (shell): tests passed.\n"
    "Facts:\nF1 (T1): logged the result in invented.txt."
]
t.send(b"/compact")
t.expect(b"Context compacted (")
t.expect(b"gx> ")
t.close(terminate=True)
t = Terminal(True)
exchange(t, "Inspect the checkpoint after the failure.")
checkpoint = next(m["content"] for m in requests[-1]["messages"] if "Facts of the session:" in (m["content"] or ""))
assert "Assistant 1, in between: Checked the command." in checkpoint
assert "(T1): tests passed. [check: T1 failed]" in checkpoint
assert "[check: not in the saved turns or tool calls: invented.txt]" in checkpoint
t.close(terminate=True)

# A missing work note gets exactly one targeted follow-up. Transport failure
# on this optional request must still leave the first checkpoint resumable.
for follow_reply in ["Turn 1\nIn between: Recovered the missing work note.\nT1: read the input file.", None]:
    requests.clear()
    steps = [("read_file", {"path": "large.txt"})]
    t = Terminal()
    exchange(t, "Read the file to capture the source.")
    exchange(t, "Retain this recent raw prompt.")
    summary_requests.clear()
    summary_replies[:] = ["Primary summary survives.", follow_reply]
    t.send(b"/compact")
    t.expect(b"Context compacted (")
    t.expect(b"gx> ")
    t.close(terminate=True)
    assert len(summary_requests) == 2 and not summary_replies
    follow_prompt = summary_requests[1]["messages"][-1]["content"]
    assert "missing In between: note for Turn 1" in follow_prompt
    assert "T1 read_file" in follow_prompt and "Retain this recent raw prompt." not in follow_prompt
    t = Terminal(True)
    exchange(t, "Inspect the saved first summary.")
    checkpoint = next(m["content"] for m in requests[-1]["messages"] if "Work summary: Primary summary survives." in (m["content"] or ""))
    assert ("Recovered the missing work note." in checkpoint) == (follow_reply is not None)
    t.close(terminate=True)

# Esc cancels a manual summary after its notice and leaves both turns
# available verbatim on resume. An empty session has nothing to warn about.
requests.clear()
steps = []
t = Terminal(flags=("--model", "azure/gpt-5.4-mini"))
t.send(b"/compact")
t.expect(b"No context to compact.")
t.expect(b"gx> ")
t.expect(b"\x1b]7501;state=idle:app=gx\x1b\\")
assert b"saved thinking" not in t.output
exchange(t, "First uncompacted turn.")
exchange(t, "Second uncompacted turn.")
for replies, message in [
    ([401], b"Check authentication and try /compact again."),
    ([400] * 4, b"Choose a model with a larger context window."),
    ([""], b"Compaction failed. Try /compact again."),
]:
    summary_replies[:] = replies
    t.send(b"/compact")
    t.expect(message)
    t.expect(b"gx> ")
    assert not summary_replies
    os.write(t.fd, b"\x1b")
    t.expect(b"\r\x1b[Jazure/gpt-5.4-mini  gx> ")
held, release = threading.Event(), threading.Event()
write_notes = threading.Event()
prior_notices = t.output.count(b"saved thinking")
summary_replies[:] = [(held, write_notes, release)]
t.send(b"/compact")
t.expect(b"Compaction can drop the saved thinking of azure/gpt-5.4-mini")
t.expect(b"Press Esc to cancel.")
try:
    t.wait_for(held.is_set, "provider received the request")
    t.expect("• Compacting 1% (".encode())
    write_notes.set()
    t.expect("• Compacting 99% (".encode())
    os.write(t.fd, b"\x1b")
    t.expect("• Stopping compaction (".encode())
    t.expect(b"Compaction cancelled. Try /compact again when ready.")
    t.expect(b"gx> ")
    t.expect(b"\x1b]7501;state=idle:app=gx\x1b\\")
    assert t.output.count(b"saved thinking") == prior_notices + 1 and b"Context compacted (" not in t.output
    os.write(t.fd, b"kept draft")
    t.expect(b"gx> kept draft")
    os.write(t.fd, b"\x1b")
    t.expect(b"\r\x1b[Jazure/gpt-5.4-mini  gx> kept draft")
    assert b"esc again to clear" not in t.output
finally:
    write_notes.set()
    release.set()
t.close(terminate=True)
t = Terminal(True)
exchange(t, "Resume after the cancelled summary.")
assert [m["content"].partition("\n\n<fx-context-update>")[0] for m in requests[-1]["messages"] if m["role"] == "user"] == [
    "First uncompacted turn.", "Second uncompacted turn.", "Resume after the cancelled summary."]
t.close(terminate=True)

# Repeated limits use the last value and truncate at a complete line.
(repo / "AGENTS.md").write_text("KEEP RULE\nOMIT RULE\n")
requests.clear()
steps = []
t = Terminal(flags=("--context-limit", "project_instruction_file_bytes=off",
                    "--context-limit=project_instruction_file_bytes=12"))
exchange(t, "Inspect instruction limits.")
system = requests[-1]["messages"][0]["content"]
assert "KEEP RULE" in system and "OMIT RULE" not in system
assert 'action="truncated"' in system and 'effective_bytes="12"' in system
t.close(terminate=True)

skill_dir = repo / ".gx" / "skills" / "gx-bounds"
skill_dir.mkdir(parents=True)
(skill_dir / "SKILL.md").write_text("---\nname: gx-bounds\ndescription: Reference details\n---\nRead reference.txt.")
(skill_dir / "reference.txt").write_text("abé\nxyz\nlast line\n", encoding="utf-8")
named = {"name": "gx-bounds", "resource": "reference.txt"}
requests.clear()
steps = [("skill", named), ("skill", dict(named, offset=5)),
         ("skill", {"location": ".gx/skills/gx-bounds/SKILL.md", "resource": "reference.txt"})]
t = Terminal(flags=("--context-limit", "skill_description_bytes=3",
                    "--context-limit", "skill_catalog_bytes=8000",
                    "--context-limit", "skill_chunk_bytes=6",
                    "--context-limit", "skill_file_bytes=10"))
exchange(t, "Read the bounded skill resource.")
system = requests[-1]["messages"][0]["content"]
assert "- gx-bounds: Ref\n" in system and "Reference details" not in system
parts = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
assert len(parts) == 3 and 'next_offset="5"' in parts[0] and "abé\n" in parts[0]
assert 'next_offset="9"' in parts[1] and "xyz\n" in parts[1] and "blocked_remainder" in parts[1]
assert "blocked_remainder" in parts[2] and "last line" not in "".join(parts)
t.close(terminate=True)

requests.clear()
steps = []
t = Terminal(flags=("--context-limit", "skill_catalog_bytes=0"))
exchange(t, "Inspect the empty catalog.")
assert "<toolbox>" not in requests[-1]["messages"][0]["content"]
t.close(terminate=True)

# Port the fx global/workspace/CLI precedence fixture. Each source wins for
# a different key and the model sees the origin of each truncated read.
profile_settings = repo.parent / "state" / "settings.json"
profile_settings.write_text(json.dumps({
    "context_limits": {"project_instruction_file_bytes": "off", "skill_chunk_bytes": 6},
    "workspaces": {
        str(repo.resolve()): {"context_limits": {"project_instruction_file_bytes": 12, "skill_description_bytes": 1}},
        str(repo.parent): {"context_limits": {"skill_catalog_bytes": 0}},
    },
}))
requests.clear()
steps = [("skill", named)]
t = Terminal(flags=("--context-limit", "skill_description_bytes=3",))
exchange(t, "Check saved context limits.")
messages = requests[-1]["messages"]
system = messages[0]["content"]
assert "KEEP RULE" in system and "OMIT RULE" not in system
assert 'source="workspace settings"' in system and "- gx-bounds: Ref\n" in system
chunk = next(m["content"] for m in messages if m["role"] == "tool")
assert 'next_offset="5"' in chunk and 'source="global settings"' in chunk
t.close(terminate=True)

group = configure("get", "context_limits")["entries"]
assert {e["key"]: e["value"] for e in group} == {
    "context_limits.project_instruction_file_bytes": 12,
    "context_limits.skill_chunk_bytes": 6,
    "context_limits.skill_description_bytes": 1,
}
limit_key = "context_limits.project_instruction_file_bytes"
assert configure("get", limit_key, "--global")["entries"][0]["value"] == "off"
saved = configure("get", limit_key, "--workspace")["entries"][0]
assert saved["origin"] == "workspace" and saved["workspace"] == str(repo.resolve())
printed = subprocess.check_output([binary, "config", "get", limit_key, "--show-origin"], cwd=repo, env=env, text=True)
assert printed.strip() == f"workspace:{repo.resolve()}\t12"
all_limits = [e for e in configure("list")["entries"] if e["key"] == limit_key]
assert [e["value"] for e in all_limits] == ["off", 12]
refused = subprocess.run([binary, "config", "set", limit_key, "10", "--json"], cwd=repo, env=env, capture_output=True)
assert refused.returncode == 2 and json.loads(refused.stdout)["code"] == "RefusedConfigSetting"

profile_settings.write_text('{"context_limits":{"skill_chunk_bytes":false}}')
assert configure("get", "context_limits.skill_chunk_bytes")["entries"][0]["value"] is False
requests.clear()
steps = []
t = Terminal(flags=("ask", "--no-save", "ping"), first_output=b"Session continued.")
t.close(finished=True)
assert b"invalid_context_limits" in t.output and len(requests) == 1

profile_settings.unlink()
skill_file = skill_dir / "SKILL.md"
skill_file.write_text("---\nname: gx-bounds\ndescription: explicit fixture\n---\n" + "Instruction line.\n" * 1500 + "ORIGINAL_SKILL_TAIL\n")
requests.clear()
steps = []
t = Terminal()
exchange(t, "/gx-bounds inspect the test")
assert b"Loaded skill gx-bounds" in t.output
first = requests[0]["messages"][-1]
assert first["role"] == "user" and first["content"].startswith("/gx-bounds inspect the test\n\nExplicitly invoked")
assert 'complete="true"' in first["content"] and "ORIGINAL_SKILL_TAIL" in first["content"]
t.close(terminate=True)
skill_file.write_text(skill_file.read_text().replace("ORIGINAL_SKILL_TAIL", "MODIFIED_SKILL_TAIL"))
t = Terminal(True)
exchange(t, "Do not use $gx-bounds this turn.")
users = [m["content"] for m in requests[-1]["messages"] if m["role"] == "user"]
assert users == [first["content"], "Do not use $gx-bounds this turn."]
exchange(t, "Please use the gx bounds skill.")
assert "MODIFIED_SKILL_TAIL" in requests[-1]["messages"][-1]["content"]
t.close(terminate=True)

requests.clear()
t = Terminal(flags=("--context-limit", "skill_chunk_bytes=16"))
exchange(t, "Use $gx-bounds.")
blocked = requests[0]["messages"][-1]["content"]
assert 'action="blocked"' in blocked and "MODIFIED_SKILL_TAIL" not in blocked
t.close(terminate=True)
duplicate = repo / ".agents" / "skills" / "duplicate" / "SKILL.md"
duplicate.parent.mkdir(parents=True)
duplicate.write_text("---\nname: gx-bounds\ndescription: duplicate fixture\n---\nDUPLICATE_SKILL_BODY")
requests.clear()
t = Terminal()
exchange(t, "Apply $gx-bounds.")
assert b"Could not load gx-bounds: ambiguous name" in t.output
assert b"Retry with the name and one advertised location" not in t.output
os.write(t.fd,b"\x0f")
t.expect(b"Full transcript")
t.expect(b"Retry with the name")
os.write(t.fd,b"\x0f")
t.expect(b"\x1b[?1049l")
ambiguous = requests[0]["messages"][-1]["content"]
assert 'Skill "gx-bounds" is ambiguous' in ambiguous and "MODIFIED_SKILL_TAIL" not in ambiguous and "DUPLICATE_SKILL_BODY" not in ambiguous
system = requests[0]["messages"][0]["content"]
locations = re.findall(r"^- gx-bounds \(open as ([^)]+)\)", system, re.MULTILINE)
assert len(set(locations)) == 2 and all(loc.startswith("skill:") and loc in ambiguous for loc in locations)
requests.clear()
steps = [("toolbox", {"search": "gx-bounds duplicate fixture", "limit": 1})]
exchange(t, "Find the duplicate fixture.")
tools = [item["function"]["name"] for item in requests[0]["tools"]]
assert "toolbox" in tools and "skill" not in tools and "capability_search" not in tools
search = json.loads(requests[-1]["messages"][-1]["content"])
assert search["counts"] == {"skills": 1, "mcp_tools": 0}
assert search["total_matches"]["skills"] == 2 and search["mcp_state"] == "unavailable"
assert search["skills"][0]["location"] == str(duplicate.parent)
assert "DUPLICATE_SKILL_BODY" not in json.dumps(search)
requests.clear()
steps = [("toolbox", {"open": search["skills"][0]["location"]})]
exchange(t, "Open the second advertised copy.")
result = requests[-1]["messages"][-1]["content"]
assert "DUPLICATE_SKILL_BODY" in result and "MODIFIED_SKILL_TAIL" not in result
duplicate.unlink()
requests.clear()
steps = [("toolbox", {"open": locations[0]})]
exchange(t, "Try the previous catalog location.")
assert "stale skill location" in requests[-1]["messages"][-1]["content"]
steps = []
t.close(terminate=True)

protocol = "codex"
requests.clear()
t = Terminal()
exchange(t, "Use $gx-bounds twice: $gx-bounds.")
assert len(requests) == 1
user_items = [item for item in requests[0]["input"] if item.get("role") == "user"]
assert len(user_items) == 1 and json.dumps(user_items[0]).count("MODIFIED_SKILL_TAIL") == 1
t.close(terminate=True)

protocol = "chat"
store = tmp / "external-store"
external = store / "external-workflow"
external.mkdir(parents=True)
(external / "SKILL.md").write_text("---\nname: external-workflow\n---\nEXTERNAL_WORKFLOW_BODY")
external_link = repo / ".agents" / "skills" / "external-workflow"
external_link.symlink_to(external, target_is_directory=True)
for profile, allowed in [
    ({"context_limits": {}}, False),
    ({"skill_symlink_authorities": [str(store)]}, True),
    ({"skill_symlink_authorities": [str(store)], "workspaces": {str(repo.resolve()): {"skill_symlink_authorities": []}}}, False),
    ({"workspaces": {str(repo.resolve()): {"skill_symlink_authorities": [str(store)]}}}, True),
]:
    # A repository-controlled project setting cannot authorize the external store.
    (repo / ".gx.json").write_text(json.dumps({"skill_symlink_authorities": [str(store)]}))
    profile_settings.write_text(json.dumps(profile))
    requests.clear()
    t = Terminal()
    exchange(t, "Use $external-workflow.")
    user_message = requests[0]["messages"][-1]["content"]
    assert ("EXTERNAL_WORKFLOW_BODY" in user_message) == allowed
    assert (b"authorize its external location" in t.output) == (not allowed)
    t.close(terminate=True)

authority_key = "skill_symlink_authorities"
setting = configure("get", authority_key)["entries"][0]
assert setting["origin"] == "workspace" and setting["value"] == [str(store)]
printed = subprocess.check_output([binary, "config", "get", authority_key], cwd=repo, env=env, text=True)
assert json.loads(printed) == [str(store)]
profile_settings.write_text(json.dumps({authority_key: ["relative/skill-store"]}))
assert configure("get", authority_key)["entries"][0]["value"] == ["relative/skill-store"]
result = subprocess.run([binary, "status", "--json"], cwd=repo, env=env, capture_output=True)
assert result.returncode == 0 and b"invalid_skill_symlink_authorities" in result.stderr
requests.clear()
t = Terminal(flags=("ask", "--no-save", "Use $external-workflow."), first_output=b"Session continued.")
t.close(finished=True)
assert b"invalid_skill_symlink_authorities" in t.output
assert "EXTERNAL_WORKFLOW_BODY" not in str(requests[0]["messages"])
# A partially valid list cannot authorize any of its entries.
profile_settings.write_text(json.dumps({authority_key: [str(store), "relative/skill-store"]}))
requests.clear()
t = Terminal()
exchange(t, "Use $external-workflow.")
assert "EXTERNAL_WORKFLOW_BODY" not in str(requests[0]["messages"])
assert b"authorize its external location" in t.output
t.close(terminate=True)
profile_settings.write_text("{}")
os.environ["GX_SKILL_SYMLINK_AUTHORITIES"] = os.pathsep.join(["relative/path", str(store)])
requests.clear()
t = Terminal()
exchange(t, "Use $external-workflow.")
assert "EXTERNAL_WORKFLOW_BODY" in requests[0]["messages"][-1]["content"]
t.close(terminate=True)

# Port fx's non-connecting MCP inventory and project approval fixtures.
mcp_env = dict(os.environ, GX_HOME=str(repo.parent / "state"))
mcp_file = Path(mcp_env["GX_HOME"]) / "mcp.json"
project_file = repo / ".mcp.json"
marker = repo / "mcp-process-started"
mcp_file.write_text(json.dumps({"mcpServers": {
    "local": {"command": "touch", "args": [str(marker)]},
    "off": {"command": "false", "enabled": False},
    "keyed": {"type": "http", "url": "https://example.invalid", "bearer_token_env": "GX_FIXTURE_MISSING_TOKEN"},
    "old": {"type": "sse", "url": "https://example.invalid"},
}}))
project_file.write_text(json.dumps({"mcpServers": {
    "local": {"command": "false"},
    "project-docs": {"command": "touch", "args": [str(marker)]},
    "missing": {"command": "sensitive-prefix-${GX_FIXTURE_UNSET}"},
}}))
# Browsing and cancelling approval must leave the project command dormant.
t = Terminal()
t.send(b"/mcp")
t.expect(b"MCP servers")
os.write(t.fd, b"project-docs\r")
t.expect(b"Tools need project approval.")
os.write(t.fd, b"\r")
t.expect(b"Approve project-docs?")
t.expect(b"mcp-process-started")
os.write(t.fd, b"\x1b")
t.expect(b"Tools need project approval.")
os.write(t.fd, b"\x1b")
t.expect(b"MCP servers")
os.write(t.fd, b"\x1b")
t.expect(b"gx> ")
t.close()
assert not marker.exists()
# Server-name completion reads inventory and respects project scope.
t = Terminal()
os.write(t.fd, b"/mcp approve ")
t.expect("❯ approve project-docs".encode())
os.write(t.fd, b"\t")
t.expect(b"gx> /mcp approve project-docs")
os.write(t.fd, b"\x15")
t.close()
assert not marker.exists()
def mcp(*args, check=True):
    return subprocess.run([binary, "mcp", *args], cwd=repo, env=mcp_env, text=True,
                          capture_output=True, check=check)
listed = json.loads(mcp("list", "--json").stdout)["servers"]
assert [(s["name"], s["status"]) for s in listed] == [
    ("local", "not_started"), ("off", "disabled"), ("keyed", "missing_env"),
    ("old", "not_supported"), ("project-docs", "waiting_for_approval"), ("missing", "waiting_for_approval")]
assert listed[4]["file"] == str(project_file) and listed[4]["tools"] is None
assert "needs $GX_FIXTURE_MISSING_TOKEN" in mcp("list").stdout
bad = mcp("list", "extra", "--json", check=False)
assert bad.returncode == 2 and not bad.stderr and json.loads(bad.stdout)["code"] == "InvalidLocalSurfaceArgs"
for verb, options, message in (
    ("show", ["--json"], "gx mcp show needs one server NAME."),
    ("show", ["docs", "extra", "--json"], "gx mcp show needs one server NAME."),
    ("show", ["--oops", "--json"], "unknown flag --oops"),
    ("list", ["--json", "--", "name"], "gx mcp list takes no command after --."),
):
    bad = mcp(verb, *options, check=False)
    assert bad.returncode == 2 and not bad.stderr
    assert json.loads(bad.stdout) == {"kind": "mcp_" + verb, "code": "InvalidLocalSurfaceArgs", "error": message}
bad = mcp("show", "--", "--json", check=False)
assert bad.returncode == 2 and not bad.stdout and "takes no command after --" in bad.stderr
assert mcp("show", "--help").stdout == "usage: gx mcp show NAME [--json]\n"
assert mcp("list", "-h").stdout == "usage: gx mcp list [--json]\n"
bad = mcp("show", "--", "--help", check=False)
assert bad.returncode == 2 and not bad.stdout
agent_env = dict(mcp_env, AI_AGENT="gx")
settings_before = profile_settings.read_bytes()
for target in ("project-docs", "--all"):
    refused = subprocess.run([binary, "mcp", "approve", target], cwd=repo, env=agent_env,
                             text=True, capture_output=True)
    assert refused.returncode == 1 and not refused.stdout
    assert refused.stderr == "gx mcp approve needs a person, so it does not run inside gx's own agent.\n"
    assert profile_settings.read_bytes() == settings_before
nested = Terminal(extra_env={"AI_AGENT": "gx"})
nested.send(b"/mcp approve project-docs")
nested.expect(b"approve needs a person")
nested.close(terminate=True)
assert json.loads(mcp("list", "--json").stdout)["servers"][4]["status"] == "waiting_for_approval"
subprocess.run([binary, "mcp", "reject", "project-docs"], cwd=repo, env=agent_env, check=True)
mcp("approve", "--all")
after = mcp("list", "--json")
assert "sensitive-prefix" not in after.stderr and "GX_FIXTURE_UNSET" in after.stderr
assert [(s["name"], s["status"]) for s in json.loads(after.stdout)["servers"]][-1] == ("project-docs", "rejected")
t = Terminal()
t.send(b"/mcp approve project-docs")
t.expect(b"Approved project-docs")
t.send(b"/mcp list")
t.expect(b"project-docs")
t.close(terminate=True)
assert json.loads(mcp("list", "--json").stdout)["servers"][-1]["status"] == "not_started"
assert not marker.exists()
project_file.unlink()
held = mcp("show", "off", "--json", check=False)
assert held.returncode == 1 and not held.stderr and json.loads(held.stdout)["status"] == "disabled"
assert not marker.exists()
wire = tmp / "mcp-wire"
fixture_dir = tmp / "server cwd"
fixture_dir.mkdir()
mcp_env["GX_FIXTURE_PRIVATE"] = "private"
mcp_env["GX_FIXTURE_SCRIPT"] = str(root / "tests/integration/mcp_stdio.py")
bad_list = {"bad-list-version": "the answer is not a readable tool list",
            "bad-list-duplicate": "a field is written twice",
            "bad-list-truncated": "the answer is not a readable tool list",
            "bad-list-no-tools": "the answer is not a readable tool list",
            "bad-list-url": "the server answered the list with an error",
            "bad-list-error": "the server answered the list with an error"}
for mode in ("modern", "legacy", "refuse", *bad_list, "partial-ack", "cursor-restart", "cursor-refused", "cursor-repeat", "cursor-change", "catalog-validation", "catalog-large", "stall"):
    wire.write_text("")
    cfg = {"command": sys.executable, "args": ["${GX_FIXTURE_SCRIPT}"], "cwd": str(fixture_dir),
           "env": {"MODE": mode, "WIRE": str(wire), "EXPECTED_DIR": str(fixture_dir)}}
    if mode == "stall":
        cfg["startup_timeout_ms"] = 200
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    result = mcp("show", "fixture", "--json", check=False)
    shown = json.loads(result.stdout)
    assert not result.stderr
    if mode == "stall":
        assert result.returncode == 1 and shown["status"] == "failed" and "deadline" in shown["error"]
        continue
    assert result.returncode == 0 and shown["status"] == "ready"
    assert shown["version"] == ("2025-03-26" if mode == "legacy" else "2026-07-28")
    if mode in bad_list:
        assert shown["tools_error"] == bad_list[mode] and not shown["tools"], (mode, shown)
        continue
    if mode == "catalog-validation":
        assert shown["tools"] == [{"name": "echo", "description": "kept"}]
        assert shown["tools_left_out"] == {"count": 5, "reason": "more than one reason"}
        continue
    if mode == "catalog-large":
        assert [tool["name"] for tool in shown["tools"]] == [f"tool{k}" for k in range(4100)]
        assert shown["tools_error"] is None and shown["tools_left_out"] is None
        continue
    if mode.startswith("cursor-"):
        names = [tool["name"] for tool in shown["tools"]]
        expected = {"cursor-change": ["page1"], "cursor-restart": ["page3", "page4"], "cursor-refused": [],
                    "cursor-repeat": [f"page{i}" for i in range(1, 101)]}
        assert names == expected[mode], (mode, names)
        assert wire.read_text().splitlines().count("tools/list") == {"cursor-repeat": 100, "cursor-change": 1}.get(mode, 4)
        assert shown["tools_error"] == ("the server answered the list with an error" if mode == "cursor-refused" else None)
        continue
    if mode == "refuse":
        assert shown["tools_error"] == "a field is written twice" and not shown["tools"]
        continue
    assert shown["tools"] == [{"name": k, "description": "Echo text."} for k in ("echo", "second")]
    assert shown["tools_left_out"] == {"count": 1, "reason": "a name is used by two tools"}
    handshake = ["initialize", "notifications/initialized"] if mode == "legacy" else ["subscriptions/listen"]
    ending = ["notifications/cancelled"] if mode == "partial-ack" else []
    assert wire.read_text().splitlines() == ["server/discover", *handshake, "tools/list", "tools/list", *ending]
# Interrupt a live discovery and return to the same terminal session.
wire.write_text("")
cfg["startup_timeout_ms"] = 30000
cfg["args"] = [str(root / "tests/integration/mcp_stdio.py")]
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
t = Terminal()
t.send(b"/mcp show fixture")
t.wait_for(lambda: wire.read_text().startswith("server/discover"), "MCP discovery before interrupt")
os.write(t.fd, b"\x03")
t.expect(b"Interrupted.")
t.send(b"/mcp list")
t.expect(b"not started")
t.close(terminate=True)
# Use the same negotiated process for toolbox discovery and execution.
protocol = "chat"
alias = "mcp_fixture_echo"
typed = {"text": "hello", "count": 3, "items": ["x", 2]}
for mode in ("modern", "legacy"):
    wire.write_text("")
    cfg["env"]["MODE"] = mode
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    requests.clear()
    steps = [("toolbox", {"search": "Handbook catalog", "server": "fixture", "limit": 1}),
             ("toolbox", {"open": alias, "kind": "tool"}),
             ("toolbox", {"run": alias, "arguments": typed})]
    extra = ("--context-limit", "mcp_server_instructions_bytes=10") if mode == "legacy" else ()
    t = Terminal(flags=("--full-access", *extra))
    exchange(t, "Find the fixture echo tool, inspect it, and call it.")
    messages = requests[-1]["messages"]
    outputs = [json.loads(m["content"]) for m in messages if m["role"] == "tool"]
    found = outputs[0]["mcp_tools"][0]
    assert found["name"] == alias and found["arguments"]["type"] == "object"
    assert outputs[0]["counts"]["mcp_tools"] == 1 and outputs[0]["next_cursor"]
    assert found["description"] == " Echo text.&#x0a;More." and found["usage"] == ["mcp", "fixture", "echo"]
    assert outputs[1]["name"] == alias
    description = outputs[1]["description"]
    assert description.startswith(" Echo text.&#x0a;More.\n\nServer instructions: Handbook&#x0a;")
    if mode == "legacy":
        assert 'action="truncated"' in description and 'effective_bytes="10" source="command line"' in description
        assert "catalog" not in description
    else:
        assert description.endswith("Use &lt;catalog&gt; &amp; café.")
        schema_json = json.dumps({"type":"function", "name":alias, "description":description, "inputSchema":found["arguments"]},
                                 ensure_ascii=False, separators=(",", ":"))
        selected_bytes = len(schema_json.encode())
    assert outputs[2] == {"server": "fixture", "tool": alias,
                          "result": {"content": [{"type": "text", "text": "STDIO_ECHO_OK"}], "isError": False}}
    assert wire.read_text().count("server/discover") == 1 and wire.read_text().count("tools/call") == 1
    assert all(r["tools"] == requests[0]["tools"] for r in requests)
    assert "MCP servers\n- fixture\n" in messages[0]["content"]
    t.close(terminate=True)

# A progress notification must reach the terminal before the tool can finish.
for surface, mode in (("terminal", "progress"), ("ask-json", "legacy-progress")):
    for name in ("first-progress", "seen"):
        (fixture_dir / name).unlink(missing_ok=True)
    cfg["env"]["MODE"] = mode
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    steps = [("toolbox", {"open": alias}), ("toolbox", {"run": alias, "arguments": typed})]
    requests.clear()
    if surface == "terminal":
        t = Terminal(flags=("--full-access",))
        t.send(b"Show the tool progress.")
        t.expect(b"MCP progress 0.00/2.00")
    else:
        t = Terminal(flags=("ask", "--json", "--no-save", "--full-access", "Show the tool progress."),
                     first_output=b"MCP progress 0.00/2.00")
    (fixture_dir / "first-progress").touch()
    t.expect(b"Checked?files")
    (fixture_dir / "seen").touch()
    t.expect(b"Session continued.")
    t.close(finished=surface == "ask-json")

# Search measures the compact input schema. Opening and executing measure the complete
# selected function, including the UTF-8 description, instructions and JSON envelope.
cfg["env"]["MODE"] = "modern"
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
for budget in (selected_bytes, selected_bytes - 1, 1):
    wire.write_text("")
    requests.clear()
    steps = [("toolbox", {"search":"echo", "server":"fixture", "limit":1}),
             ("toolbox", {"open":alias}), ("toolbox", {"run":alias, "arguments":typed})]
    t = Terminal(flags=("--full-access", "--context-limit", f"mcp_selected_schema_bytes={budget}"))
    exchange(t, "Search, open and run the fixture under the configured schema limit.")
    results = [json.loads(m["content"]) for m in requests[-1]["messages"] if m["role"] == "tool"]
    row = results[0]["mcp_tools"][0]
    if budget == 1:
        assert row["open_for_arguments"] and "arguments" not in row
    else:
        assert row["arguments"] == {"type":"object"}
    if budget == selected_bytes:
        assert results[1]["name"] == alias and "result" in results[2]
        assert wire.read_text().splitlines().count("tools/call") == 1
    else:
        expected = {"name":"mcp_selected_schema_bytes", "tool":alias, "action":"rejected",
                    "observed_bytes":selected_bytes, "effective_bytes":budget, "source":"command line",
                    "override":"--context-limit mcp_selected_schema_bytes=BYTES|off"}
        assert results[1] == results[2] == {"context_limit_rejection":expected}, results
        assert "tools/call" not in wire.read_text()
    t.close(terminate=True)

# A cold run applies the profile setting before sending tools/call. An explicit
# launch override can lift it even when the profile rejects every schema.
saved_profile = profile_settings.read_bytes()
settings = json.loads(saved_profile)
settings.setdefault("context_limits", {})["mcp_selected_schema_bytes"] = 0
profile_settings.write_text(json.dumps(settings))
for override in ((), ("--context-limit", "mcp_selected_schema_bytes=off")):
    wire.write_text("")
    requests.clear()
    steps = [("toolbox", {"run":alias, "arguments":typed})]
    t = Terminal(flags=("--full-access", *override))
    exchange(t, "Call the fixture directly.")
    output = json.loads(requests[-1]["messages"][-1]["content"])
    if override:
        assert "result" in output and wire.read_text().splitlines().count("tools/call") == 1
    else:
        assert output["context_limit_rejection"]["source"] == "global settings"
        assert "tools/call" not in wire.read_text()
    t.close(terminate=True)
profile_settings.write_bytes(saved_profile)

# Page and row limits are independent. A truncated description never splits
# a UTF-8 character or an encoded entity. Resume immediately after the rows shown.
cfg["env"]["MODE"] = "search-page"
mcp_file.write_text(json.dumps({"mcpServers":{"fixture":cfg}}))
search_entries = {"search":"", "server":"fixture", "limit":8}
def next_entries(request):
    previous = json.loads(request["messages"][-1]["content"])
    return dict(search_entries, cursor=previous["next_cursor"])
for budget in (1100, 0):
    requests.clear()
    steps = [("toolbox", search_entries), ("toolbox", next_entries)]
    t = Terminal(flags=("--full-access", "--context-limit", "mcp_description_bytes=7",
                        "--context-limit", f"mcp_search_result_bytes={budget}"))
    exchange(t, "List the fixture tools and continue the search.")
    first, second = [json.loads(m["content"]) for m in requests[-1]["messages"] if m["role"] == "tool"]
    items = first["mcp_tools"]
    omitted = first["mcp_context_limit"]
    assert first["total_matches"]["mcp_tools"] == 8
    assert omitted["omitted_count"] == 8-len(items) and omitted["source"] == "command line"
    assert omitted["observed_bytes"] > omitted["effective_bytes"] == budget
    if budget:
        assert 0 < len(items) < 8 and items[0]["description"] == "café"
        assert items[0]["context_limit"]["name"] == "mcp_description_bytes"
        assert items[0]["context_limit"]["observed_bytes"] == len(("café&lt;context&gt;" * 8).encode())
        assert second["mcp_tools"][0]["name"] == f"mcp_fixture_entry{len(items)}"
    else:
        assert items == [] and second == first
    t.close(terminate=True)

# The relevance corpus is the visible catalog. A single weak description
# token is insufficient, while complete identities and pairs of terms qualify.
cfg["env"]["MODE"] = "ranking"
mcp_file.write_text(json.dumps({"mcpServers":{"fixture":cfg}}))
cases = [
    ("please LIST now", True, ["list"]),
    ("latency signals", True, ["list_notes","manual"]),
    ("latency latency", True, ["list_notes"]),
    ("quasar ledger", True, ["fetch"]),
    ("lat", True, []),
    ("Handbook", True, []),
    ("standard procedure", False, []),
    ("fixture", False, None),
]
requests.clear()
steps = [("toolbox", {"search":query, **({"server":"fixture"} if scoped else {})}) for query,scoped,_ in cases]
t = Terminal(flags=("--full-access",))
exchange(t, "Find the matching tools in the fixture catalog.")
pages = [json.loads(m["content"]) for m in requests[-1]["messages"] if m["role"] == "tool"]
assert len(pages) == len(cases)
for page, (query, _, expected) in zip(pages, cases):
    names = [m["name"].removeprefix("mcp_fixture_") for m in page["mcp_tools"]]
    if expected is None:
        assert sorted(names) == ["fetch","list","list_notes","manual"]
    else:
        assert names == expected, (query, names)
t.close(terminate=True)

# Exercise saved rules through gx ask, including a later target exception.
# MCP permission targets are the prefixed tool names.
t = Terminal()
for rule in ("deny mcp_fixture_*", "allow mcp_fixture_fetch mcp_fixture_fetch"):
    t.send(("/allowlist workspace add mcp " + rule).encode())
    t.expect(b"workspace persistent allow rules:")
    t.expect(b"gx> ")
t.close()
for mode in ("--ask", "--yolo"):
    requests.clear()
    wire.write_text("")
    steps = [("toolbox", {"search":"", "server":"fixture"}),
             ("toolbox", {"search":"mcp_fixture_list"}),
             ("toolbox", {"run":"mcp_fixture_list", "arguments":{}}),
             ("toolbox", {"run":"mcp_fixture_fetch", "arguments":{}})]
    t = Terminal(flags=("ask", mode, "--no-save", "--no-color", "Search and call the fixture."),
                 first_output=b"gx ask --help")
    if mode == "--ask":
        for _ in range(2):
            t.expect(b"Allow? [y/N]")
            t.send(b"y")
    t.expect(b"Session continued.")
    t.close(finished=True)
    inventory, exact, call, permitted = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
    inventory, exact = json.loads(inventory), json.loads(exact)
    assert "FETCH_OK" in str(permitted), permitted
    if mode == "--ask":
        assert [m["name"] for m in inventory["mcp_tools"]] == ["mcp_fixture_fetch"]
        assert all(m["name"] == "mcp_fixture_fetch" for m in exact["mcp_tools"]), exact
        assert call == "No tool named mcp_fixture_list is in the toolbox. Use toolbox search to find it.", call
        assert wire.read_text().splitlines().count("tools/call") == 1
    else:
        assert len(inventory["mcp_tools"]) == 4 and exact["mcp_tools"] and "LIST_OK" in str(call)
        assert wire.read_text().splitlines().count("tools/call") == 2
# The live mode controls visibility on every turn of the same saved session.
requests.clear()
steps = []
t = Terminal(flags=("--full-access",))
for mode in ("full-access", "auto", "full-access"):
    t.send(("/permissions " + mode).encode())
    t.expect(b"gx> ")
    wire.write_text("")
    steps.extend([("toolbox", {"open":"mcp_fixture_list"}),
                  ("toolbox", {"run":"mcp_fixture_list", "arguments":{}})])
    # A redraw can replay an earlier reply while this turn is still working.
    reply = f"Finished checking permission mode at step {len(steps)}."
    steps.append(reply)
    t.send(b"Open and call the list tool.")
    t.expect(reply.encode())
    t.expect(b"gx> ")
    opened, called = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"][-2:]
    if mode == "auto":
        assert opened == "Nothing named mcp_fixture_list is in the toolbox menu. Use toolbox search to find it.", opened
        assert called == "No tool named mcp_fixture_list is in the toolbox. Use toolbox search to find it.", called
        assert "tools/call" not in wire.read_text().splitlines()
    else:
        assert "mcp_fixture_list" in opened and "LIST_OK" in called, (opened, called)
        assert wire.read_text().splitlines().count("tools/call") == 1
    if mode == "auto":
        t.send(b"/permissions remember deny mcp_fixture_list {}")
        t.expect(b"could not prepare that exact permission action without executing it")
        t.expect(b"gx> ")
        t.send(b"/permissions")
        t.expect(b"Saved rules: 0")
        t.expect(b"gx> ")
        assert "tools/call" not in wire.read_text().splitlines()
t.close()
profile_settings.write_bytes(saved_profile)

t = Terminal()
for rule in ("deny mcp_fixture_*", "allow mcp_fixture_fetch mcp_fixture_fetch"):
    t.send(("/allowlist workspace remove mcp " + rule).encode())
    t.expect(b"workspace persistent allow rules:")
    t.expect(b"gx> ")
t.close()

# A command reads the calling agent's catalog. Lookups go to its stdout,
# with no tools/call and no second permission prompt for metadata.
client = shlex.quote(str(binary)) + " mcp call"
outside = subprocess.run([binary,"mcp","call","list","fixture"], capture_output=True)
assert outside.returncode == 3 and not outside.stdout
t = Terminal()
t.send(b"/allowlist workspace add mcp deny mcp_fixture_list")
t.expect(b"workspace persistent allow rules:")
t.expect(b"gx> ")
t.close()
for mode in ("--ask", "--yolo"):
    wire.write_text("")
    requests.clear()
    command = (f"{client} list fixture; echo LIST=$?; {client} search quasar ledger; "
               f"{client} help mcp_fixture_fetch; {client} help mcp_fixture_list; echo HELP=$?")
    steps = [("shell", {"command":command, "yield_time_ms":10000})]
    t = Terminal(flags=("ask",mode,"--no-save","--no-color","Inspect the tools from a shell command."),
                 first_output=b"gx ask --help")
    if mode == "--ask":
        t.expect(b"Allow? [y/N]")
        t.send(b"y")
    t.expect(b"Session continued.")
    t.close(finished=True)
    output = json.loads(requests[-1]["messages"][-1]["content"])["output_delta"]
    assert "LIST=0" in output and "mcp_fixture_fetch\t" in output, output
    assert "Server instructions: Handbook" in output and "quasar_ledger?: string" in output
    if mode == "--ask":
        assert "mcp_fixture_list\t" not in output and "HELP=1" in output
    else:
        assert "mcp_fixture_list\t" in output and "HELP=0" in output
    assert "tools/call" not in wire.read_text()
t = Terminal()
t.send(b"/allowlist workspace remove mcp deny mcp_fixture_list")
t.expect(b"workspace persistent allow rules:")
t.expect(b"gx> ")
t.close()

# A lookup started after yielding is served when the same job is followed.
wire.write_text("")
requests.clear()
def follow_lookup(request):
    job = json.loads(request["messages"][-1]["content"])
    assert job["state"] == "running" and wire.read_text() == ""
    return {"action":"interact", "session_id":job["session_id"], "yield_time_ms":10000}
steps = [("shell", {"command":f"sleep .1; {client} search quasar ledger & {client} help mcp_fixture_list & wait",
                    "yield_time_ms":0}), ("shell",follow_lookup)]
t = Terminal(flags=("ask","--yolo","--no-save","--no-color","Follow the lookup."),
             first_output=b"gx ask --help")
t.expect(b"Session continued.")
t.close(finished=True)
followed = json.loads(requests[-1]["messages"][-1]["content"])
assert followed["state"] == "completed" and followed["exit_code"] == 0, followed
assert "mcp_fixture_fetch\t" in followed["output_delta"] and "Arguments: none" in followed["output_delta"]
assert "tools/call" not in wire.read_text()

# The shell's approval covers its command. An MCP operation inside that
# command gets its own decision before any tools/call reaches the server.
cfg["env"]["MODE"] = "shell-call"
mcp_file.write_text(json.dumps({"mcpServers":{"fixture":cfg}}))
run_echo = client + " mcp_fixture_echo"
call_file = tmp / "from-mcp.txt"
saved_data=shlex.quote(str(call_file))
failed_data=shlex.quote(str(tmp / "failed.txt"))
for decision in ("yes","no","rule"):
    if decision == "rule":
        t = Terminal()
        t.send(b"/allowlist workspace add mcp deny mcp_fixture_echo")
        t.expect(b"workspace persistent allow rules:")
        t.expect(b"gx> ")
        t.close()
    wire.write_text("")
    requests.clear()
    steps = [("shell", {"command":f"""printf '%s' '{{"text":"example"}}' | {run_echo} - > {saved_data}; echo exit=$?""",
                        "yield_time_ms":10000})]
    t = Terminal(flags=("ask","--ask","--no-save","--no-color","Save the echo response."), first_output=b"gx ask --help")
    t.expect(b"Allow? [y/N]")
    t.send(b"y")
    if decision != "rule":
        t.expect(b"mcp_fixture_echo {")
        t.expect(b"Allow? [y/N]")
        assert "tools/call" not in wire.read_text()
        t.send(b"y" if decision=="yes" else b"n")
    t.expect(b"Session continued.")
    t.close(finished=True)
    seen = json.loads(requests[-1]["messages"][-1]["content"])["output_delta"]
    if decision=="yes":
        assert call_file.read_bytes() == b'{"echo":{"text":"example"}}\n'
        assert "exit=0" in seen and "bytes of JSON" in seen and "example" not in seen, seen
        assert wire.read_text().splitlines().count("tools/call")==1
    else:
        assert not call_file.read_bytes() and "exit=5" in seen and "did not run" in seen, seen
        assert "tools/call" not in wire.read_text()
t = Terminal()
t.send(b"/allowlist workspace remove mcp deny mcp_fixture_echo")
t.expect(b"workspace persistent allow rules:")
t.expect(b"gx> ")
t.close()
requests.clear()
wire.write_text("")
command = (f"""{run_echo} '{{"large":true}}' > {saved_data}; tail -c 10 {saved_data}; """
           f"""{run_echo} '{{"fail":true}}' > {failed_data}; echo failure=$?; """
           f"""{run_echo} '[1]' > /dev/null; echo invalid=$?""")
steps = [("shell", {"command":command, "yield_time_ms":10000})]
t = Terminal(flags=("ask","--yolo","--no-save","--no-color","Save the tool data and check errors."),first_output=b"gx ask --help")
t.expect(b"Session continued.")
t.close(finished=True)
seen = json.loads(requests[-1]["messages"][-1]["content"])["output_delta"]
assert call_file.stat().st_size==1536*1024+10 and f"wrote {call_file.stat().st_size} bytes of text" in seen
assert len(seen)<2048 and "DATA_TAIL" in seen and "invalid=2" in seen and "failure=6" in seen, seen
assert "bad input\nsecond\\x1b[31m" in seen and not (tmp/"failed.txt").read_bytes()
assert wire.read_text().splitlines().count("tools/call")==2
# A JSON-RPC error has exit code 1 and leaves stdout empty. Terminal-control
# characters are visible on stderr, while ordinary line breaks survive.
requests.clear()
wire.write_text("")
protocol_err=tmp/"protocol.err"
command=(f"""{run_echo} '{{"protocol":"controls"}}' > {failed_data} 2> {shlex.quote(str(protocol_err))}; echo protocol=$?""")
steps=[("shell",{"command":command,"yield_time_ms":10000})]
t=Terminal(flags=("ask","--yolo","--no-save","--no-color","Check the protocol error."),first_output=b"gx ask --help")
t.expect(b"Session continued.")
t.close(finished=True)
assert not (tmp/"failed.txt").read_bytes() and "protocol=1" in requests[-1]["messages"][-1]["content"]
assert protocol_err.read_bytes()==b"gx mcp call: MCP protocol error -32000: bad\\x1b]0;owned\\x07\\x1b[2J\\u{009b}31m\\x7f\\x0dafter\nlast line\n"
assert wire.read_text().splitlines().count("tools/call")==1
requests.clear()
steps=[("toolbox",{"run":"mcp_fixture_echo","arguments":{"protocol":"params"}})]
reports=tmp/"mcp-cause-reports"
reports.mkdir()
trace_env={"TMPDIR":str(reports)}
t=Terminal(flags=("--full-access",), extra_env=trace_env)
exchange(t,"Check the rejected field.")
seen=requests[-1]["messages"][-1]["content"]
assert seen.startswith("MCP protocol error -32602: validating") and "; data=" in seen and "fixture-detail-only" in seen
assert "data truncated:" in seen and len(seen)<16384
cause = "Couldn't use Fixture to echo · arguments rejected: limit is a string, the schema wants a number".encode()
assert cause in re.sub(rb"\x1b\[[0-9;:]*m", b"", t.output) and b"fixture-detail-only" not in t.output
def check_cause_trace(t):
    before=set(reports.glob("gx-trace-*.jsonl"))
    t.send(b"/trace")
    t.expect(b"Review and redact it before sharing.")
    report,=set(reports.glob("gx-trace-*.jsonl"))-before
    rows=[json.loads(line) for line in report.read_text().splitlines()]
    detail="arguments rejected: limit is a string, the schema wants a number"
    call,=[r for r in rows if r["type"]=="tool_call" and r.get("cause")==detail]
    failure,=[r["call"] for r in rows if r["type"]=="problem" and r["kind"]=="tool_call" and r["call"].get("cause")==detail]
    assert call["call_id"]==failure["call_id"] and call["outcome"]=="tool_failed"
    kept,=[r for r in rows if r["type"]=="failed_tool_call" and r.get("call_id")==call["call_id"]]
    assert call["failure_kept"] and kept["cause"]==detail
    assert call["result_bytes"]==kept["result_bytes"] and kept["result_bytes"]>2000
    assert "fixture-detail-only" in kept["result"] and "fixture-detail-only" not in json.dumps(failure)
    timing = (call["at"], call["at_ms"], call["duration_ms"])
    assert timing[1]>0 and timing[2]>=0
    for row in (failure,kept):
        assert (row["at"],row["at_ms"],row["duration_ms"])==timing
    return timing
live_timing=check_cause_trace(t)
t.close()
t=Terminal(resume=True, extra_env=trace_env)
assert cause in re.sub(rb"\x1b\[[0-9;:]*m", b"", t.output) and b"fixture-detail-only" not in t.output
assert check_cause_trace(t)==live_timing
t.close()
steps=[]
# Folder trust reviews the current hook files and starts approved project servers.
def check_folder_trust():
    parent = tmp / "trust-work"
    work = parent / "component"
    config = tmp / "trust-profile"
    work.mkdir(parents=True)
    config.mkdir()
    subprocess.run(["git", "init", "-q"], cwd=parent, check=True)
    env = {"GX_HOME":str(config), "AI_AGENT":""}
    settings = config / "settings.json"
    settings.write_text(json.dumps({"experimental":{"hooks":True},
                                   "workspaces":{str(work):{"disabledMcpjsonServers":["off"]}}}))
    hookdir = work / ".gx"
    hookdir.mkdir()
    hook = hookdir / "hooks.json"
    def save_hook(command):
        hook.write_text(json.dumps({"hooks":{"UserPromptSubmit":[{"hooks":[
            {"type":"command","id":"seen","command":command}]}]}}))
    def server_def(name):
        return {"command":sys.executable,"args":[str(root/"tests/integration/mcp_stdio.py")],
                "shared":False,"env":{"EXPECTED_DIR":str(work),"WIRE":str(work/(name+".log")),"MODE":"shell-call"}}
    servers = {name:server_def(name) for name in ("allowed","off")}
    manifest = work / ".mcp.json"
    manifest.write_text(json.dumps({"mcpServers":servers}))
    save_hook("true")
    def command(t, line, response):
        t.send(line.encode())
        t.expect(response.encode())
        t.expect(b"gx> ")
    t = Terminal(workdir=work, extra_env=env)
    t.expect(b"Run /trust.")
    command(t,"/trust yes","Run /trust first")
    command(t,"/trust","Run /trust yes to trust this folder.")
    assert b"UserPromptSubmit: true" in t.output and b"It also trusts the servers in .mcp.json." in t.output
    assert not (config/"hooks-trust.json").exists() and not (work/"allowed.log").exists()
    save_hook("echo reviewed >> hook-ran")
    command(t,"/trust yes","The hooks changed since /trust listed them.")
    assert not (config/"hooks-trust.json").exists()
    command(t,"/trust","Run /trust yes to trust this folder.")
    command(t,"/trust yes","Its hooks run from now on.")
    t.wait_for(lambda: (work/"allowed.log").exists(), "approved server starts")
    assert not (work/"off.log").exists()
    assert json.loads(settings.read_text())["workspaces"][str(work)] == {
        "disabledMcpjsonServers":["off"],"enableAllProjectMcpServers":True}
    t.send(b"Check the reviewed hook.")
    t.expect(b"Session continued.")
    assert (work/"hook-ran").read_text()=="reviewed\n"
    t.close()
    servers["later"]=server_def("later")
    manifest.write_text(json.dumps({"mcpServers":servers}))
    t=Terminal(workdir=work,extra_env=env)
    t.wait_for(lambda:(work/"later.log").exists(),"new project server starts on relaunch")
    assert not (work/"off.log").exists()
    t.close()
    settings.unlink()
    t=Terminal(workdir=work,extra_env=dict(env,AI_AGENT="gx"))
    command(t,"/trust","/trust needs a person")
    assert not settings.exists()
    t.close()
    t=Terminal(workdir=work,extra_env=env)
    manifest.unlink()
    command(t,"/trust","no servers to trust")
    assert not settings.exists()
    manifest.write_text(json.dumps({"mcpServers":{"after":server_def("after")}}))
    command(t,"/trust","Trusted this folder.")
    t.wait_for(lambda:(work/"after.log").exists(),"newly added manifest is read")
    t.close()

check_folder_trust()

# An invalid result fails its tool call. The next call can use the same connection.
wire.write_text("")
requests.clear()
steps=[("toolbox",{"run":"mcp_fixture_echo","arguments":{"manyItems":True}}),
       ("toolbox",{"run":"mcp_fixture_echo","arguments":{"annotations":"bad"}}),
       ("toolbox",{"run":"mcp_fixture_echo","arguments":{"annotations":"good"}})]
t=Terminal(flags=("--full-access",))
exchange(t,"Check the content item limit and retry the server.")
tool_outputs=[m["content"] for m in requests[-1]["messages"] if m.get("role")=="tool"]
assert len(tool_outputs)==3 and "exceeds 256 content items" in tool_outputs[0], tool_outputs
assert "over-limit fixture" not in tool_outputs[0]
assert tool_outputs[1]=="MCP protocol failure: InvalidContent" and "annotated result" not in tool_outputs[1]
item=json.loads(tool_outputs[2])["result"]["content"][0]
assert item["annotations"]=={"audience":["user","assistant"],"priority":0.5}
assert item["_meta"]=={"fixture":{"revision":2}} and item["text"]=="annotated result"
methods=wire.read_text().splitlines()
assert methods.count("server/discover")==1 and methods.count("tools/call")==3, methods
t.close()
# The shell bridge returns the protocol failure on stderr and the accepted text on stdout.
requests.clear()
command=(f"""{run_echo} '{{"annotations":"bad"}}' > {failed_data}; echo metadata_error=$?; """
         f"""{run_echo} '{{"annotations":"good"}}' > {saved_data}; echo metadata_ok=$?""")
steps=[("shell",{"command":command,"yield_time_ms":10000})]
t=Terminal(flags=("ask","--yolo","--no-save","--no-color","Read the annotated result through the shell."),first_output=b"gx ask --help")
t.expect(b"Session continued.")
t.close(finished=True)
seen=json.loads(requests[-1]["messages"][-1]["content"])["output_delta"]
assert "MCP protocol failure: InvalidContent" in seen and "metadata_error=1" in seen and "metadata_ok=0" in seen, seen
assert not (tmp/"failed.txt").read_bytes() and call_file.read_bytes()==b"annotated result\n"
# The model receives one copy of a structured result on the initial turn and on resume.
requests.clear()
steps=[("toolbox",{"run":"mcp_fixture_echo","arguments":{"copies":True}})]
t=Terminal(flags=("--full-access",))
exchange(t,"Read the structured record.")
result = json.loads(requests[-1]["messages"][-1]["content"])["result"]
assert result["content"] == [{"type":"text","text":"See the matching row."}]
assert result["structuredContent"] == {"rows":[{"amount":9007199254740993,"name":"example"}]}
t.close()
requests.clear()
steps=[]
t=Terminal(resume=True)
exchange(t,"Recall that record.")
replayed = [m["content"] for m in requests[-1]["messages"] if m.get("role")=="tool"]
assert any(json.loads(item)["result"] == result for item in replayed if item.startswith('{"server":'))
t.close()
# Image blocks and embedded image resources survive a restart as typed attachments.
native_image_catalog = chat_catalog
chat_catalog = [{"id": "fixture", "input_modalities": ["text", "image"]}]
for protocol in ("codex", "chat"):
    requests.clear()
    steps=[("toolbox",{"run":"mcp_fixture_echo","arguments":{"media":True}})]
    t=Terminal(flags=("--full-access",))
    exchange(t,"Inspect the two MCP images.")
    def check_mcp_images(request):
        if protocol == "codex":
            output = next(call["output"] for call in request["input"] if call.get("type")=="function_call_output")
            text = output[0]["text"]
            urls = [part["image_url"] for part in output[1:]]
        else:
            messages = request["messages"]
            index = next(i for i,item in enumerate(messages) if item["role"]=="tool")
            text = messages[index]["content"]
            urls = [part["image_url"]["url"] for part in messages[index+1]["content"] if part["type"]=="image_url"]
        assert urls == ["data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==","data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a4oYAAAAASUVORK5CYII="], urls
        assert "image-result-" in text and "Two views." in text and text.count('"delivery":"image content"')==2, text
        assert "UFJJVkFURV9BVURJTw==" not in json.dumps(request) and "R0lGOD" not in text and "iVBOR" not in text
    check_mcp_images(requests[-1])
    t.close()
    requests.clear()
    steps=[]
    t=Terminal(resume=True)
    exchange(t,"Recall those two MCP images.")
    check_mcp_images(requests[-1])
    t.close()
saved_catalog = chat_catalog
chat_catalog = [{"id":"text-reader","architecture":{"input_modalities":["text"]}}]
requests.clear()
t=Terminal(resume=True,model="text-reader")
exchange(t,"Recall the MCP images with a text-only model.")
messages=requests[-1]["messages"]
assert any("does not accept inline images" in m["content"] for m in messages if m["role"]=="tool")
assert "data:image/" not in json.dumps(messages)
t.close()
chat_catalog = saved_catalog
# Compact the session and reload both images by their single result handle.
handle = re.search(r"image-result-[0-9a-f]{64}\.txt", json.dumps(messages)).group()
requests.clear()
steps=[]
t=Terminal(resume=True,model="fixture")
t.send(b"/compact")
t.expect(b"Context compacted (")
t.close()
requests.clear()
steps=[("read_tool_result",{"handle":handle})]
t=Terminal(resume=True,model="fixture")
exchange(t,"Load both archived tool images.")
assert "data:image/" not in json.dumps(requests[0])
recall = requests[-1]["messages"]
assert "Stored tool images attached" in recall[-2]["content"]
urls=[part["image_url"]["url"] for part in recall[-1]["content"] if part["type"]=="image_url"]
assert len(urls)==2 and urls[0].startswith("data:image/gif;") and urls[1].startswith("data:image/png;"), urls
t.close()
chat_catalog = native_image_catalog

# The stdio response fits under 16 MiB, but the tool envelope is larger.
# Save the text copy byte-for-byte. A subsequent over-limit reply ends that
# connection, and an explicit new call can use the server again.
requests.clear()
wire.write_text("")
command = (f"""{run_echo} '{{"boundary":true}}' > {saved_data}; echo boundary=$?; """
           f"""{run_echo} '{{"oversized":true}}' > {failed_data}; echo large=$?; """
           f"""{run_echo} '{{"text":"reconnected"}}'; echo again=$?""")
steps=[("shell",{"command":command,"yield_time_ms":60000})]
t=Terminal(flags=("ask","--yolo","--no-save","--no-color","Save the boundary result and check reconnection."),first_output=b"gx ask --help")
t.expect(b"Session continued.")
t.close(finished=True)
seen=json.loads(requests[-1]["messages"][-1]["content"])["output_delta"]
assert "boundary=0" in seen and "large=1" in seen and "again=0" in seen and "larger than 16 MiB" in seen, seen
assert "reconnected" in seen and not (tmp/"failed.txt").read_bytes()
saved=call_file.read_bytes()
assert len(saved)>8*1024*1024-100 and saved==b'{ "blob": "'+b'q'*(len(saved)-len(b'{ "blob": "" }\n'))+b'" }\n'
assert wire.read_text().splitlines().count("tools/call")==3 and wire.read_text().splitlines().count("server/discover")==2
# Hold sixteen calls at the same server and observe admission through its wire log.
for count, room_timeout in ((80, False), (17, True)):
    results = tmp / f"parallel-shell-{count}"
    results.mkdir()
    release = results / "release"
    cfg["env"].update(MODE="parallel-shell", RELEASE=str(release))
    mcp_file.write_text(json.dumps({"mcpServers":{"fixture":cfg}}))
    requests.clear()
    wire.write_text("")
    command = (f"cd {shlex.quote(str(results))} || exit 1; "
               f"for i in $(seq 1 {count}); do "
               f"""({run_echo} '{{"tag":'\"$i\"'}}' > "$i.out" 2> "$i.err"; echo $? > "$i.code") & """
               "done; wait")
    steps = [("shell", {"command":command, "yield_time_ms":60000})]
    t = Terminal(flags=("ask","--yolo","--no-save","--no-color","Run the parallel tools."),
                 extra_env={"GOMAXPROCS":"1","GX_TEST_MCP_CALL_ROOM_WAIT_MS":"1500" if room_timeout else "120000"},
                 first_output=b"gx ask --help")
    deadline = time.monotonic()+35
    try:
        while wire.read_text().splitlines().count("tools/call") < 16:
            assert time.monotonic()<deadline, (wire.read_text(), list(results.glob("*.err"))[:4])
            time.sleep(.02)
        if room_timeout:
            while not list(results.glob("*.code")):
                assert time.monotonic()<deadline
                time.sleep(.02)
        else:
            time.sleep(.35)
            assert not list(results.glob("*.code"))
        assert wire.read_text().splitlines().count("tools/call")==16
    finally:
        release.touch()
    t.expect(b"Session continued.")
    t.close(finished=True)
    busy = 0
    for i in range(1,count+1):
        code = (results/f"{i}.code").read_text().strip()
        data = (results/f"{i}.out").read_text()
        if code=="4":
            assert room_timeout and not data and "Nothing ran" in (results/f"{i}.err").read_text()
            busy += 1
        else:
            assert code=="0" and data==f"{i}\n",(i,code,data,(results/f"{i}.err").read_text())
    assert busy==int(room_timeout)
    assert wire.read_text().splitlines().count("tools/call")==count-busy
# Losing one caller sends its cancellation to the server while a sibling is held.
cfg["env"]["MODE"]="overlapping-calls"
mcp_file.write_text(json.dumps({"mcpServers":{"fixture":cfg}}))
requests.clear()
wire.write_text("")
results=tmp/"parallel-shell-interrupt"
results.mkdir()
command=(f"cd {shlex.quote(str(results))} || exit 1; "
         f"""{run_echo} '{{"tag":"first"}}' > first.out 2> first.err & first=$!; """
         f"""{run_echo} '{{"tag":"second"}}' > second.out 2> second.err & second=$!; """
         f"while [ ! -f {shlex.quote(str(wire)+'.first')} ] || [ ! -f {shlex.quote(str(wire)+'.second')} ]; do sleep .02; done; "
         'kill "$first"; wait "$first"; wait "$second" && '
         f"""{run_echo} '{{"tag":"later"}}' > later.out""")
steps=[("shell",{"command":command,"yield_time_ms":10000})]
t=Terminal(flags=("ask","--yolo","--no-save","--no-color","Interrupt the first tool caller."),first_output=b"gx ask --help")
t.expect(b"Session continued.")
t.close(finished=True)
assert not (results/"first.out").read_bytes()
assert (results/"second.out").read_text()=="second\n" and (results/"later.out").read_text()=="later\n"
assert wire.read_text().splitlines().count("notifications/cancelled")==1
del cfg["env"]["RELEASE"]
cfg["env"]["MODE"]="ranking"

# Missing, held and failed MCP servers have different recovery paths. A
# scoped lookup must never start another configured process.
bad_wire = tmp / "refused-search-wire"
bad_wire.write_text("")
wire.write_text("")
bad_cfg = dict(cfg, env=dict(cfg["env"], MODE="refuse", WIRE=str(bad_wire)))
missing_key = "GX_SEARCH_FIXTURE_MISSING_TOKEN"
invalid_key = "GX_SEARCH_FIXTURE_INVALID_HEADER"
mcp_file.write_text(json.dumps({"mcpServers":{
    "fixture":cfg, "broken":bad_cfg, "off":dict(cfg, enabled=False),
    "keyed":{"type":"http","url":"https://example.invalid","bearer_token_env":missing_key},
    "badheader":{"type":"http","url":"https://example.invalid","header_env":{"X-Value":invalid_key}},
}}))
def ask_searches(queries):
    global steps
    requests.clear()
    steps = [("toolbox", q) for q in queries]
    t = Terminal(flags=("ask", "--yolo", "--no-save", "--no-color", "Search the toolbox."),
                 first_output=b"gx ask --help", extra_env={invalid_key:"private\nheader"})
    t.expect(b"Session continued.")
    t.close(finished=True)
    return [json.loads(m["content"]) for m in requests[-1]["messages"] if m["role"] == "tool"]
missing, keyed, off = ask_searches([{"search":"xyz", "server":s} for s in ("absent","keyed","off")])
assert missing["mcp_state"] == "server_not_found" and missing["total_matches"]["mcp_tools"] == 0
assert "state" not in missing and "next_cursor" not in missing
auth = keyed["authentication_required"]
assert auth["server"] == "keyed" and auth["environment"] == missing_key and auth["interactive"] is False
assert "state" not in keyed and off["state"] == "no_match"
assert wire.read_text() == bad_wire.read_text() == ""
failed, = ask_searches([{"search":"xyz", "server":"broken"}])
assert failed["mcp_state"] == "server_failed" and "a field is written twice" in failed["mcp_error"]
assert wire.read_text() == "" and "tools/list" in bad_wire.read_text()
unmatched, matched, named = ask_searches([{"search":q} for q in ("zimzim","quasar ledger","please use KEYED now")])
reasons = unmatched["mcp_unavailable"]
assert len(reasons) == 3 and "a field is written twice" in reasons[0]
assert missing_key in reasons[1] and invalid_key in reasons[2] and "private" not in reasons[2]
assert matched["mcp_tools"] and "mcp_unavailable" not in matched
assert named["authentication_required"] == auth and "mcp_unavailable" not in named

# The selected schema types the arguments shown for approval and sent to
# the server. A direct cold call gets the same repair after discovery.
cfg["env"]["MODE"] = "typed"
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
as_text = {"text": "40", "count": "9007199254740993", "ratio": "2.5", "active": "false",
           "items": '["x", 2]', "filter": '{"key":"01"}', "either": "40"}
for selected in (True, False):
    wire.write_text("")
    requests.clear()
    steps = ([("toolbox", {"open": alias, "kind": "tool"})] if selected else []) + [
        ("toolbox", {"run": alias, "arguments": as_text})]
    if selected:
        t = Terminal(flags=("--ask",))
        t.send(b"Call the typed fixture.")
        t.expect(b"Allow? [y/N]")
        t.send(b"y")  # open the tool definition
        t.expect("MCP tool · mcp_fixture_echo".encode())
        t.expect(b"Allow this MCP tool call?")
        t.expect(b'"count":9007199254740993')
        assert "tools/call" not in wire.read_text()
        t.send(b"y")
        t.expect(b"Session continued.")
    else:
        t = Terminal(flags=("--full-access",))
        exchange(t, "Call the typed fixture.")
    assert "STDIO_ECHO_OK" in requests[-1]["messages"][-1]["content"]
    assert wire.read_text().splitlines().count("tools/call") == 1
    t.close(terminate=True)

# An input request ends a call without an invented answer. A state-only
# continuation returns the opaque token to the same server.
for mode, count, expected in [
    ("input", 1, "MCP server 'fixture' ended the call: the server asked for input gx can't give."),
    ("state", 2, "STDIO_ECHO_OK"),
]:
    cfg["env"]["MODE"] = mode
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    wire.write_text("")
    requests.clear()
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    t = Terminal(flags=("ask", "--json", "--no-save", "--yolo", "Call the fixture."), first_output=b"Session continued.")
    t.close(finished=True)
    assert expected in requests[-1]["messages"][-1]["content"], requests[-1]["messages"][-1]
    assert wire.read_text().splitlines().count("tools/call") == count
for action, key in [("yes", b"1"), ("no", b"2"), ("decline", b"3"), ("cancel", b"\x03")]:
    cfg["env"]["MODE"] = "confirm-" + action
    cfg["operation_timeout_ms"] = 500
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    wire.write_text("")
    requests.clear()
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    t = Terminal(flags=("--full-access",))
    t.send(b"Call the confirmation fixture.")
    t.expect(b"MCP server fixture requests confirmed")
    if action == "yes":
        time.sleep(.65)
    os.write(t.fd, key)
    if action in ("yes", "no"):
        t.expect(b"Submit")
        os.write(t.fd, b"1")
    t.expect(b"Interrupted." if action == "cancel" else b"Session continued.")
    t.expect(b"gx> ")
    assert wire.read_text().splitlines().count("answered") == 1, wire.read_text()
    assert len(requests) == (1 if action == "cancel" else 2), len(requests)
    if action == "cancel":
        notice = "▪ Cancelled using Fixture to echo · What can gx do differently?".encode()
        assert notice in t.output
    t.close()
    if action == "cancel":
        t = Terminal(resume=True, first_output=notice)
        t.close(terminate=True)
cfg.pop("operation_timeout_ms")
for variant in ("profile", "choice"):
    cfg["env"]["MODE"] = "confirm-" + variant
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    wire.write_text("")
    requests.clear()
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    t = Terminal(flags=("--full-access",))
    t.send(b"Fill out the form.")
    if variant == "choice":
        t.expect(b"requests next")
        os.write(t.fd, b"1")
    else:
        for label, value in [(b"requests name", b"Al\r"), (b"requested pattern", b"Ana\r"),
                             (b"requests age", b"17\r"), (b"below the minimum", b"23\r"),
                             (b"requests ratio", b"0.3\r"), (b"requests enabled", b"2"),
                             (b"requests color", b"2"), (b"requests tags", b"2"),
                             (b"[x] Beta", b"3"), (b"requests note", b"\x1b[B\r"),
                             (b"Current values:", b"1")]:
            t.expect(label)
            if label == b"Current values:":
                assert wire.read_text().splitlines().count("tools/call") == 1
            os.write(t.fd, value)
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    assert wire.read_text().splitlines().count("answered") == 1, wire.read_text()
    assert len(requests) == 2
    t.close()

# One-shot terminal calls collect literal text and numbered choices on stderr.
# Even a compact single-select has a review in ask.
for variant in ("profile", "choice"):
    cfg["env"]["MODE"] = "confirm-" + variant
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    wire.write_text("")
    requests.clear()
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    if variant == "choice":
        shutil.copyfile(mcp_file, notification_home / "mcp.json")
    t = Terminal(flags=("ask", "--no-save", "--no-color", "--yolo", "Fill out the form."),
                 first_output=b"gx ask --help", extra_env={"GX_HOME": str(notification_home), "AI_AGENT": ""} if variant == "choice" else None)
    if variant == "profile":
        for prompt, line in [(b"requests name", b"xy"), (b"did not satisfy", b"1"), (b"requests name", b"Ana"),
                             (b"requests age", b"23"), (b"requests ratio", b"0.3"),
                             (b"requests enabled", b"2"), (b"requests color", b"2"),
                             (b"include Alpha", b"2"), (b"include Beta", b"1"),
                             (b"choose how to fill note", b"2")]:
            t.expect(prompt)
            t.send(line)
    else:
        t.expect(b"choose how to fill next")
        expect_ask_notification("question", "gx has a question for you")
        t.send(b"1")
        t.expect(b"requests next")
        t.send(b"2")
        t.expect(b"Current values:")
        t.send(b"2")
        t.expect(b"current value for next is Later")
        t.send(b"2")
        t.expect(b"choose how to fill next")
        t.send(b"1")
        t.expect(b"requests next")
        t.send(b"1")
    t.expect(b"Current values:")
    assert wire.read_text().splitlines().count("tools/call") == 1
    t.send(b"1")
    t.expect(b"Session continued.")
    t.close(finished=True)
    assert wire.read_text().splitlines().count("answered") == 1, wire.read_text()

# Legacy stdio uses a server-initiated request and a single original tool call.
for version, action, variant in [
    ("2025-06-18", "accept", "form"), ("2025-11-25", "accept", "form"),
    ("2025-11-25", "decline", "url"), ("2025-06-18", "invalid", "form"),
    ("2025-11-25", "headless", "form"),
]:
    cfg["env"].update(MODE="direct-" + variant, LEGACY_VERSION=version, DIRECT_ACTION=action)
    cfg["operation_timeout_ms"] = 500
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    wire.write_text("")
    requests.clear()
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    flags = ["ask", "--yolo", "--no-save", "--no-color"]
    if action == "headless":
        flags.append("--json")
    t = Terminal(flags=(*flags, "Call the legacy fixture."), first_output=b"[" if action=="headless" else b"gx ask --help")
    if action == "accept":
        t.expect(b"requests choice")
        time.sleep(.6)
        assert "ping answered" in wire.read_text()
        t.send(b"1")
        t.expect(b"- choice: Alpha")
        t.send(b"1")
    elif action == "decline":
        t.expect(b"Complete URL: https://legacy.example.test/authorize")
        t.send(b"2")
    t.expect(b"Session continued.")
    t.close(finished=True)
    assert wire.read_text().splitlines().count("tools/call")==1
    assert wire.read_text().splitlines().count("direct answered")==1
    assert "DIRECT_OK" in requests[-1]["messages"][-1]["content"]
    assert "legacy-private" not in json.dumps(requests)
cfg.pop("operation_timeout_ms")
del cfg["env"]["LEGACY_VERSION"], cfg["env"]["DIRECT_ACTION"]

# Browser consent stays local. Only the action is sent on the retry.
opener_dir = tmp / "url-openers"
opener_dir.mkdir()
open_log = tmp / "opened-urls"
for launcher in ("xdg-open", "open"):
    stub = opener_dir / launcher
    stub.write_text('#!/bin/sh\n[ "$#" = 1 ] || exit 2\nprintf "%s\\n" "$1" >> "$GX_OPEN_LOG"\n[ "$(wc -l < "$GX_OPEN_LOG")" -ge 2 ]\n')
    stub.chmod(0o755)
open_env = {"PATH": str(opener_dir) + os.pathsep + os.environ["PATH"], "GX_OPEN_LOG": str(open_log)}
destination = "https://xn--exmple-cua.test/choose?state=private-marker&x=1"
for surface, decision in [("ask", "retry"), ("shell", "decline"), ("shell", "cancel"), ("ask", "manual"), ("ask", "unsafe"), ("ask", "malformed")]:
    open_log.write_text("")
    cfg["env"]["MODE"] = "confirm-url-" + (decision if decision in ("decline", "cancel") else "accept")
    cfg["env"]["DESTINATION"] = {"unsafe": "http://127.0.0.2/private-marker",
                                  "malformed": "https://user@example.test/private-marker"}.get(decision, destination)
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    requests.clear()
    wire.write_text("")
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    if surface == "shell":
        t = Terminal(flags=("--full-access",), extra_env=open_env)
        t.send(b"Call the URL fixture.")
    else:
        t = Terminal(flags=("ask",  "--no-color", "--yolo", "--no-save", "Call the URL fixture."),
                     first_output=b"gx ask --help", extra_env=open_env)
    if decision in ("unsafe", "malformed"):
        if decision == "unsafe":
            t.expect(b"not a safe web address")
        t.expect(b"Session continued.")
        assert b"Complete URL" not in t.output
        assert wire.read_text().splitlines().count("tools/call") == 1
        result = requests[-1]["messages"][-1]["content"]
        assert ("asked for input gx can't give" if decision == "unsafe" else "answer was malformed") in result
    else:
        t.expect(destination.encode())
        t.expect(b"Punycode")
        t.expect(b"Open URL")
        assert open_log.read_text() == "" and wire.read_text().splitlines().count("tools/call") == 1
        if surface == "shell":
            os.write(t.fd, b"\x03" if decision == "cancel" else b"2")
        else:
            t.send(b"1")
            t.expect(b"Continue manually, retry the browser, or cancel?")
            t.send(b"2" if decision == "retry" else b"1")
        t.expect(b"Interrupted." if decision == "cancel" else b"Session continued.")
        assert wire.read_text().splitlines().count("answered") == 1
        if decision == "cancel":
            assert len(requests) == 1
    expected_opens = {"retry": 2, "manual": 1}.get(decision, 0)
    assert open_log.read_text().splitlines() == [destination] * expected_opens
    assert "private-marker" not in json.dumps(requests)
    if surface == "shell":
        t.expect(b"gx> ")
        t.close()
    else:
        t.close(finished=True)
# A URL-required error holds the call until the user confirms completion.
for action in ("retry", "decline", "auto", "shell-auto"):
    auto = action.endswith("auto")
    if auto:
        trigger = tmp / ("url-completion-" + action)
        cfg["env"]["COMPLETE_URLS"] = str(trigger)
    open_log.write_text("prepare opener\n")
    cfg["env"].update(MODE="direct-required", LEGACY_VERSION="2025-11-25", DIRECT_ACTION=action, DESTINATION=destination)
    cfg["operation_timeout_ms"] = 500
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    requests.clear()
    wire.write_text("")
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    if action == "shell-auto":
        t = Terminal(flags=("--full-access",), extra_env=open_env)
        t.send(b"Call the legacy URL tool.")
        choose = lambda key: os.write(t.fd, key)
    else:
        t = Terminal(flags=("ask", "--no-color", "--yolo", "--no-save", "Call the legacy URL tool."),
                 first_output=b"gx ask --help", extra_env=open_env)
        choose = t.send
    t.expect(destination.encode())
    if action == "shell-auto":
        t.expect(b"[1] Open URL")
    choose(b"1")
    t.expect((destination + "#second").encode())
    if action == "shell-auto":
        t.expect(b"[1] Open URL")
    choose(b"2" if action == "decline" else b"1")
    if action != "decline":
        t.expect(b"I completed it / Retry")
        if auto:
            trigger.touch()
            for _ in range(200):
                if trigger.with_suffix(".partial").exists():
                    break
                time.sleep(.01)
            assert trigger.with_suffix(".partial").exists()
        time.sleep(.6)
        assert wire.read_text().splitlines().count("tools/call") == 1
        if auto:
            trigger.with_suffix(".finish").touch()
        else:
            choose(b"1")
    t.expect(b"Session continued.")
    if action == "shell-auto":
        t.expect(b"gx> ")
        t.close()
    else:
        t.close(finished=True)
    cfg["env"].pop("COMPLETE_URLS", None)
    assert wire.read_text().splitlines().count("tools/call") == (2 if action != "decline" else 1)
    final_tool = requests[-1]["messages"][-1]["content"]
    assert ("AUTHORIZED_OK" if action != "decline" else "-32042") in final_tool
    assert "private-marker" not in json.dumps(requests) and "private-id" not in json.dumps(requests)
    expected = [destination, destination + "#second"] if action != "decline" else [destination]
    assert open_log.read_text().splitlines()[1:] == expected
cfg.pop("operation_timeout_ms")
del cfg["env"]["LEGACY_VERSION"], cfg["env"]["DIRECT_ACTION"]
del cfg["env"]["DESTINATION"]

cfg["env"]["MODE"] = "input"
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
for mode in ("--json", "--stream-events", "--quiet"):
    wire.write_text("")
    requests.clear()
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    t = Terminal(flags=("ask", mode, "--prompt-permissions", "--yolo", "--no-save", "Call the fixture."),
                 first_output=b"[")
    t.close(finished=True)
    assert "asked for input gx can't give" in requests[-1]["messages"][-1]["content"]
    assert wire.read_text().splitlines().count("tools/call") == 1

cfg["env"]["MODE"] = "modern"
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))

# Port the fx mixed toolbox header, including an open whose result identifies a skill.
requests.clear()
steps = [("toolbox", {"search": "echo", "server": "fixture"}),
         ("toolbox", {"search": "gx-bounds"}),
         ("toolbox", {"run": alias, "arguments": typed}),
         ("toolbox", {"open": "gx-bounds"}),
         ("read_file", {"path": "sample.txt"})]
t = Terminal(flags=("ask", "--yolo", "--no-save", "--no-color", "Exercise the toolbox group."),
             first_output=b"gx ask --help", extra_env={"TERM": "xterm-256color"})
t.expect(b"Searched the toolbox, used an MCP tool, opened a skill, and more")
t.expect(b"Opened gx-bounds")
t.expect(b"Session continued.")
t.close(finished=True)
assert b"Used Fixture to echo" in t.output
assert len(requests) == 6 and b"STDIO_ECHO_OK" not in t.output

# The interactive transcript and a reopened session present the same group.
requests.clear()
t = Terminal(flags=("--full-access",))
t.send(b"Exercise the interactive toolbox group.")
t.expect(b"Searched the toolbox, used an MCP tool, opened a skill, and more")
t.expect(b"Session continued.")
assert b"Used Fixture to echo" in t.output
t.close()
t = Terminal(resume=True, first_output=b"Session continued.")
assert b"Searched the toolbox, used an MCP tool, opened a skill, and more" in t.output
assert b"Used Fixture to echo" in t.output
assert b"STDIO_ECHO_OK" not in t.output
t.close(terminate=True)

# A failed repeat stays visible beside the successful calls to the same tool.
repeat_cfg = dict(cfg, env=dict(cfg["env"], MODE="shell-call"))
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": repeat_cfg}}))
steps = [("toolbox", {"run": alias, "arguments": dict(typed, text=str(i))}) for i in range(4)]
steps.append(("toolbox", {"run": alias, "arguments": dict(typed, fail=True)}))
for ask in (True, False):
    requests.clear()
    if ask:
        t = Terminal(flags=("ask", "--yolo", "--no-save", "--no-color", "Repeat the echo call."),
                     first_output=b"gx ask --help", extra_env={"TERM": "xterm-256color"})
    else:
        t = Terminal(flags=("--full-access",))
        t.send(b"Repeat the echo call.")
    t.expect("Using Fixture to echo ×3".encode())
    t.expect("Used Fixture to echo ×4".encode())
    t.expect(b"Couldn't use Fixture to echo")
    t.expect(b"Session continued.")
    t.close(finished=ask)
t = Terminal(resume=True, first_output=b"Session continued.")
assert t.output.count("Used Fixture to echo ×4".encode()) == 1
assert b"Couldn't use Fixture to echo" in t.output
t.close(terminate=True)
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))

# Server lists apply both to the provider menu and to an explicit toolbox run.
for servers, reaches in [([], False), (["fixture"], True)]:
    agent_dir = repo / ".gx" / "agents" / "mcp-reviewer"
    agent_dir.mkdir(parents=True, exist_ok=True)
    (agent_dir / "profile.json").write_text(json.dumps({"description":"MCP reviewer", "mcp_servers":servers}))
    requests.clear()
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    t = Terminal(flags=("--profile", "mcp-reviewer", "--full-access"))
    exchange(t, "Use the fixture server.")
    messages = requests[-1]["messages"]
    assert ("MCP servers\n- fixture\n" in messages[0]["content"]) == reaches
    assert ("STDIO_ECHO_OK" in messages[-1]["content"]) == reaches
    t.close(terminate=True)

# A private stdio process keeps its state across turns in this conversation.
lifecycle = tmp / "server-lifecycle"
cfg["shared"] = False
cfg["env"].update(MODE="modern", LIFECYCLE=str(lifecycle))
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
requests.clear()
wire.write_text("")
t = Terminal(flags=("--full-access",))
steps = [("toolbox", {"run": alias, "arguments": typed})]
exchange(t, "Call the fixture.")
first_menu = requests[-1]["messages"][0]["content"]
first_start, = lifecycle.read_text().splitlines()
first_pid = first_start.split()[1]
# Editing another entry reformats the configuration file.
mcp("add", "unrelated", "--", "true")
mcp("remove", "unrelated")
requests.clear()
exchange(t, "Call it again.")
assert lifecycle.read_text().splitlines() == [first_start]
assert wire.read_text().count("server/discover") == 1 and wire.read_text().count("tools/call") == 2
assert "MCP servers\n- fixture\n" in first_menu and requests[0]["messages"][0]["content"] == first_menu
t.send(b"/mcp show fixture")
t.expect(b"  status     ready, 2 tools")
t.expect(b"gx> ")
assert wire.read_text().count("server/discover") == 1
t.send(b"/mcp")
t.expect(b"MCP servers")
os.write(t.fd, b"fixture\r")
t.expect(b"  Tools")
os.write(t.fd, b"unmatched-tool")
t.expect(b"No matching tools.")
os.write(t.fd, b"\x1b")
t.expect(b"MCP servers")
os.write(t.fd, b"\x1b")
t.expect(b"gx> ")
assert lifecycle.read_text().splitlines() == [first_start]
assert wire.read_text().count("server/discover") == 1
# Completion follows the active process, then picks up an edited definition
# while the menu stays open. Reading the new status cannot start the server.
os.write(t.fd, b"/mcp show fi")
t.expect("❯ show fixture".encode())
t.expect(b"ready, 2 tools")
cfg["env"]["REVISION"] = "updated"
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
t.expect(b"not started")
assert lifecycle.read_text().splitlines() == [first_start]
os.write(t.fd, b"\x15")
requests.clear()
exchange(t, "Call the reconfigured fixture.")
started, stopped, replacement = lifecycle.read_text().splitlines()
assert started == first_start and stopped == "stop " + first_pid and replacement != started
assert wire.read_text().count("server/discover") == 2
t.send(b"/new")
t.expect(b"Started a new session.")
assert lifecycle.read_text().splitlines()[-1] == "stop " + replacement.split()[1]
requests.clear()
exchange(t, "Call the fixture in the new session.")
third_start = lifecycle.read_text().splitlines()[-1]
assert third_start.startswith("start ") and third_start != replacement
t.send(b"/mcp remove fixture")
t.expect(b"Removed fixture")
t.expect(b"gx> ")
assert lifecycle.read_text().splitlines()[-1] == "stop " + third_start.split()[1]
t.close(terminate=True)
del cfg["env"]["LIFECYCLE"], cfg["env"]["REVISION"], cfg["shared"]

# Two terminal processes keep independent sessions while a shared server
# survives the first detach. Socket-restricted hosts exercise private stdio.
with tempfile.TemporaryDirectory(dir="/tmp") as probe_dir, socket.socket(socket.AF_UNIX) as probe:
    try:
        probe.bind(str(Path(probe_dir) / "probe"))
        can_share = True
    except PermissionError:
        can_share = False
if can_share:
    for shared in (True, False):
        lifecycle.write_text("")
        wire.write_text("")
        cfg["env"]["LIFECYCLE"] = str(lifecycle)
        if shared:
            cfg.pop("shared", None)
        else:
            cfg["shared"] = False
        mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
        first = Terminal(flags=("--full-access",))
        second = Terminal(flags=("--full-access",))
        for session in (first, second):
            requests.clear()
            exchange(session, "Call the fixture.")
            assert "STDIO_ECHO_OK" in requests[-1]["messages"][-1]["content"]
        starts = lifecycle.read_text().splitlines()
        assert len(starts) == (1 if shared else 2) and all(x.startswith("start ") for x in starts)
        first.close()
        requests.clear()
        exchange(second, "Call the fixture again.")
        assert "STDIO_ECHO_OK" in requests[-1]["messages"][-1]["content"]
        second.close()
        assert wire.read_text().count("tools/call") == 3
        assert sorted(lifecycle.read_text().splitlines()) == sorted(starts + [x.replace("start", "stop") for x in starts])
    del cfg["shared"], cfg["env"]["LIFECYCLE"]

# Only increasing progress keeps a headless tool call alive.
for mode, expected in [("timed-progress", "TIMED_TOOL_OK"), ("timed-stale", "operation timeout")]:
    cfg["env"]["MODE"] = mode
    cfg["operation_timeout_ms"] = 500
    mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
    requests.clear()
    steps = [("toolbox", {"run": alias, "arguments": typed})]
    t = Terminal(flags=("ask", "--json", "--no-save", "--yolo", "Call the slow fixture."), first_output=b"Session continued.")
    t.close(finished=True)
    assert expected in requests[-1]["messages"][-1]["content"], requests[-1]["messages"][-1]

# A server operation deadline cancels the outstanding wire request. The
# model receives the timeout and can finish the same conversation.
cancelled_call = tmp / "cancelled-call"
cfg["env"].update(MODE="timeout", CANCELLED=str(cancelled_call))
cfg["operation_timeout_ms"] = 300
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
wire.write_text("")
requests.clear()
steps = [("toolbox", {"run": alias, "arguments": typed})]
t = Terminal(flags=("ask", "--json", "--no-save", "--yolo", "Call the stalled fixture."), first_output=b"Session continued.")
t.close(finished=True)
failure = requests[-1]["messages"][-1]["content"]
assert "gx stopped waiting for MCP server 'fixture': it did not answer within its operation timeout." in failure, failure
assert "The tool may have run." in failure and "Raise operation_timeout_ms" in failure
assert cancelled_call.read_text().isdigit() and wire.read_text().splitlines().count("tools/call") == 1
del cfg["operation_timeout_ms"], cfg["env"]["CANCELLED"]

# Interrupting an active call reaps its process and permits a fresh connection.
started_call = tmp / "started-call"
cfg["env"].update(MODE="stall-once", STARTED_CALL=str(started_call))
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
wire.write_text("")
requests.clear()
reports=tmp/"interrupted-tool-trace"
reports.mkdir()
t = Terminal(flags=("--full-access",),extra_env={"TMPDIR":str(reports)})
t.send(b"Call the blocking fixture.")
t.wait_for(lambda: started_call.exists() and started_call.read_text(), "MCP fixture started the tool call")
os.write(t.fd, b"\x03")
t.expect(b"Interrupted.")
try:
    os.kill(int(started_call.read_text()), 0)
except ProcessLookupError:
    pass
else:
    raise AssertionError("interrupted MCP process survived the turn")
t.send(b"/trace")
t.expect(b"Review and redact it before sharing.")
report,=reports.glob("gx-trace-*.jsonl")
rows=[json.loads(line) for line in report.read_text().splitlines()]
stopped,=[r for r in rows if r["type"]=="interrupted_turn"]
problem,=[r for r in rows if r["type"]=="problem" and r["kind"]=="interrupted_turn"]
assert stopped["in_flight_tool"]==problem["in_flight_tool"]=="toolbox"
assert json.loads(stopped["in_flight_args"])=={"run":alias,"arguments":typed}
assert stopped["completed_tools"]==[] and problem["completed_tools"]==0
requests.clear()
exchange(t, "Call the fixture on a new connection.")
assert wire.read_text().count("server/discover") == 2 and wire.read_text().count("tools/call") == 2
assert "STDIO_ECHO_OK" in requests[-1]["messages"][-1]["content"]
t.close(terminate=True)
del cfg["env"]["STARTED_CALL"]

# A lost tool reply is ambiguous. Only a new user turn calls the tool again.
started_call.unlink()
cfg["env"].update(MODE="lose-owner", STARTED_CALL=str(started_call))
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
wire.write_text("")
requests.clear()
t = Terminal(flags=("--full-access",))
t.send(b"Call the fixture once.")
t.wait_for(lambda: started_call.exists() and started_call.read_text(), "MCP fixture started the tool call")
server_pid, parent_pid = map(int, started_call.read_text().split())
if can_share:
    args = subprocess.check_output(["ps", "-p", str(parent_pid), "-o", "args="], text=True)
    assert "--gx-internal-mcp-owner" in args, args
    os.kill(parent_pid, signal.SIGKILL)
else:
    assert parent_pid == t.pid
    os.kill(server_pid, signal.SIGKILL)
t.expect(b"Session continued.")
t.expect(b"gx> ")
assert "MCP server 'fixture' ended the call: the server went away. The tool may have run." in requests[-1]["messages"][-1]["content"]
assert wire.read_text().count("tools/call") == 1
requests.clear()
exchange(t, "Call the fixture again.")
assert wire.read_text().count("server/discover") == 2 and wire.read_text().count("tools/call") == 2
assert "STDIO_ECHO_OK" in requests[-1]["messages"][-1]["content"]
t.close()
del cfg["env"]["STARTED_CALL"]

# Change the tool catalog after gx has displayed the old tool's approval.
trigger = tmp / "change-tool-list"
cfg["env"].update(MODE="changing", CHANGE=str(trigger))
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
wire.write_text("")
requests.clear()
steps = [("toolbox", {"search": "echo", "server": "fixture"}),
         ("toolbox", {"run": alias, "arguments": typed}),
         ("toolbox", {"run": "mcp_fixture_fresh", "arguments": typed})]
t = Terminal(flags=("--ask",))
t.send(b"Find echo, call it, then call fresh.")
t.expect(b"Allow? [y/N]")
t.send(b"y")  # approve the initial toolbox search
t.expect("MCP tool · mcp_fixture_echo".encode())
t.expect(b"Allow this MCP tool call?")
trigger.touch()
t.wait_for(lambda: Path(str(trigger) + ".observed").exists(), "MCP fixture observed the tools change")
t.send(b"y")
t.expect("MCP tool · mcp_fixture_fresh".encode())
t.expect(b"Allow this MCP tool call?")
assert "no longer available" in requests[-1]["messages"][-1]["content"]
assert "tools/call" not in wire.read_text()
t.send(b"y")
t.expect(b"Session continued.")
assert wire.read_text().count("tools/list") == 4  # two complete two-page lists
assert wire.read_text().count("tools/call") == 1
assert "STDIO_ECHO_OK" in requests[-1]["messages"][-1]["content"]
t.close(terminate=True)

# Denying a run, including one with no earlier open, starts no process.
wire.write_text("")
requests.clear()
steps = [("toolbox", {"run": alias, "arguments": typed})]
t = Terminal(flags=("--ask",))
t.send(b"Try the fixture echo tool.")
t.expect("MCP tool · mcp_fixture_echo".encode())
t.expect(b"Allow this MCP tool call?")
t.send(b"n")
t.expect(b"Session continued.")
assert wire.read_text() == ""
t.close(terminate=True)
# A configuration change while the approval prompt is open invalidates the call.
wire.write_text("")
requests.clear()
t = Terminal(flags=("--ask",))
t.send(b"Try the fixture tool once more.")
t.expect(b"Allow this MCP tool call?")
cfg["env"]["CHANGED"] = "new configuration"
mcp_file.write_text(json.dumps({"mcpServers": {"fixture": cfg}}))
t.send(b"y")
t.expect(b"Session continued.")
assert "changed; start a new turn" in requests[-1]["messages"][-1]["content"]
assert wire.read_text() == ""
t.close(terminate=True)
mcp_file.unlink()

# Manage a project server through its complete CLI and agent lifecycle.
project_file.write_text('{"note":1.50,"mcp":{"keep":true},"mcpServers":{}}')
project_file.chmod(0o640)
mcp("add", "--project", "--env", "MODE=modern", "--env", "WIRE=" + str(wire),
    "--env", "EXPECTED_DIR=" + str(repo), "fixture-added", "--", sys.executable,
    str(root / "tests/integration/mcp_stdio.py"), "-h", "two words")
saved = project_file.read_bytes()
assert b"1.50" in saved and project_file.stat().st_mode & 0o777 == 0o640
added_server = json.loads(saved)["mcpServers"]["fixture-added"]
assert added_server["args"][-2:] == ["-h", "two words"]
assert json.loads(mcp("list", "--json").stdout)["servers"][0]["status"] == "waiting_for_approval"
assert mcp("add", "--project", "fixture-added", "--", "false", check=False).returncode == 1
assert project_file.read_bytes() == saved
mcp("approve", "fixture-added")
wire.write_text("")
requests.clear()
steps = [("toolbox", {"search": "echo", "server": "fixture-added", "limit": 1})]
t = Terminal(flags=("--full-access",))
exchange(t, "Find the newly added echo tool.")
alias_added = json.loads(requests[-1]["messages"][-1]["content"])["mcp_tools"][0]["name"]
requests.clear()
steps = [("toolbox", {"run": alias_added, "arguments": typed})]
exchange(t, "Call the newly added echo tool.")
assert "STDIO_ECHO_OK" in requests[-1]["messages"][-1]["content"]
t.close(terminate=True)
mcp("add", "--no-login", "fixture-added", "https://example.invalid/mcp", "--header", "X-Key=${GX_FIXTURE_UNUSED}")
assert mcp_file.stat().st_mode & 0o777 == 0o600
assert mcp("remove", "fixture-added", check=False).returncode == 2
assert project_file.read_bytes() == saved
mcp("remove", "--global", "fixture-added")
mcp("remove", "fixture-added")
assert json.loads(mcp("list", "--json").stdout)["servers"] == []
t = Terminal()
t.send(b"""/mcp add --project 'quoted' -- echo "two words" '' -h""")
t.expect(b"Added quoted")
assert json.loads(project_file.read_text())["mcpServers"]["quoted"]["args"] == ["two words", "", "-h"]
t.close(terminate=True)
for text in ('{"mcpServers":{}, "mcpServers":{}}', '{"note":[{"a":2,"a":3}]}', '{'):
    project_file.write_text(text)
    assert mcp("add", "--project", "x", "--", "true", check=False).returncode == 1
    assert project_file.read_text() == text
project_file.unlink()
shared = tmp / "shared-mcp.json"
shared.write_bytes(saved)
for link in (os.link, os.symlink):
    link(shared, project_file)
    assert mcp("remove", "--project", "fixture-added", check=False).returncode == 1
    assert os.path.samefile(shared, project_file) and shared.read_bytes() == saved
    project_file.unlink()
mcp_file.write_text('{"mcp_servers":{"lost":{"command":"true"}}}')
before = mcp_file.read_bytes()
for args in (("add", "example", "--", "true"), ("remove", "lost")):
    refused = mcp(*args, check=False)
    assert refused.returncode == 1 and "mcp_servers" in refused.stderr
    assert mcp_file.read_bytes() == before
mcp_file.write_text("   ")
writers = [subprocess.Popen([binary, "mcp", "add", name, "--", "true"], cwd=repo, env=mcp_env,
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE) for name in ("a", "b", "c")]
for writer in writers:
    stdout, stderr = writer.communicate(timeout=10)
    assert writer.returncode == 0, (stdout, stderr)
assert set(json.loads(mcp_file.read_text())["mcpServers"]) == {"a", "b", "c"}
mcp_file.unlink()

# Removing an HTTP definition deletes only its scoped saved credential.
remove_home = tmp / "remove-login"
remove_a, remove_b = tmp / "remove-a", tmp / "remove-b"
remove_store = remove_home / "mcp-credentials"
remove_store.mkdir(mode=0o700, parents=True)
remove_a.mkdir()
remove_b.mkdir()
remove_url = "https://fixture.example/mcp"
remove_cfg = json.dumps({"mcpServers": {"web": {"type": "http", "url": "https://${GX_REMOVE_HOST}/mcp"}}})
for target in [remove_home / "mcp.json", remove_a / ".mcp.json", remove_b / ".mcp.json"]:
    target.write_text(remove_cfg)
remove_file = remove_store / "credentials-v3.json"
entries = [{"name": "web", "url": remove_url, "credential": "fixture-credential", **scope} for scope in
           ({}, {"workspace": str(remove_a)}, {"workspace": str(remove_b)}, {"mod_name": "pack"})]
remove_file.write_text(json.dumps({"version": 2, "servers": entries}))
remove_file.chmod(0o600)
def remove_web(scope, workspace=remove_a):
    return subprocess.run([binary, "mcp", "remove", *scope, "web"], cwd=workspace,
                          env=dict(mcp_env, GX_HOME=str(remove_home), GX_REMOVE_HOST="fixture.example"), text=True, capture_output=True)
assert remove_web([]).returncode == 2
assert json.loads(remove_file.read_text())["servers"] == entries
result = remove_web(["--project"])
assert result.returncode == 0 and "and deleted its login" in result.stdout, result
assert json.loads(remove_file.read_text())["servers"] == [entries[0], *entries[2:]]
remove_file.chmod(0o400)
try:
    result = remove_web(["--global"])
    assert result.returncode == 1 and not result.stdout and "couldn't delete its saved login" in result.stderr, result
    assert "web" not in json.loads((remove_home / "mcp.json").read_text())["mcpServers"]
    assert json.loads(remove_file.read_text())["servers"] == [entries[0], *entries[2:]]
finally:
    remove_file.chmod(0o600)
(remove_home / "mcp.json").write_text(remove_cfg)
assert "and deleted its login" in remove_web(["--global"]).stdout
assert json.loads(remove_file.read_text())["servers"] == entries[2:]

# Exercise the same HTTP transport through interactive discovery and an approved tool call.
os.environ["GX_MCP_HTTP_TEST_BEARER"] = "fixture-private"
os.environ["GX_MCP_HTTP_TEST_WORKSPACE"] = "http-workspace"
port = server.server_port if server else 80
# A callback pasted during discovery belongs to the login even if the user
# interrupts before the issuer replies.
login_probe_started = threading.Event()
login_probe_release = threading.Event()
login_home = tmp / "private-callback-profile"
login_home.mkdir()
(login_home / "mcp.json").write_text(json.dumps({"mcpServers": {"web": {
    "type": "http", "url": f"http://127.0.0.1:{port}/login-wait"}}}))
t = Terminal(extra_env={"GX_HOME": str(login_home)})
t.send(b"/mcp login --no-browser web")
t.expect(b"Callback URL (hidden)> ")
try:
    assert login_probe_started.wait(5)
    private_code = b"private-authorization-fixture"
    os.write(t.fd, b"\x1b[200~http://127.0.0.1/callback?code=" + private_code + b"\x1b[201~")
    t.expect(b"Callback pasted. Press Enter to submit.")
    t.send(b"")
    os.write(t.fd, b"\x03")
    t.expect(b"gx> ")
finally:
    login_probe_release.set()
t.send(b"/status")
t.expect(b"Status\r\n")
t.close(terminate=True)
assert private_code not in t.output
assert all(private_code not in path.read_bytes() for path in login_home.rglob("*") if path.is_file())

# Enter runs the selected auth action directly. An unauthorized server with a
# saved credential offers both actions, then only Log in after logging out.
menu_url = f"http://127.0.0.1:{port}/menu-auth"
(login_home / "mcp.json").write_text(json.dumps({"mcpServers": {"web": {
    "type": "http", "url": menu_url}}}))
menu_store = login_home / "mcp-credentials"
menu_store.mkdir(mode=0o700, exist_ok=True)
menu_grants = menu_store / "credentials-v3.json"
menu_grants.write_text(json.dumps({"version": 2, "servers": [{
    "name": "web", "url": menu_url, "credential": json.dumps({
        "access": "menu-private-token", "method": "none", "client_id": "fixture",
        "token_endpoint": f"http://127.0.0.1:{port}/token", "resource": menu_url})}]}))
menu_grants.chmod(0o600)
requests.clear()
steps = [("toolbox", {"search": "echo", "server": "web"})]
t = Terminal(extra_env={"GX_HOME": str(login_home)}, flags=("ask", "--yolo", "--no-save", "--no-color", "Find the web tools."),
             first_output=b"gx ask --help")
t.expect(b"Session continued.")
t.close(finished=True)
menu_result = next(json.loads(m["content"]) for m in requests[-1]["messages"] if m["role"] == "tool")
auth_result = menu_result["authentication_required"]
assert auth_result["interactive"] and auth_result["server"] == "web"
assert 'web refused the saved login (invalid_token: &quot;No authorization provided&quot;).' in auth_result["message"]
assert "gx mcp login web" in auth_result["message"] and "menu-private-token" not in json.dumps(requests)
# Feedback opens the project's issue form. It takes no session data and
# creates no trace file, including when the browser launcher fails.
feedback_dir = tmp / "feedback"
feedback_dir.mkdir()
url = "https://github.com/skanga/gx/issues/new"
captured_url = feedback_dir / "url"
launcher = feedback_dir / ("open" if sys.platform == "darwin" else "xdg-open")
launcher.write_text('#!/bin/sh\n[ "$#" -eq 1 ] || exit 2\nprintf "%s" "$1" > "$CAPTURE_URL"\n')
launcher.chmod(0o755)
t = Terminal(extra_env={"GX_HOME": str(feedback_dir / "profile"), "TMPDIR": str(feedback_dir),
                        "CAPTURE_URL": str(captured_url), "PATH": str(feedback_dir) + os.pathsep + os.environ["PATH"]})
t.send(b"/feedback")
t.expect(("Opened " + url + ".").encode())
assert captured_url.read_text() == url
launcher.write_text("#!/bin/sh\nexit 1\n")
t.send(b"/feedback")
t.expect(("Could not open " + url + ". Open it manually.").encode())
assert not list(feedback_dir.glob("gx-trace-*"))
t.close()

trace_dir = tmp / "trace-reports"
trace_dir.mkdir()
t = Terminal(extra_env={"GX_HOME": str(login_home), "TMPDIR": str(trace_dir)})
t.expect("web refused the saved login · /mcp".encode())
t.send(b"/trace")
t.expect(b"Review and redact it before sharing.")
trace_file, = trace_dir.glob("gx-trace-*.jsonl")
assert trace_file.stat().st_mode & 0o777 == 0o600
trace_text = trace_file.read_text()
assert "menu-private-token" not in trace_text
records = [json.loads(line) for line in trace_text.splitlines()]
assert records[-1] == {"type": "end", "records": len(records)-1}
sign_in, = [r for r in records if r["type"] == "mcp_sign_in_event"]
assert (sign_in["sequence"], sign_in["server"], sign_in["kind"], sign_in["reason"]) == (1, "web", "needs_login", "login_refused")
summary, = [r for r in records if r["type"] == "mcp_sign_ins"]
assert summary == {"type":"mcp_sign_ins","capacity":32,"retained":1,"dropped":0}
problem, = [r for r in records if r["type"] == "problem"]
assert problem["kind"] == "mcp_server" and problem["issue"] == "needs_login" and problem["reason"] == "login_refused"
assert problem["error"] == 'web refused the saved login (invalid_token: "No authorization provided").'
server_row, = [r for r in records if r["type"] == "mcp_server"]
assert server_row["name"] == "web" and server_row["needs_login"] and not server_row["signed_in"]
t.send(b"/mcp")
t.expect(b"MCP servers")
t.send(b"")
t.expect(b"/mcp login web")
t.expect(b"/mcp logout web")
assert b'web refused the saved login (invalid_token: "No authorization provided").' in t.output
os.write(t.fd, b"\x1b[B\r")
t.expect(b"Signed out of web here")
t.expect(b"/mcp login web")
assert not json.loads(menu_grants.read_text())["servers"]
t.send(b"")
t.expect(b"Callback URL (hidden)> ")
t.expect(b"no usable authorization server in resource metadata")
t.expect(b"/mcp login web")
os.write(t.fd,b"\x03")
t.expect(b"gx> ")
t.send(b"/trace")
t.expect(b"Review and redact it before sharing.")
failed_trace, = set(trace_dir.glob("gx-trace-*.jsonl")) - {trace_file}
failed_records = [json.loads(line) for line in failed_trace.read_text().splitlines()]
outcomes = [r for r in failed_records if r["type"] == "mcp_sign_in_event"]
assert [(r["kind"], r["reason"]) for r in outcomes] == [
    ("needs_login","login_refused"), ("needs_login","no_login"), ("sign_in_failed","discovery")], outcomes
assert all(r["server"] == "web" and r["sequence"] == i+1 for i,r in enumerate(outcomes))
failure, = [r for r in failed_records if r["type"] == "problem"]
assert failure["reason"] == "discovery" and "error" not in failure, failure
t.close(terminate=True)
assert b"menu-private-token" not in t.output

# Profile HTTP additions check the newly saved server. A headless terminal
# gives the explicit login command and keeps the new entry available.
add_home = tmp / "post-add-login"
t = Terminal(extra_env={"GX_HOME": str(add_home), "GX_NO_OPEN_BROWSER": "1"})
t.send(f"/mcp add guarded {menu_url}".encode())
t.expect(b"Added guarded")
t.expect(b"Sign in with: gx mcp login guarded")
t.expect(b"gx> ")
assert json.loads((add_home / "mcp.json").read_text())["mcpServers"]["guarded"]["url"] == menu_url
t.close()

# A graphical session enters login after the challenge. This fixture omits
# issuer metadata, so the diagnostic should leave the server saved.
with patch.dict(os.environ, DISPLAY=":fixture"):
    for key in ("GX_NO_OPEN_BROWSER", "FX_NO_OPEN_BROWSER", "SSH_CONNECTION"):
        os.environ.pop(key, None)
    t = Terminal(extra_env={"GX_HOME": str(add_home)})
    t.send(f"/mcp add retry {menu_url}".encode())
    t.expect(b"retry needs a login.")
    t.expect(b"retry is added. Sign in later with: gx mcp login retry")
    t.expect(b"gx> ")
    t.close()
assert "retry" in json.loads((add_home / "mcp.json").read_text())["mcpServers"]

# A fresh process can finish an MCP sign-out whose issuer was unavailable.
retry_home = tmp / "retry-mcp-signout"
retry_store = retry_home / "mcp-credentials"
retry_store.mkdir(parents=True, mode=0o700)
retry_env = {"GX_HOME": str(retry_home)}
(retry_home / "mcp.json").write_text(json.dumps({"mcpServers": {"web": {"type": "http", "url": menu_url}}}))
retry_grant = {"access": "active-fixture", "refresh": "retry-private", "method": "none", "client_id": "fixture",
               "revocation_endpoint": f"http://127.0.0.1:{port}/mcp-test-revocation"}
retry_file = retry_store / "credentials-v3.json"
retry_queue = retry_home / "mcp-revocations.json"
for trigger in ("logout", "startup"):
    retry_file.write_text(json.dumps({"version": 2, "servers": [
        {"name": "web", "url": menu_url, "credential": json.dumps(retry_grant)}]}))
    retry_file.chmod(0o600)
    mcp_revocations = []
    mcp_revocation_status = 503
    t = Terminal(extra_env=retry_env, flags=("mcp", "logout", "web"), first_output=b"gx will try again later.")
    t.close(finished=True)
    assert len(mcp_revocations) == 1 and not json.loads(retry_file.read_text())["servers"]
    assert retry_queue.stat().st_mode & 0o777 == 0o600
    item, = json.loads(retry_queue.read_text())["entries"]
    assert item["refresh_token"] == "retry-private" and "active-fixture" not in retry_queue.read_text()
    mcp_revocation_status = 204
    if trigger == "logout":
        t = Terminal(extra_env=retry_env, flags=("mcp", "logout", "web"), first_output=b"wasn't signed in")
        t.close(finished=True)
    else:
        t = Terminal(extra_env=retry_env)
        deadline = time.monotonic() + 5
        while retry_queue.exists() and time.monotonic() < deadline:
            time.sleep(.02)
        t.close()
    assert len(mcp_revocations) == 2 and not retry_queue.exists()
    assert b"retry-private" not in t.output

# A detached process gets no SIGHUP when the master closes. Check its actual
# exit code and capture stderr separately. EOF alone on a pipe stays live.
hangup_origin = f"http://127.0.0.1:{port}"
hangup_url = hangup_origin + "/hangup"
login_check_hold, login_check_started, login_check_release = (threading.Event() for _ in range(3))
other_login_requested = threading.Event()
refuse_new_login = threading.Event()
recovery_active = threading.Event()
refuse_working_login = threading.Event()
login_recovery_wire = []
def check_repeated_callback_port():
    global hangup_query
    home = tmp / "login-fixed-port"
    home.mkdir()
    callback_port = 28321  # Address used by the pipe-based callback fixture.
    if server:
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            callback_port = reservation.getsockname()[1]
    config = {"type": "http", "url": hangup_url, "oauth": {"callback_port": callback_port}}
    (home / "mcp.json").write_text(json.dumps({"mcpServers": {"web": config}}))
    env = {"GX_HOME": str(home)}
    recovery_active.set()
    try:
        for _ in range(8):
            term = Terminal(extra_env=env, flags=("mcp", "login", "--no-browser", "web"),
                            first_output=b"Then paste the address")
            address = re.search(rb"http://[^\s]+/approve\?[^\s]+", term.output)[0].decode()
            hangup_query = parse_qs(urlsplit(address).query)
            redirect, = hangup_query["redirect_uri"]
            assert redirect == f"http://127.0.0.1:{callback_port}/callback", redirect
            callback = redirect + "?" + urlencode({"code": "callback-fixture", "state": hangup_query["state"][0]})
            if server:
                with urlopen(callback, timeout=5) as reply:
                    assert reply.status == 200
            else:
                term.send(callback.encode())
            term.expect(b"Signed in to web.")
            term.close(finished=True)
            logout = Terminal(extra_env=env, flags=("mcp", "logout", "web"), first_output=b"Signed out of web")
            logout.close(finished=True)
    finally:
        recovery_active.clear()
        login_recovery_wire.clear()

check_repeated_callback_port()

def check_login_disconnects():
    global hangup_query
    for mode in ("terminal", "pipe", "devnull", "closed", "signal", "add", "success", "expired", "denied"):
        if mode == "signal" and signal.getsignal(signal.SIGHUP) == signal.SIG_IGN:
            continue
        state = tmp / ("login-disconnect-" + mode)
        state.mkdir()
        if mode != "add":
            (state / "mcp.json").write_text(json.dumps({"mcpServers": {"web": {"type": "http", "url": hangup_url}}}))
        args = ["add", "web", hangup_url] if mode == "add" else ["login", "--no-browser", "web"]
        env = dict(os.environ, GX_HOME=str(state), DISPLAY=":fixture", PATH=str(state))
        for key in ("GX_NO_OPEN_BROWSER", "FX_NO_OPEN_BROWSER", "SSH_CONNECTION"):
            env.pop(key, None)
        child_fds = ()
        if not server:
            reader, write_request = os.pipe()
            read_reply, writer = os.pipe()
            child_fds = (read_reply, write_request)
            for fd in child_fds:
                os.set_blocking(fd, False)
            env.update(GX_FIXTURE_READ=str(read_reply), GX_FIXTURE_WRITE=str(write_request))
            threading.Thread(target=serve_fixture_pipe, args=(reader, writer), daemon=True).start()
        master, slave = pty.openpty()
        if mode == "closed":
            os.close(master)
            master = None
        stdin = {"pipe": subprocess.PIPE, "success": subprocess.PIPE, "expired": subprocess.PIPE, "denied": subprocess.PIPE, "devnull": subprocess.DEVNULL}.get(mode, slave)
        try:
            with subprocess.Popen([binary, "mcp", *args], stdin=stdin, stdout=slave if master is not None else subprocess.PIPE,
                                  stderr=subprocess.PIPE, cwd=repo, env=env, start_new_session=True, pass_fds=child_fds) as proc:
                for fd in child_fds:
                    os.close(fd)
                try:
                    if mode == "pipe":
                        proc.stdin.close()
                    if master is not None:
                        output = b""
                        deadline = time.monotonic() + 5
                        needle = b"/approve?" if mode == "add" else b"Then paste the address"
                        while needle not in output:
                            assert select.select([master], [], [], max(0, deadline-time.monotonic()))[0], output
                            output += os.read(master, 65536)
                        time.sleep(.25)
                        assert proc.poll() is None, mode
                        if mode in ("success", "expired", "denied"):
                            authorize = re.search(rb"http://[^\s]+/approve\?[^\s]+", output)[0].decode()
                            hangup_query = parse_qs(urlsplit(authorize).query)
                            answer = {"state": hangup_query["state"][0]}
                            if mode == "denied":
                                answer.update(error="access_denied", error_description="User declined.")
                            else:
                                answer["code"] = "expired-fixture-code" if mode == "expired" else "callback-fixture"
                            callback = hangup_query["redirect_uri"][0] + "?" + urlencode(answer)
                            proc.stdin.write((callback + "\n").encode())
                            proc.stdin.close()
                        elif mode == "signal":
                            proc.send_signal(signal.SIGHUP)
                        else:
                            os.close(master)
                            master = None
                    assert proc.wait(timeout=3) == {"success": 0, "expired": 1, "denied": 1}.get(mode, 129), (mode, proc.returncode)
                    stderr = proc.stderr.read()
                    if mode == "expired":
                        assert stderr == b"Couldn't sign in to web: it didn't accept the sign-in (invalid_grant: expired\\x1b[31m).\n", stderr
                    elif mode == "denied":
                        assert stderr == b"Couldn't sign in to web: the sign-in page returned an error (User declined).\n", stderr
                    else:
                        assert not stderr, (mode, stderr)
                finally:
                    if proc.poll() is None:
                        proc.kill()
        finally:
            if master is not None:
                os.close(master)
            os.close(slave)
        if mode == "add":
            assert json.loads((state / "mcp.json").read_text())["mcpServers"]["web"]["url"] == hangup_url
        grant_file = state / "mcp-credentials" / "credentials-v3.json"
        if mode == "success":
            entry, = json.loads(grant_file.read_text())["servers"]
            assert json.loads(entry["credential"])["access"] == "callback-access"
        else:
            assert not grant_file.exists()

check_login_disconnects()

# A sign-out while the issued token is being checked, or a removal while the
# browser is open, ends the one login and leaves its event in the report.
def check_interrupted_login(command, keep_other):
    global hangup_query
    home = tmp / ("login-control-" + command + str(keep_other))
    home.mkdir()
    servers = {"web":{"type":"http","url":hangup_url}}
    if keep_other:
        servers["other"] = {"type":"http","url":hangup_url,"enabled":False}
    config = home / "mcp.json"
    config.write_text(json.dumps({"mcpServers":servers}))
    term = Terminal(extra_env={"GX_HOME":str(home),"TMPDIR":str(home)})
    term.send(b"/mcp login --no-browser web")
    term.expect(b"Then paste the address")
    try:
        if command == "logout":
            login_check_started.clear()
            login_check_release.clear()
            login_check_hold.set()
            auth_url = re.search(rb"http://[^\s]+/approve\?[^\s]+",term.output)[0].decode()
            hangup_query = parse_qs(urlsplit(auth_url).query)
            callback = hangup_query["redirect_uri"][0] + "?" + urlencode({
                "code":"callback-fixture","state":hangup_query["state"][0]})
            term.send(callback.encode())
            assert login_check_started.wait(5)
        # Clipboard text is always a callback candidate, even if it looks like a command.
        os.write(term.fd,b"\x1b[200~/mcp remove web\x1b[201~")
        term.expect(b"Callback pasted.")
        term.send(b"")
        term.send(("/mcp "+command+" web").encode())
        notice = b"signed out before the server answered" if command == "logout" else b"the MCP config changed before the browser came back"
        term.expect(b"Couldn't sign in to web: "+notice)
    finally:
        login_check_release.set()
        login_check_hold.clear()
    term.expect(b"gx> ")
    term.send(b"/trace")
    term.expect(b"Review and redact it before sharing.")
    report, = home.glob("gx-trace-*.jsonl")
    records = [json.loads(line) for line in report.read_text().splitlines()]
    failed, = [r for r in records if r["type"] == "mcp_sign_in_event" and r["kind"] == "sign_in_failed"]
    assert failed["server"] == "web" and failed["reason"] == ("signed_out" if command == "logout" else "config_changed")
    assert "callback-fixture" not in report.read_text() and "callback-access" not in report.read_text()
    assert not (home / "mcp-credentials" / "credentials-v3.json").exists()
    if command == "remove":
        assert all(r.get("name") != "web" for r in records if r["type"] in ("problem","mcp_server"))
        assert any(r["type"] == "mcp_server" and r["name"] == "other" for r in records) == keep_other
    else:
        assert "web" in json.loads(config.read_text())["mcpServers"]
    term.close()

check_interrupted_login("remove", False)
check_interrupted_login("remove", True)
check_interrupted_login("logout", False)

def save_fixture_login(saved, access, refresh=None):
    credential = {"access": access, "method": "none", "client_id": "fixture", "resource": hangup_url,
                  "token_endpoint": hangup_origin + "/hangup-token"}
    if refresh is not None:
        credential["refresh"] = refresh
    entry = {"name": "web", "url": hangup_url, "credential": json.dumps(credential)}
    upcoming = saved.with_suffix(".tmp")
    upcoming.write_text(json.dumps({"version": 2, "servers": [entry]}))
    upcoming.chmod(0o600)
    upcoming.replace(saved)

# Another session saves a usable token while this session's token is being
# confirmed. Listing servers must complete while verification is still pending.
def check_concurrent_login(signed_out):
    global hangup_query
    home = tmp / ("login-concurrent-signout" if signed_out else "login-concurrent-save")
    store = home / "mcp-credentials"
    store.mkdir(parents=True, mode=0o700)
    (home / "mcp.json").write_text(json.dumps({"mcpServers": {"web": {"type": "http", "url": hangup_url}}}))
    saved = store / "credentials-v3.json"
    save_fixture_login(saved, "expired-fixture")
    term = Terminal(extra_env={"GX_HOME": str(home)})
    login_check_release.clear()
    login_check_started.clear()
    login_check_hold.set()
    try:
        term.send(b"/mcp login --no-browser web")
        term.expect(b"Then paste the address")
        auth_url = re.search(rb"http://[^\s]+/approve\?[^\s]+", term.output)[0].decode()
        hangup_query = parse_qs(urlsplit(auth_url).query)
        callback = hangup_query["redirect_uri"][0] + "?" + urlencode({
            "code": "callback-fixture", "state": hangup_query["state"][0]})
        term.send(callback.encode())
        assert login_check_started.wait(5)
        if signed_out:
            saved.unlink()
        else:
            save_fixture_login(saved, "other-session-access")
        term.send(b"/mcp list")
        term.expect(b"TRANSPORT")
        login_check_release.set()
        if signed_out:
            term.expect(b"signed out before the server answered")
            assert not saved.exists() and b"Signed in to web." not in term.output
        else:
            term.expect(b"Signed in to web.")
            assert not other_login_requested.is_set()
            entry, = json.loads(saved.read_text())["servers"]
            assert json.loads(entry["credential"])["access"] == "callback-access"
    finally:
        login_check_release.set()
        login_check_hold.clear()
        term.close(terminate=True)

check_concurrent_login(False)
check_concurrent_login(True)

# A refused replacement leaves a working catalog alone. If sign-in was
# required, a valid credential saved by another session makes it usable again.
def check_saved_login_recovery(initial, after_quiet_period=False):
    global hangup_query
    home = tmp / ("login-recovery-" + initial + ("-later" if after_quiet_period else ""))
    store = home / "mcp-credentials"
    store.mkdir(parents=True, mode=0o700)
    (home / "mcp.json").write_text(json.dumps({"mcpServers": {"web": {"type": "http", "url": hangup_url}}}))
    saved = store / "credentials-v3.json"
    if initial != "missing":
        save_fixture_login(saved, initial)
    term = Terminal(extra_env={"GX_HOME": str(home), "TMPDIR": str(home)})
    refuse_new_login.set()
    try:
        term.send(b"/mcp show web")
        term.expect(b"working_tool" if initial == "working-fixture" else b"needs login")
        term.expect(b"gx> ")
        if initial != "expired-fixture":
            term.send(b"/mcp login --no-browser web")
            term.expect(b"Then paste the address")
            address = re.search(rb"http://[^\s]+/approve\?[^\s]+", term.output)[0].decode()
            hangup_query = parse_qs(urlsplit(address).query)
            callback = hangup_query["redirect_uri"][0] + "?" + urlencode({
                "code": "callback-fixture", "state": hangup_query["state"][0]})
            term.send(callback.encode())
            term.expect(b'web refused the new login (invalid_token: "Replacement refused").')
            term.expect(b"gx> ")
        if after_quiet_period:
            time.sleep(31)
        if initial != "working-fixture":
            save_fixture_login(saved, "working-fixture")
        term.send(b"/mcp list")
        term.expect(b"TRANSPORT")
        term.expect(b"ready")
        term.expect(b"gx> ")
        term.send(b"/mcp show web")
        term.expect(b"working_tool")
        term.expect(b"gx> ")
        assert term.output.count(b"Signed in to web.") == int(initial == "expired-fixture" or after_quiet_period)
        assert term.output.count(b"web refused the new login") == int(initial != "expired-fixture")
        assert b"callback-access" not in term.output
        entry, = json.loads(saved.read_text())["servers"]
        assert json.loads(entry["credential"])["access"] == "working-fixture"
    finally:
        refuse_new_login.clear()
        term.close(terminate=True)
    fresh = Terminal(extra_env={"GX_HOME": str(home)}, flags=("mcp", "show", "web"), first_output=b"working_tool")
    fresh.close(finished=True)

for initial_login in ("working-fixture", "missing", "expired-fixture"):
    check_saved_login_recovery(initial_login)
check_saved_login_recovery("missing", after_quiet_period=True)

# A live tool loses its login mid-session. The shell and model share the same
# refusal until another gx signs in. The next tool call then uses that login.
def check_tool_login_recovery():
    global steps, hangup_query
    home = tmp / "tool-login-recovery"
    store = home / "mcp-credentials"
    store.mkdir(parents=True, mode=0o700)
    (home / "mcp.json").write_text(json.dumps({"mcpServers": {"web": {"type": "http", "url": hangup_url}}}))
    saved = store / "credentials-v3.json"
    save_fixture_login(saved, "working-fixture", refresh="refused-refresh")
    env = {"GX_HOME": str(home)}
    recovery_active.set()
    tool = Terminal(extra_env=env, flags=("--yolo",))
    def call(prompt):
        requests.clear()
        tool.send(prompt)
        tool.expect(b"Session continued.")
        tool.expect(b"state=done:app=gx")
        return requests[-1]["messages"][-1]["content"]
    try:
        steps = [("toolbox", {"run": "mcp_web_working_tool", "arguments": {}})]
        assert "fixture tool answered" in call(b"Call the working tool.")
        refuse_working_login.set()
        assert "fixture tool answered" not in call(b"Call it again.")
        assert login_recovery_wire.count(("refresh", None)) == 1
        assert not json.loads(saved.read_text())["servers"]
        before = list(login_recovery_wire)
        for _ in range(2):
            tool.send(b"/mcp show web")
            tool.expect(b"status     needs login")
            tool.expect(b"gx> ")
        assert login_recovery_wire == before, (before, login_recovery_wire)
        other = Terminal(extra_env=env, flags=("mcp", "login", "--no-browser", "web"), first_output=b"Then paste the address")
        address = re.search(rb"http://[^\s]+/approve\?[^\s]+", other.output)[0].decode()
        hangup_query = parse_qs(urlsplit(address).query)
        other.send((hangup_query["redirect_uri"][0] + "?" + urlencode({
            "code": "callback-fixture", "state": hangup_query["state"][0]})).encode())
        other.expect(b"Signed in to web.")
        other.close(finished=True)
        assert "fixture tool answered" in call(b"Try with the new login.")
        calls = [auth for method, auth in login_recovery_wire if method == "tools/call"]
        assert calls == ["Bearer working-fixture", "Bearer working-fixture", "Bearer callback-access"], calls
    finally:
        tool.close(terminate=True)
        refuse_working_login.clear()
        recovery_active.clear()

check_tool_login_recovery()

# A running shell can learn about a server after its credential store becomes
# unreadable. The failure identifies the file and clears once the file is fixed.
def check_unreadable_login_reload():
    home = tmp / "unreadable-mcp-reload"
    store = home / "mcp-credentials"
    store.mkdir(parents=True, mode=0o700)
    saved = store / "credentials-v3.json"
    save_fixture_login(saved, "working-fixture")
    term = Terminal(extra_env={"GX_HOME": str(home), "TMPDIR": str(home)})
    try:
        original = saved.read_bytes()
        newer = json.loads(original)
        newer["version"] = 3
        saved.write_text(json.dumps(newer))
        term.send(("/mcp add --no-login web " + hangup_url).encode())
        term.expect(b"Added web")
        term.expect("web failed · /mcp".encode())
        for args in (("list", "--json"), ("login", "--no-browser", "web"), ("logout", "web")):
            cli = subprocess.run([binary, "mcp", *args], env=dict(os.environ, GX_HOME=str(home)), cwd=repo,
                                 stdin=subprocess.DEVNULL, capture_output=True, timeout=10)
            if args[0] == "list":
                assert cli.returncode == 0 and json.loads(cli.stdout)["servers"][0]["name"] == "web"
            else:
                assert cli.returncode == 1 and not cli.stdout, cli
                assert b"credentials-v3.json" in cli.stderr and b"try again" in cli.stderr, cli.stderr
            assert json.loads(saved.read_bytes()) == newer
        term.send(b"/mcp show web")
        term.expect(b"status     failed")
        term.expect(b"credentials-v3.json couldn't be read")
        term.expect(b"gx> ")
        term.send(b"/trace")
        term.expect(b"Review and redact it before sharing.")
        report, = home.glob("gx-trace-*.jsonl")
        records = [json.loads(line) for line in report.read_text().splitlines()]
        assert any(r["type"] == "mcp_sign_in_event" and r["server"] == "web" and
                   r["kind"] == "needs_login" and r["reason"] == "store_unreadable" for r in records)
        assert "working-fixture" not in report.read_text()
        assert b"web needs login" not in term.output and b"Open this address" not in term.output
        saved.write_bytes(original)
        term.send(b"/mcp show web")
        term.expect(b"status     ready")
        term.expect(b"working_tool")
    finally:
        term.close(terminate=True)

check_unreadable_login_reload()

# The same shell recovers an MCP catalog after a temporary refresh failure.
# Keep the terminal idle between attempts so only its retry timer can renew it.
refresh_attempt_times = []
retry_home = tmp / "refresh-unavailable"
retry_store = retry_home / "mcp-credentials"
retry_store.mkdir(parents=True, mode=0o700)
(retry_home / "mcp.json").write_text(json.dumps({"mcpServers":{"web":{"type":"http","url":hangup_url}}}))
retry_file = retry_store / "credentials-v3.json"
save_fixture_login(retry_file, "expired-fixture", refresh="retry-refresh")
retry_doc = json.loads(retry_file.read_text())
entry, = retry_doc["servers"]
entry["credential"] = json.dumps(dict(json.loads(entry["credential"]), expires_at_ms=0))
retry_file.write_text(json.dumps(retry_doc))
t = Terminal(extra_env={"GX_HOME": str(retry_home)})
try:
    t.expect("web is retrying · /mcp".encode())
    assert json.loads(retry_file.read_text()) == retry_doc
    deadline = time.monotonic() + 10
    while "rotated-fixture" not in retry_file.read_text() and time.monotonic() < deadline:
        time.sleep(.03)
    assert len(refresh_attempt_times) == 2 and refresh_attempt_times[1] - refresh_attempt_times[0] >= .95
    assert "rotated-fixture" in retry_file.read_text()
    t.send(b"/mcp show web")
    t.expect(b"status     ready")
    t.expect(b"working_tool")
    assert b"needs login" not in t.output and b"retry-refresh" not in t.output
finally:
    t.close(terminate=True)

for wire_mode in ("json", "sse", "legacy", "redirect"):
    mcp_file.write_text(json.dumps({"mcpServers": {"web": {
        "type": "http", "url": f"http://127.0.0.1:{port}/mcp/{wire_mode}",
        "header_env": {"X-Workspace": "GX_MCP_HTTP_TEST_WORKSPACE"}, "bearer_token_env": "GX_MCP_HTTP_TEST_BEARER",
    }}}))
    if wire_mode == "json":
        # A fresh process has only a saved login. Inventory may advertise it
        # without connecting, and both discovery and the tool call need it.
        config = json.loads(mcp_file.read_text())
        web = config["mcpServers"]["web"]
        del web["bearer_token_env"], web["header_env"]
        web["headers"] = {"X-Workspace": "http-workspace"}
        mcp_file.write_text(json.dumps(config))
        store = mcp_file.parent / "mcp-credentials"
        store.mkdir(mode=0o700, exist_ok=True)
        credential_path = store / "credentials-v3.json"
        encoded = json.dumps({"access": "expired", "refresh": "mcp-refresh-initial", "expires_at_ms": 1,
                              "method": "none", "client_id": "fixture",
                              "token_endpoint": f"http://127.0.0.1:{port}/mcp-refresh", "resource": web["url"]})
        credential_path.write_text(json.dumps({"version": 2, "servers": [
            {"name": "web", "url": web["url"], "credential": encoded}]}))
        credential_path.chmod(0o600)
        inventory = json.loads(mcp("list", "--json").stdout)["servers"]
        assert next(s for s in inventory if s["name"] == "web")["status"] == "saved_login"
    requests.clear()
    mcp_http_methods.clear()
    t = Terminal(flags=("--ask",))
    t.send(b"/mcp show web")
    if wire_mode == "redirect":
        t.expect(b"HTTP 307")
        assert mcp_http_methods == ["server/discover"]
    else:
        t.expect(b"1 tool")
        steps = [("toolbox", {"run": "mcp_web_echo", "arguments": {"text": "hello"}})]
        t.send(b"Call the web echo tool.")
        t.expect(b"Allow this MCP tool call?")
        assert "tools/call" not in mcp_http_methods
        mcp_reject_saved_access = wire_mode == "json"
        t.send(b"y")
        t.expect(b"Session continued.")
        assert "HTTP_ECHO_OK" in requests[-1]["messages"][-1]["content"]
        assert mcp_http_methods.count("tools/call") == (2 if mcp_reject_saved_access else 1)
        assert mcp_http_methods.count("tools/list") == 2
        assert mcp_http_methods.count("server/discover") == 1
        assert "DELETE" not in mcp_http_methods
    assert b"fixture-private" not in t.output and "fixture-private" not in json.dumps(requests)
    assert b"renewed-private" not in t.output and "renewed-private" not in json.dumps(requests)
    t.close(terminate=True)
    mcp_reject_saved_access = False
    if wire_mode == "json":
        grant = json.loads(json.loads(credential_path.read_text())["servers"][0]["credential"])
        assert grant["access"] == "renewed-private" and grant["refresh"] == "mcp-refresh-final" and grant["expires_at_ms"] > time.time() * 1000
        assert b"mcp-refresh-" not in t.output
        assert "Signed out of web here" in mcp("logout", "web").stdout
        inventory = json.loads(mcp("list", "--json").stdout)["servers"]
        assert next(s for s in inventory if s["name"] == "web")["status"] == "not_started"
    if wire_mode=="legacy":
        assert mcp_http_methods.count("DELETE")==1, mcp_http_methods
for wire_mode in ("direct-form", "direct-url"):
    mcp_file.write_text(json.dumps({"mcpServers": {"web": {
        "type": "http", "url": f"http://127.0.0.1:{port}/mcp/{wire_mode}",
        "header_env": {"X-Workspace": "GX_MCP_HTTP_TEST_WORKSPACE"}, "bearer_token_env": "GX_MCP_HTTP_TEST_BEARER",
    }}}))
    mcp_http_methods.clear()
    mcp_direct_reply.clear()
    requests.clear()
    steps = [("toolbox", {"run": "mcp_web_echo", "arguments": {"text": "hello"}})]
    t = Terminal(flags=("ask", "--yolo", "--no-save", "--no-color", "Call the HTTP tool."), first_output=b"gx ask --help", second_http=True)
    if wire_mode == "direct-form":
        t.expect(b"requests key")
        t.send(b"fixture-answer")
        t.expect(b"Current values:")
        t.send(b"1")
    else:
        t.expect(b"Complete URL: https://example.test/authorize")
        t.send(b"2")
    t.expect(b"Session continued.")
    t.close(finished=True)
    assert mcp_http_methods.count("tools/call") == 1 and mcp_http_methods.count(None) == 1, mcp_http_methods
    assert "HTTP_ECHO_OK" in requests[-1]["messages"][-1]["content"]
    assert "fixture-answer" not in json.dumps(requests) and "private-http-id" not in json.dumps(requests)
# A session-specific POST refusal permits one retry of that request.
mcp_file.write_text(json.dumps({"mcpServers": {"web": {
    "type": "http", "url": f"http://127.0.0.1:{port}/mcp/direct-expire",
    "header_env": {"X-Workspace": "GX_MCP_HTTP_TEST_WORKSPACE"}, "bearer_token_env": "GX_MCP_HTTP_TEST_BEARER",
}}}))
mcp_http_methods.clear()
requests.clear()
steps = [("toolbox", {"run": "mcp_web_echo", "arguments": {"text": "hello"}})] * 2
t = Terminal(flags=("ask", "--yolo", "--no-save", "--no-color", "Call the session fixture twice."),
             first_output=b"gx ask --help", second_http=True)
t.expect(b"Session continued.")
t.close(finished=True)
assert mcp_http_methods.count("server/discover") == 1 and mcp_http_methods.count("initialize") == 2, mcp_http_methods
assert mcp_http_methods.count("notifications/initialized") == 2 and mcp_http_methods.count("DELETE") == 1
assert [call[0] for call in mcp_renewed_calls] == ["legacy-1", "legacy-2", "legacy-2"], mcp_renewed_calls
assert mcp_renewed_calls[0][1:] == mcp_renewed_calls[1][1:] and mcp_renewed_calls[1][1] != mcp_renewed_calls[2][1]
second = mcp_http_methods.index("tools/call", mcp_http_methods.index("tools/call") + 1)
assert "tools/list" in mcp_http_methods[second + 1:mcp_http_methods.index("tools/call", second + 1)], mcp_http_methods
assert len(requests) == 3 and all("HTTP_ECHO_OK" in r["messages"][-1]["content"] for r in requests[1:])
# Each supported legacy version resumes a broken tool response by GET.
for version in ("2025-03-26", "2025-06-18", "2025-11-25"):
    mcp_file.write_text(json.dumps({"mcpServers": {"web": {
        "type": "http", "url": f"http://127.0.0.1:{port}/mcp/direct-resume-{version}",
        "header_env": {"X-Workspace": "GX_MCP_HTTP_TEST_WORKSPACE"}, "bearer_token_env": "GX_MCP_HTTP_TEST_BEARER",
    }}}))
    mcp_http_methods.clear()
    requests.clear()
    steps = [("toolbox", {"run": "mcp_web_echo", "arguments": {"text": "hello"}})]
    t = Terminal(flags=("ask", "--yolo", "--no-save", "--no-color", "Recover the tool response."), first_output=b"gx ask --help",
                 second_http=True)
    t.expect(b"Session continued.")
    t.close(finished=True)
    assert mcp_http_methods.count("tools/call") == 1 and mcp_http_methods.count("resume") == 1, mcp_http_methods
    assert "HTTP_RESUMED_OK" in requests[-1]["messages"][-1]["content"]
# Resume the independent HTTP listener between URL completions.
mcp_file.write_text(json.dumps({"mcpServers": {"web": {
    "type": "http", "url": f"http://127.0.0.1:{port}/mcp/direct-required",
    "header_env": {"X-Workspace": "GX_MCP_HTTP_TEST_WORKSPACE"}, "bearer_token_env": "GX_MCP_HTTP_TEST_BEARER",
    "operation_timeout_ms": 500,
}}}))
mcp_http_methods.clear()
requests.clear()
steps = [("toolbox", {"run": "mcp_web_echo", "arguments": {"text": "hello"}})]
open_log.write_text("prepare opener\n")
t = Terminal(flags=("ask", "--yolo", "--no-save", "--no-color", "Call the HTTP tool."), first_output=b"gx ask --help",
             second_http=True, extra_env=open_env)
for eid in ("private-first", "private-second"):
    t.expect(("Complete URL: https://example.test/" + eid).encode())
    t.send(b"1")
t.expect(b"I completed it / Retry")
mcp_first_completion.set()
assert mcp_listener_resumed.wait(5)
assert mcp_http_methods.count("tools/call") == 1
mcp_final_completion.set()
t.expect(b"Session continued.")
t.close(finished=True)
assert mcp_http_methods.count("GET") == 2 and mcp_http_methods.count("tools/call") == 2
assert mcp_http_methods.count("initialize") == 1 and mcp_http_methods.count("DELETE") == 1
assert "HTTP_ECHO_OK" in requests[-1]["messages"][-1]["content"]
assert "private-first" not in json.dumps(requests) and "private-second" not in json.dumps(requests)
mcp_file.unlink()
del os.environ["GX_MCP_HTTP_TEST_BEARER"], os.environ["GX_MCP_HTTP_TEST_WORKSPACE"]

# Placement is fixed at launch. The workspace overrides global settings,
# and the command line wins for an individual tool.
protocol = "chat"
profile_settings.write_text('{"unknown":{"keep":9007199254740993}}')
assert configure("set", "tool_placement.read_file", "direct", "--global")["changed"]
assert configure("set", "tool_placement.shell", "toolbox", "--global")["changed"]
denied = subprocess.run([binary, "config", "set", "tool_placement.read_file", "toolbox", "--workspace", "--json"], cwd=repo, env=env, capture_output=True)
assert denied.returncode == 2 and json.loads(denied.stdout)["code"] == "WorkspaceConfigWrite", denied
saved = json.loads(profile_settings.read_text())
saved["workspaces"] = {str(repo): {"tool_placement": {"read_file": "toolbox"}}}
profile_settings.write_text(json.dumps(saved))
assert configure("get", "tool_placement.read_file")["entries"][0]["origin"] == "workspace"
assert configure("get", "tool_placement.shell")["entries"][0]["value"] == "toolbox"
assert json.loads(profile_settings.read_text())["unknown"]["keep"] == 9007199254740993
requests.clear()
(repo / "placed.txt").write_text("PLACED_READ_BODY")
steps = [("toolbox", {"search": "read_file"}),
         ("toolbox", {"open": "read_file", "kind": "tool"}),
         ("toolbox", {"run": "read_file", "arguments": json.dumps({"path": "placed.txt"})})]
t = Terminal(flags=("--tool-placement", "shell=direct"))
exchange(t, "Find the read tool, inspect its arguments and read placed.txt.")
functions = {tool["function"]["name"] for tool in requests[0]["tools"]}
assert "shell" in functions and not {"read_file", "install_skill"} & functions
assert all(r["tools"] == requests[0]["tools"] for r in requests)
results = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
found = json.loads(results[0])["tools"][0]
assert found["name"] == "read_file" and "path" in found["arguments"]["required"]
assert '"name":"read_file"' in results[1] and "PLACED_READ_BODY" in results[2], results
assert b"Read placed.txt" in plain_file_links(t.output)
t.close(terminate=True)
assert configure("unset", "tool_placement.read_file")["changed"]
assert configure("get", "tool_placement.read_file")["entries"][0]["value"] == "direct"
assert not configure("unset", "tool_placement.read_file")["changed"]
profile_settings.write_text("{}")

# A carried write faces the same approval as a direct write. Denial leaves
# the filesystem untouched and resolves the provider's original call ID.
requests.clear()
steps = [("toolbox", {"run": "write_file", "arguments": {"path": "denied.txt", "content": "blocked"}})]
t = Terminal(flags=("--ask",))
t.send(b"Try the write.")
t.expect(b"denied.txt")
t.expect(b"Apply this change?")
t.send(b"n")
t.expect(b"Session continued.")
messages = requests[-1]["messages"]
call = next(m["tool_calls"][0] for m in messages if m.get("tool_calls"))
assert call["function"]["name"] == "toolbox" and messages[-1]["tool_call_id"] == call["id"]
assert not (repo / "denied.txt").exists()
t.close(terminate=True)

# A declined read remains a failed tool reply after restarting gx.
requests.clear()
(repo / "private.txt").write_text("DECLINED_READ_SENTINEL")
steps = [("read_file", {"path": "private.txt"})]
t = Terminal(flags=("--ask",))
t.send(b"Read private.txt.")
t.expect(b"Allow? [y/N]")
t.send(b"n")
t.expect(b"Session continued.")
reply = requests[-1]["messages"][-1]
denial = json.loads(reply["content"])["error"]
assert denial["type"] == "tool_permission_denied" and denial["reason"] == "user_denied"
assert denial["denied"] is True and denial["tool_name"] == "read_file"
assert "private.txt" not in reply["content"] and "DECLINED_READ_SENTINEL" not in json.dumps(requests)
t.close()
steps = []
requests.clear()
t = Terminal(resume=True)
t.send(b"Recall the declined read.")
t.expect(b"Session continued.")
assert reply in requests[-1]["messages"]
assert "DECLINED_READ_SENTINEL" not in json.dumps(requests)
t.close()

# A successful installation advertises names. Opening a skill is a separate call.
protocol = "chat"
pack = tmp / "local skill pack"
selected = pack / "collection" / "installed-folder"
(selected / "assets").mkdir(parents=True)
body_marker = "INSTALLED_BODY_SENTINEL"
asset_marker = "INSTALLED_ASSET_SENTINEL"
(selected / "SKILL.md").write_text("---\nname: gx-installed-workflow\ndescription: installation fixture\n---\n" + body_marker)
(selected / "assets" / "notes.txt").write_text(asset_marker)
second = pack / "fallback-workflow"
second.mkdir()
(second / "SKILL.md").write_text("# Instructions without frontmatter")

# A grant covers one selected skill while the session is open. Resuming its
# transcript in a new gx process requires approval for both selections.
skill_approval_home = tmp / "skill-approval-profile"
skill_approval_env = {"GX_HOME": str(skill_approval_home), "GX_MODE": "ask"}
for resumed in (False, True):
    requests.clear()
    install_first = ("install_skill", {"source": str(pack), "skill": "gx-installed-workflow"})
    install_second = ("install_skill", {"source": str(pack), "skill": "fallback-workflow"})
    steps = [install_first, install_second] if resumed else [install_first, install_first, install_second]
    t = Terminal(resume=resumed, extra_env=skill_approval_env)
    t.send(b"Check the selected skills in the local package.")
    t.expect(b"Allow? [y/N]")
    t.send(b"n" if resumed else b"session")
    t.expect(b"#fallback-workflow")
    t.expect(b"Allow? [y/N]")
    t.send(b"n")
    t.expect(b"Session continued.")
    tool_results = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"][-len(steps):]
    assert len(tool_results) == len(steps)
    assert ["user_denied" in result for result in tool_results] == (
        [True, True] if resumed else [False, False, True]), tool_results
    t.close()
assert (skill_approval_home / "skills/installed-folder/SKILL.md").is_file()
assert not (skill_approval_home / "skills/fallback-workflow").exists()

# Saving a rule prepares the installation without running it.
t = Terminal(resume=True, extra_env=skill_approval_env)
for decision, install in (("allow", install_first), ("deny", install_second)):
    t.send(f"/permissions remember {decision} install_skill {json.dumps(install[1])}".encode())
    t.expect(f"Remember {decision} for this saved session".encode())
    t.expect(b"#" + install[1]["skill"].encode())
    t.send(b"y")
    t.expect(b"Saved-session permission rule updated.")
t.close()
requests.clear()
steps = [install_first, install_second]
t = Terminal(resume=True, extra_env=skill_approval_env)
t.send(b"Apply the saved skill decisions.")
t.expect(b"Session continued.")
saved_results = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"][-2:]
assert "Installed 1 skill" in saved_results[0], saved_results
assert "denied" in saved_results[1].lower(), saved_results
assert not (skill_approval_home / "skills/fallback-workflow").exists()
# Rule changes have a confirmation picker. Cancel keeps the deny, while
# confirming revocation removes just the allow after the next restart.
for rule_id, keys, expected in [(2, b"\x1b[B\r", b"Permission change cancelled."),
                                (1, b"\r", b"Saved-session permission rule updated.")]:
    t.send(f"/permissions revoke {rule_id}".encode())
    t.expect(b"Revoke saved-session permission rule")
    t.expect("❯ [1] Confirm".encode())
    t.expect(b"[2] Cancel")
    os.write(t.fd, keys)
    t.expect(expected)
t.close()
requests.clear()
steps = [install_first, install_second]
t = Terminal(resume=True, extra_env=skill_approval_env)
t.send(b"Check which skill rule remains.")
t.expect(b"Allow? [y/N]")
t.send(b"n")
t.expect(b"Session continued.")
revoked_results = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"][-2:]
assert "user_denied" in revoked_results[0] and "policy_denied" in revoked_results[1], revoked_results
t.close()

requests.clear()
steps = [("install_skill", {"source": str(pack), "skill": "gx-installed-workflow"}),
         ("toolbox", {"open": "gx-installed-workflow", "resource": "assets/notes.txt"})]
t = Terminal()
exchange(t, "Install the local fixture and open its reference.")
installed = repo.parent / "state" / "skills"
assert (installed / "installed-folder" / "SKILL.md").read_text().endswith(body_marker)
assert not (installed / "fallback-workflow").exists()
outputs = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
assert "Installed 1 skill(s) into gx.\n- gx-installed-workflow" in outputs[0]
assert body_marker not in outputs[0] and asset_marker not in outputs[0] and asset_marker in outputs[1]
t.send(f"/skills add {pack} --skill=fallback-workflow".encode())
t.expect(b"Installed 1 skill(s) into gx.")
t.expect(b"gx> ")
requests.clear()
steps = []
exchange(t, "Use $fallback-workflow.")
assert "# Instructions without frontmatter" in requests[0]["messages"][-1]["content"]
(selected / "assets" / "notes.txt").unlink()
(selected / "updated.txt").write_text("replacement")
t.send(f"/skills install {pack} --skill installed-folder".encode())
t.expect(b"Installed 1 skill(s) into gx.")
t.expect(b"gx> ")
assert (installed / "installed-folder" / "updated.txt").read_text() == "replacement"
assert not (installed / "installed-folder" / "assets" / "notes.txt").exists()
t.close(terminate=True)

t = Terminal()
t.send(b"/skills path")
t.expect(str(installed).encode())
t.expect(b"gx> ")
t.send(b"/skills create temp-template")
t.expect(b"Created ")
t.expect(b"gx> ")
template = installed / "temp-template" / "SKILL.md"
assert template.read_text() == "---\nname: temp-template\ndescription: Describe when this skill should activate\n---\n\n# temp-template\n\nInstructions for this skill...\n"
t.send(b"/skills show temp-template")
t.expect(b"Skills [")
os.write(t.fd,b"\x03")
t.expect(b"gx> ")
t.send(b"/skills remove gx-bounds")
t.expect(b"remove it there")
t.expect(b"gx> ")
assert skill_file.is_file()
t.send(b"/skills remove temp-template")
t.expect(b'Removed skill "temp-template".')
t.expect(b"gx> ")
assert not template.parent.exists()
t.close(terminate=True)

# Real shallow Git clones via a fixture-only URL rewrite, including a root
# skill named from the repository and a nested skill selected by metadata name.
origin = tmp / "remote-origin"
origin.mkdir()
(origin / "SKILL.md").write_text("# Remote root fixture\n")
nested = origin / "pack" / "fixture-remote-dir"
nested.mkdir(parents=True)
(nested / "SKILL.md").write_text("---\nname: fixture-remote-name\n---\nREMOTE_SKILL_BODY")
git_env = dict(os.environ, GIT_CONFIG_GLOBAL=str(tmp / "installer.gitconfig"),
               GIT_CONFIG_NOSYSTEM="1")
def fixture_git(*args):
    subprocess.run(["git", *args], cwd=origin, env=git_env, capture_output=True, check=True)
fixture_git("init", "-q")
fixture_git("add", ".")
fixture_git("-c", "user.name=fixture", "-c", "user.email=fixture@localhost", "commit", "-qm", "skill fixture")
fixture_git("config", "--global", "url." + origin.as_uri() + ".insteadOf", "https://github.com/demo/remote-fixture.git")
os.environ.update({key: git_env[key] for key in ("GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM")})
requests.clear()
steps = [("install_skill", {"source": "https://skills.sh/demo/remote-fixture/fixture-remote-name"}),
         ("skill", {"name": "fixture-remote-name"})]
t = Terminal()
exchange(t, "Install the remote skill and read its instructions.")
outputs = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
assert "Installed 1 skill(s) into gx." in outputs[0] and "REMOTE_SKILL_BODY" not in outputs[0]
assert "REMOTE_SKILL_BODY" in outputs[1]
assert not (installed / "remote-fixture").exists()
t.send(b"/skills install demo/remote-fixture@remote-fixture")
t.expect(b"Installed 1 skill(s) into gx.")
t.expect(b"gx> ")
assert (installed / "remote-fixture" / "SKILL.md").read_bytes() == (origin / "SKILL.md").read_bytes()
requests.clear()
steps = [("shell", {"command": "bunx skills add demo/remote-fixture@fixture-remote-name --skill=fixture-remote-name -y -g"})]
exchange(t, "Use the package-command form for the fixture.")
assert "Installed 1 skill(s) into gx." in requests[-1]["messages"][-1]["content"]
t.close(terminate=True)

# A picker selection carries the exact location into an editable draft.
for folder, marker in [("first-copy", "FIRST_PICKER_BODY"), ("second-copy", "SECOND_PICKER_BODY")]:
    directory = repo / ".gx" / "skills" / folder
    directory.mkdir()
    (directory / "SKILL.md").write_text(f"---\nname: picker-twin\ndescription: {folder}\n---\n{marker}")
requests.clear()
steps = []
t = Terminal(extra_env={"NO_COLOR":"1"})
t.send(b"/skills")
t.expect(b"Skills [")
t.expect(b"skills   < All >")
os.write(t.fd, b"\t")
t.expect("Skills · gx [".encode())
t.expect(b"skills   < gx >")
os.write(t.fd, b"\x1b[Z")
t.expect(b"Skills [")
t.expect(b"skills   < All >")
t.send(b"second-copy")
t.expect(b"gx> picker-twin ")
assert not requests
exchange(t, "check the selected copy")
picked = requests[0]["messages"][-1]["content"]
assert picked.startswith("$picker-twin check the selected copy") and "SECOND_PICKER_BODY" in picked
assert "FIRST_PICKER_BODY" not in picked and "is ambiguous" not in picked

t.send(b"/skills show picker-twin")
t.expect(b"Skills [")
t.send(b"second-copy")
t.expect(b"gx> picker-twin ")
(repo / ".gx" / "skills" / "second-copy" / "SKILL.md").unlink()
exchange(t, "check after removal")
missing = requests[-1]["messages"][-1]["content"]
assert "was not found at advertised location" in missing and "Refresh available skills" in missing and "FIRST_PICKER_BODY" not in missing
t.close(terminate=True)

# Bind two copies with the same name directly from an inline completion.
(repo / ".gx" / "skills" / "second-copy" / "SKILL.md").write_text(
    "---\nname: picker-twin\ndescription: second-copy\n---\nSECOND_PICKER_BODY")
requests.clear()
t = Terminal(extra_env={"NO_COLOR":"1"})
os.write(t.fd, b"Use $picker-tw")
t.expect(b"skills   < All >")
t.expect("picker-twin      gx · Workspace".encode())
os.write(t.fd, b"\t")
t.expect(b"skills   < gx >")
t.expect("picker-twin      gx · Workspace".encode())
os.write(t.fd, b"\x1b[Z")
t.expect(b"skills   < All >")
t.expect("picker-twin      gx · Workspace".encode())
os.write(t.fd, b"\x1b[B\r")
t.expect(b"Use picker-twin ")
os.write(t.fd, b" and $PICKER-tw")
t.expect(b"and $PICKER-twin")
os.write(t.fd, b"\x1b[C")
t.expect(b"and picker-twin ")
# Cut the entire draft, then restore both independently bound skill locations.
os.write(t.fd, b"\x15\x19")
t.expect(b"gx> Use picker-twin and picker-twin ")
assert not requests
exchange(t, "together.")
picked = requests[0]["messages"][-1]["content"]
assert picked.startswith("Use $picker-twin and $picker-twin together.")
assert "SECOND_PICKER_BODY" in picked and "FIRST_PICKER_BODY" in picked and "is ambiguous" not in picked
t.close(terminate=True)

# A bracketed paste can complete a mention before the end of the draft.
requests.clear()
t = Terminal(extra_env={"NO_COLOR":"1"})
os.write(t.fd, b"\x1b[200~See @dir/$picker-tw and $picker-tw, please.\x1b[201~")
t.expect(b"skills   < All >")
t.expect("picker-twin      gx · Workspace".encode())
os.write(t.fd, b"\x1b[B\r")
t.expect(b"picker-twin, please.")
os.write(t.fd, b"\r")
t.expect(b"Session continued.")
picked = requests[0]["messages"][-1]["content"]
assert picked.startswith("See @dir/$picker-tw and $picker-twin, please."), picked
assert "SECOND_PICKER_BODY" in picked and "FIRST_PICKER_BODY" not in picked
t.close(terminate=True)

# Interrupt an in-flight clone from the slash command and keep the composer usable.
bin_dir = tmp / "held-git"
bin_dir.mkdir()
held_git = bin_dir / "git"
started = tmp / "clone-started"
held_git.write_text("#!/bin/sh\necho started > \"$GX_FIXTURE_CLONE_STARTED\"\nsleep 60\n")
held_git.chmod(0o755)
os.environ.update(PATH=str(bin_dir) + os.pathsep + os.environ["PATH"], GX_FIXTURE_CLONE_STARTED=str(started))
t = Terminal()
t.send(b"/skills add demo/held")
deadline = time.monotonic() + 5
while not started.exists() and time.monotonic() < deadline:
    time.sleep(0.02)
assert started.exists()
os.write(t.fd, b"\x03")
t.expect(b"Interrupted.")
t.expect(b"gx> ")
assert not (installed / "held").exists()
t.close(terminate=True)

# A provider tab filters the model IDs before applying the typed query.
saved_model_tabs_catalog = chat_catalog[:]
chat_catalog[:] = [{"id": model_id} for model_id in ("openai/gpt-one", "xai/grok-one", "local-model")]
chat_catalog[0].update(context_window=1048576, max_output_tokens=65536)
t = Terminal(extra_env={"GX_HOME": str(tmp / "provider-tabs")})
t.send(b"/model")
t.expect(b"Model [1/3]> ")
for down_key, up_key in ((b"\x0a", b"\x0b"), (b"\x1b[106;5u", b"\x1b[107;5u"),
                         (b"\x1b[27;5;106~", b"\x1b[27;5;107~")):
    os.write(t.fd, down_key)
    t.expect(b"Model [2/3]> ")
    os.write(t.fd, up_key)
    t.expect(b"Model [1/3]> ")
t.expect(b"1M context   64K output")
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 12, 22, 0, 0))
t.expect(b"Model [1/3]> ")
t.expect(b"local-model")
narrow_frame = t.output.rsplit(b"Model [1/3]> ", 1)[1]
assert b"context" not in narrow_frame and b"output" not in narrow_frame, narrow_frame
fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 100, 0, 0))
t.expect(b"1M context   64K output")
os.write(t.fd, b"gpt\t")
t.expect("Model · OpenAI [1/1]> ".encode())
os.write(t.fd, b"\t")
t.expect("Model · xAI [0/0]> ".encode())
os.write(t.fd, b"\x1b[Z")
t.expect("Model · OpenAI [1/1]> ".encode())
os.write(t.fd, b"\r")
t.expect(b"Model: openai/gpt-one")
t.expect(b"gx> ")
exchange(t, "Check the model tab selection.")
assert requests[-1]["model"] == "openai/gpt-one"
next_request = len(requests)
os.write(t.fd, b"first line\x0asecond line\x1b[106;5uthird line\r")
t.wait_for(lambda: len(requests) > next_request, "provider received the multiline prompt")
prompt = requests[next_request]["messages"][-1]["content"]
assert prompt.startswith("first line\nsecond line\nthird line"), repr(prompt)
t.expect(b"Session continued.")
t.close(terminate=True)
chat_catalog[:] = saved_model_tabs_catalog

# The Gateway picker groups covered models and keeps hidden Fast variants out of search.
group_env = {"GX_HOME":str(tmp / "group-models"), "GX_PROVIDER":"gateway",
             "AI_GATEWAY_API_KEY":"grouped-fixture", "VERCEL_OIDC_TOKEN":"",
             "GX_GATEWAY_BASE_URL":f"http://127.0.0.1:{server.server_port if server else 80}"}
t = Terminal(extra_env=group_env, model="openai/a-normal", second_http=True)
t.send(b"/model")
t.expect(b"Model [2/2]> ")
t.expect(b"Token Pass")
t.expect(b"openai/z-covered")
t.expect(b"All Models")
t.expect(b"openai/a-normal")
os.write(t.fd,b"z-covered")
t.expect(b"Model [1/1]> z-covered")
t.expect(b"Token Pass")
os.write(t.fd,b"\r")
t.expect(b"Model: openai/z-covered")
t.close(terminate=True)

public_env = dict(group_env, GX_HOME=str(tmp / "public-models"), AI_GATEWAY_API_KEY="public-picker-fixture")
t = Terminal(extra_env=public_env, model="private/initial", second_http=True)
t.send(b"/model")
t.expect(b"Model [1/1]> ")
t.expect(b"public/only")
t.expect(b"Your Gateway credential was rejected; using the public model catalog.")
assert b"Token Pass" not in t.output
os.write(t.fd,b"\r")
t.expect(b"Model: public/only")
t.close(terminate=True)

anonymous_env = dict(public_env, GX_HOME=str(tmp / "anonymous-models"), AI_GATEWAY_API_KEY="",
                     GX_DISABLE_KEYCHAIN="1")
t = Terminal(extra_env=anonymous_env, model="public/only", second_http=True)
t.send(b"/model")
t.expect(b"Model [1/1]> ")
t.expect(b"public/only")
t.expect(b"Using the public model catalog")
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
t.close(terminate=True)

# An empty response retains a loaded list. A transient failure retries while
# the picker is open, preserving the highlighted model as new rows arrive.
refresh_env = dict(group_env, GX_HOME=str(tmp / "refresh-models"), AI_GATEWAY_API_KEY="refresh-picker-fixture")
refresh_catalog_reply = (200, ["openai/picker-b", "openai/picker-c"])
t = Terminal(extra_env=refresh_env, model="openai/picker-c", second_http=True)
for expected in (2, 2):
    t.send(b"/model")
    t.expect(f"Model [2/{expected}]> ".encode())
    t.expect(b"openai/picker-c")
    os.write(t.fd,b"\x1b")
    t.expect(b"gx> ")
    refresh_catalog_reply = (200, [])
refresh_catalog_reply = (429, [])
t.send(b"/model")
t.expect(b"AI Gateway rate limited model discovery")
os.write(t.fd,b"picker-")
t.expect(b"Model [1/2]> picker-")
os.write(t.fd,b"\x1b[B")
t.expect(b"Model [2/2]> picker-")
refresh_catalog_reply = (200, ["openai/picker-a", "openai/picker-b", "openai/picker-c"])
t.expect(b"Model [3/3]> picker-")
os.write(t.fd,b"\r")
t.expect(b"Model: openai/picker-c")
t.expect(b"gx> ")
refresh_catalog_reply = (403, [])
t.send(b"/model")
t.expect(b"Model [1/1]> ")
t.expect(b"public/only")
t.expect(b"Your Gateway credential was rejected")
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
refresh_catalog_reply = (503, [])
t.send(b"/model")
t.expect(b"Model [1/1]> ")
t.expect(b"public/only")
t.expect(b"Could not reach AI Gateway")
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
t.close(terminate=True)

# A cold catalog failure keeps the picker editable. Reopening it during
# backoff shares the pending retry, including the search typed before recovery.
initial_env = dict(refresh_env, GX_HOME=str(tmp / "first-model-load"))
refresh_catalog_reply = (503, [])
t = Terminal(extra_env=initial_env, model="openai/picker-c", second_http=True)
t.send(b"/model")
t.expect(b"Model [0/0]> ")
t.expect(b"Could not reach AI Gateway; gx retries automatically.")
os.write(t.fd,b"\x1b")
t.expect(b"gx> ")
os.write(t.fd,b"\x10")
t.expect(b"Could not reach AI Gateway; gx retries automatically.")
os.write(t.fd,b"picker-c")
t.expect(b"Model [0/0]> picker-c")
refresh_catalog_reply = (200, ["openai/picker-b","openai/picker-c"])
t.expect(b"Model [1/1]> picker-c")
t.expect(b"openai/picker-c")
os.write(t.fd,b"\r")
t.expect(b"Model: openai/picker-c")
t.close(terminate=True)

# A different provider's key cannot satisfy the selected connection. Escape
# dismisses setup for this launch, and reopening the terminal offers it again.
welcome_state = tmp / "credential-welcome"
welcome_state.mkdir()
welcome_settings = {
    "provider": "local",
    "providers": {"local": {"protocol": "openai-chat-completions", "base_url": "https://unused.invalid",
                            "auth": {"type": "bearer", "env": "GX_WELCOME_KEY"}}},
}
welcome_env = dict(NO_COLOR="1", GX_HOME=str(welcome_state), GX_PROVIDER="local", GX_WELCOME_KEY="",
                   GX_TEST_SKIP_ONBOARDING="0", AI_GATEWAY_API_KEY="other-provider-key")
for google in (False, True):
    welcome_settings["experimental"] = {"google": google}
    (welcome_state / "settings.json").write_text(json.dumps(welcome_settings))
    t = Terminal(extra_env=welcome_env, first_output=b"Welcome to gx")
    t.expect(b"Sign in with Vercel")
    if google:
        t.expect(b"Sign in with Google (AI Ultra)")
        t.expect(b"Gemini API key")
    t.expect(b"Sign in with Codex")
    t.expect(b"Sign in with Grok")
    t.expect(b"Add an API key")
    t.expect(b"esc to set up later")
    if google:
        os.write(t.fd, b"\x1b[B" * 5 + b"\r")
        t.expect(b"Gateway API key (hidden)> ")
        os.write(t.fd, b"fixture-secret")
        t.expect("•".encode())
        os.write(t.fd, b"\x1b")
    else:
        assert b"Gemini API key" not in t.output
        os.write(t.fd, b"\x1b")
    t.expect(b"gx> ")
    expected = ["vercel"] + (["google"] if google else []) + ["codex", "grok", "chat", "local"]
    for command in (b"/provider", b"/login"):
        t.send(command)
        for index, name in enumerate(expected, 1):
            marker = "❯ " if name == "local" else "  "
            t.expect(f"{marker}{index}  {name}".encode())
        os.write(t.fd, b"\x1b")
        t.expect(b"gx> ")
    t.close()
    assert b"fixture-secret" not in t.output
t = Terminal(extra_env=dict(welcome_env, GX_WELCOME_KEY="fixture-local"))
t.close()
assert b"Welcome to gx" not in t.output
