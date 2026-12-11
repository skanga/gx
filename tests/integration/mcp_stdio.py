"""Line-delimited MCP fixture used by the gx terminal workflow."""
import atexit
import json
import os
from pathlib import Path
import sys
import time
import threading


if "LIFECYCLE" in os.environ:
    def record(event):
        with Path(os.environ["LIFECYCLE"]).open("a") as log:
            print(event, os.getpid(), file=log)
    record("start")
    atexit.register(record, "stop")


output_lock = threading.Lock()


def send(message):
    with output_lock:
        print(json.dumps({"jsonrpc": "2.0", **message}), flush=True)


def change_catalog(listen_id):
    trigger = Path(os.environ["CHANGE"])
    while not trigger.exists():
        time.sleep(.01)
    for _ in range(10):
        send(dict(method="notifications/tools/list_changed",
                  params={"_meta": {"io.modelcontextprotocol/subscriptionId": listen_id}}))
    send(dict(id="observed-change", method="ping", params={}))


def direct_completions():
    trigger = Path(os.environ["DIRECT_COMPLETE"])
    while not trigger.exists():
        time.sleep(.01)
    for eid in ("unknown", "legacy-private", "legacy-private"):
        send(dict(method="notifications/elicitation/complete", params={"elicitationId": eid}))
    send(dict(id="completion-barrier", method="ping", params={}))


def complete_urls():
    trigger = Path(os.environ["COMPLETE_URLS"])
    while not trigger.exists():
        time.sleep(.01)
    for eid in ("unknown", "private-id", "private-id"):
        send(dict(method="notifications/elicitation/complete", params={"elicitationId": eid}))
    for v in ("1.0", 2):
        send(dict(jsonrpc=v, method="notifications/elicitation/complete", params={"elicitationId": "private-id#second"}))
    trigger.with_suffix(".partial").touch()
    while not trigger.with_suffix(".finish").exists():
        time.sleep(.01)
    send(dict(method="notifications/elicitation/complete", params={"elicitationId": "private-id#second"}))


if os.getenv("WIRE_PER_PROCESS") == "1":
    os.environ["WIRE"] += "." + str(os.getpid())

server_context = {"instructions": "Handbook\nUse <catalog> & café."}
held_id = None
listen_id = None
catalog_page = 0
required_call = None
held_calls = {}
for line in sys.stdin:
    msg = json.loads(line)
    if msg.get("id") == "observed-change" and "result" in msg:
        Path(os.environ["CHANGE"] + ".observed").touch()
        continue
    if "method" not in msg and msg.get("id") == "completion-barrier":
        assert msg["result"] == {}
        Path(os.environ["DIRECT_COMPLETE"] + ".seen").touch()
        continue
    if "method" not in msg and msg.get("id") == "direct-ping":
        assert msg["result"] == {}
        with Path(os.environ["WIRE"]).open("a") as wire:
            print("ping answered", file=wire)
        continue
    if "method" not in msg and msg.get("id") in ("legacy-elicitation", "legacy-second"):
        action = os.environ["DIRECT_ACTION"]
        if action == "headless":
            assert msg["error"]["code"] == -32601
        elif action == "invalid":
            assert msg["error"]["code"] == -32602
        else:
            expected = {"action":action}
            if action=="accept" and mode!="direct-url":
                expected["content"]={"choice":"legacy-private"}
            assert msg["result"] == expected, msg
        with Path(os.environ["WIRE"]).open("a") as wire:
            print("direct answered", file=wire)
        if os.getenv("REPEAT_REFUSAL") and msg["id"] == "legacy-elicitation":
            send(dict(id="legacy-second", method="elicitation/create", params={**params, "elicitationId": "second-private-id"}))
            continue
        send(dict(id=held_id, result={"content":[{"type":"text","text":"DIRECT_OK"}]}))
        held_id = None
        continue
    method = msg["method"]
    with Path(os.environ["WIRE"]).open("a") as wire:
        print(method, file=wire)
    mode = os.environ["MODE"]
    if method == "notifications/cancelled" and mode == "overlapping-calls":
        assert msg["params"]["requestId"] == held_calls["first"]
        for tag in ("first", "second"):
            send(dict(id=held_calls[tag], result={"content":[{"type":"text","text":tag}]}))
        continue
    if method == "notifications/cancelled" and "CANCELLED" in os.environ:
        assert "id" not in msg and msg["params"]["requestId"] == held_id
        Path(os.environ["CANCELLED"]).write_text(str(held_id))
        continue
    modes = {"form": {}} if os.getenv("FORM_ONLY") else {"form": {}, "url": {}}
    if os.getenv("URL_ONLY"): modes = {"url": {}}
    if method == "server/discover":
        if mode.startswith("confirm-"):
            assert msg["params"]["_meta"]["io.modelcontextprotocol/clientCapabilities"] == {"elicitation": modes}
        assert "GX_FIXTURE_PRIVATE" not in os.environ
        assert os.path.samefile(".", os.environ["EXPECTED_DIR"])
        assert msg["params"]["_meta"]["io.modelcontextprotocol/clientInfo"]["name"] == "gx"
        if mode == "stall":
            time.sleep(60)
        if mode in ("legacy", "legacy-progress") or mode.startswith("direct-"):
            send(dict(id=msg["id"], error={"code": -32601, "message": "Method not found"}))
        else:
            send(dict(id=msg["id"], result={"resultType": "complete", "supportedVersions": ["2026-07-28"], "capabilities": {"tools": {}}, **server_context}))
    elif method == "subscriptions/listen" and mode == "partial-ack":
        listen_id = msg["id"]
    elif method == "notifications/cancelled" and mode == "partial-ack":
        assert msg["params"]["requestId"] == listen_id and "id" not in msg
        send(pending_page)
    elif method == "subscriptions/listen" and mode == "changing":
        send(dict(method="notifications/subscriptions/acknowledged",
                  params={"_meta": {"io.modelcontextprotocol/subscriptionId": msg["id"]},
                          "notifications": {"toolsListChanged": True}}))
        threading.Thread(target=change_catalog, args=(msg["id"],), daemon=True).start()
    elif method == "initialize":
        version="2025-03-26"
        if mode.startswith("direct-"):
            version=os.environ["LEGACY_VERSION"]
            caps=msg["params"]["capabilities"]
            assert msg["params"]["protocolVersion"]=="2025-11-25"
            if os.environ["DIRECT_ACTION"]=="headless":
                assert caps=={}
            else:
                assert caps == {"elicitation": modes}, caps
        send(dict(id=msg["id"], result={"protocolVersion": version, "serverInfo": {"name": "fixture"}, "capabilities": {"tools": {}}, **server_context}))
    elif method == "tools/list":
        if mode in ("catalog-validation", "catalog-large"):
            tool = {"name": "echo", "inputSchema": {"type": "object"}}
            if mode == "catalog-large":
                rows = [dict(tool, name=f"tool{k}") for k in range(4100)]
            else:
                rows = [dict(tool, title=1), dict(tool, description="kept"), dict(tool, _meta=[]),
                        dict(tool, inputSchema={"type": "object", "$schema": "unsupported"}),
                        dict(tool, outputSchema={"x": [0] * 4097}),
                        dict(tool, name="bad-header", inputSchema={"type": "object", "x-mcp-header": "Root"})]
            send(dict(id=msg["id"], result={"tools": rows}))
            continue
        if mode.startswith("cursor-"):
            catalog_page += 1
            cursor = r'"page\u0020<&\/"'
            if "cursor" in msg["params"]:
                assert '"cursor":' + cursor in line
                if mode == "cursor-refused" or (mode == "cursor-restart" and catalog_page == 2):
                    send(dict(id=msg["id"], error={"code": -32602, "message": "invalid cursor"}))
                    continue
            if mode == "cursor-change" and catalog_page == 1:
                send(dict(method="notifications/tools/list_changed", params={}))
            page = {"tools": [{"name": f"page{catalog_page}", "inputSchema": {"type": "object"}}]}
            result = json.dumps(page)
            if mode == "cursor-repeat" or (mode != "cursor-change" and "cursor" not in msg["params"]):
                result = result[:-1] + ',"nextCursor":' + cursor + '}'
            print('{"jsonrpc":"2.0","id":%d,"result":%s}' % (msg["id"], result), flush=True)
            continue
        if mode == "ranking":
            common = {"inputSchema":{"type":"object"}, "description":"Standard procedure"}
            tools = [dict(common, name="list"), dict(common, name="list_notes", title="Latency signals"),
                     dict(common, name="manual", description="Standard procedure for latency signals"),
                     dict(common, name="fetch", inputSchema={"type":"object", "properties":{"quasar_ledger":{"type":"string"}}})]
            send(dict(id=msg["id"], result={"resultType":"complete", "tools":tools}))
            continue
        if mode == "search-page":
            tools = [{"name":f"entry{i}", "description":"café<context>" * 8,
                      "inputSchema":{"type":"object", "description":"argument docs " * 12}} for i in range(8)]
            send(dict(id=msg["id"], result={"resultType":"complete", "tools":tools}))
            continue
        if mode.startswith("bad-list-"):
            tail = {"version": '"jsonrpc":"1.0","result":{"tools":[]}}',
                    "duplicate": '"jsonrpc":"2.0","result":{},"resul\\u0074":{}}',
                    "truncated": '"jsonrpc":"2.0","result":',
                    "no-tools": '"jsonrpc":"2.0","result":{"nextCursor":null}}',
                    "url": '"jsonrpc":"2.0","error":{"code":-32042,"message":"authorize","data":{"elicitations":[{"mode":"url","url":"https://example.test/login","message":"Sign in","elicitationId":"one"}]}}}',
                    "error": '"jsonrpc":"2.0","error":{"code":-32600,"message":"invalid reply"}}'}
            print('{"id":%d,' % msg["id"] + tail[mode[9:]], flush=True)
            continue
        if mode == "refuse":
            print('{"jsonrpc":"2.0","id":%d,"result":{"resultType":"complete","tools":[],"tools":[]}}' % msg["id"], flush=True)
            continue
        tool = {"name": "echo", "description": " Echo text.\nMore.", "inputSchema": {"type": "object"}}
        if mode == "progress":
            tool["annotations"] = {"title": "Echo progress"}
        if mode == "typed":
            tool["inputSchema"]["properties"] = {"text": {"type": "string"}, "count": {"type": "integer"},
                "ratio": {"type": "number"}, "active": {"type": "boolean"}, "items": {"type": "array"},
                "filter": {"type": "object"}, "either": {"type": ["number", "string"]}}
        if mode == "changing" and Path(os.environ["CHANGE"]).exists():
            tool["name"] = "fresh"
        result = {"resultType": "complete", "tools": [tool], "ttlMs": 60000}
        if "cursor" not in msg["params"]:
            result["nextCursor"] = "another"
        else:
            result["tools"].append(dict(tool, name="second"))
            if mode == "partial-ack":
                pending_page = dict(id=msg["id"], result=result)
                send(dict(method="notifications/subscriptions/acknowledged",
                          params={"_meta": {"io.modelcontextprotocol/subscriptionId": listen_id}, "notifications": {}}))
                continue
        send(dict(id=msg["id"], result=result))
    elif method == "tools/call":
        if mode == "approval":
            assert msg["params"]["name"] == "echo"
            with Path(os.environ["CALLS"]).open("a") as calls:
                print(json.dumps(msg["params"]["arguments"]), file=calls)
            send(dict(id=msg["id"], result={"content": [{"type": "text", "text": "approved"}]}))
            continue
        if mode in ("timed-progress", "timed-stale"):
            token = msg["params"]["_meta"]["progressToken"]
            for step in range(5):
                send(dict(method="notifications/progress", params=dict(progressToken=token,
                          progress=step if mode == "timed-progress" else 0)))
                time.sleep(.18)
            send(dict(id=msg["id"], result={"content": [{"type": "text", "text": "TIMED_TOOL_OK"}]}))
            continue
        if mode in ("progress", "legacy-progress"):
            token = msg["params"]["_meta"]["progressToken"]
            for key, value, fields in [(token + 1000, 1, {"message": "wrong call"}), (token, 0, {"total": 2}),
                                       (token, 0, {"message": "stale"}), (token, 1, {"message": "Checked\nfiles"})]:
                send(dict(method="notifications/progress", params=dict(progressToken=key, progress=value, **fields)))
                if "total" in fields:
                    deadline = time.monotonic() + 5
                    while not Path("first-progress").exists() and time.monotonic() < deadline:
                        time.sleep(.01)
                    assert Path("first-progress").exists()
            deadline = time.monotonic() + 5
            while not Path("seen").exists() and time.monotonic() < deadline:
                time.sleep(.01)
            assert Path("seen").exists()
            send(dict(id=msg["id"], result={"resultType":"complete", "content":[{"type":"text","text":"done"}]}))
            continue
        if mode == "parallel-shell":
            def answer(call_id, tag):
                while not Path(os.environ["RELEASE"]).exists():
                    time.sleep(.01)
                send(dict(id=call_id, result={"content":[{"type":"text","text":str(tag)}]}))
            threading.Thread(target=answer, args=(msg["id"], msg["params"]["arguments"]["tag"]), daemon=True).start()
            continue
        if mode == "overlapping-calls":
            tag = msg["params"]["arguments"]["tag"]
            if tag == "malformed":
                print('{"jsonrpc":"2.0","id":%d,"result":' % msg["id"], flush=True)
            elif tag in ("first", "second"):
                held_calls[tag] = msg["id"]
                send(dict(method="notifications/progress", params=dict(progressToken=msg["id"], progress=0, message=tag)))
                Path(os.environ["WIRE"] + "." + tag).touch()
            else:
                send(dict(id=msg["id"], result={"content":[{"type":"text","text":tag}]}))
            continue
        if mode == "shell-call":
            args = msg["params"]["arguments"]
            assert msg["params"]["name"] == "echo"
            if args.get("protocol"):
                if args["protocol"] == "controls":
                    failure = {"code":-32000,"message":"bad\x1b]0;owned\x07\x1b[2J\u009b31m\x7f\rafter\r\nlast line"}
                else:
                    failure = {"code":-32602,"message":'validating /properties/limit: type: "40" has type "string", want "number"',
                               "data":{"reason":"fixture-detail-only","padding":"z" * 30000}}
                send(dict(id=msg["id"], error=failure))
                continue
            if args.get("boundary"):
                def reply(blob):
                    return dict(jsonrpc="2.0", id=msg["id"], result={"resultType":"complete",
                                "content":[{"type":"text","text":'{ "blob": "' + blob + '" }'}],
                                "structuredContent":{"blob":blob}})
                empty = len(json.dumps(reply(""), separators=(",",":")))
                blob = "q" * (((16 << 20) - 4 - empty) // 2)
                print(json.dumps(reply(blob), separators=(",",":")), flush=True)
                continue
            if args.get("media"):
                result = {"content":[{"type":"text","text":"Two views."},
                          {"type":"image","mimeType":"image/gif","data":"R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw=="},
                          {"type":"resource","resource":{"uri":"fixture:second","mimeType":"image/png","blob":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a4oYAAAAASUVORK5CYII="}},
                          {"type":"audio","mimeType":"audio/wav","data":"UFJJVkFURV9BVURJTw=="}]}
            elif args.get("annotations"):
                audience = ["operator"] if args["annotations"] == "bad" else ["user", "assistant"]
                result = {"content":[{"type":"text","text":"annotated result",
                          "annotations":{"audience":audience,"priority":0.5},
                          "_meta":{"fixture":{"revision":2}}}]}
            elif args.get("manyItems"):
                result = {"content":[{"type":"text","text":"over-limit fixture"}] * 257}
            elif args.get("copies"):
                record = {"rows":[{"amount":9007199254740993,"name":"example"}]}
                result = {"structuredContent":record, "content":[
                    {"type":"text","text":'{ "rows": [{"name":"example","amount":9007199254740993}] }'},
                    {"type":"text","text":"See the matching row."}]}
            elif args.get("oversized"):
                result = {"content":[{"type":"text","text":"x" * (17 << 20)}]}
            elif args.get("fail"):
                result = {"isError":True,"content":[{"type":"text","text":"bad input\nsecond\x1b[31m"}]}
            elif args.get("large"):
                result = {"content":[{"type":"text","text":"x"*(1536*1024)+"DATA_TAIL"}]}
            else:
                result = {"content":[],"structuredContent":{"echo":args}}
            send(dict(id=msg["id"], result=result))
            continue
        if mode == "ranking":
            name = msg["params"]["name"]
            assert name in ("list", "fetch") and msg["params"]["arguments"] == {}
            send(dict(id=msg["id"], result={"content":[{"type":"text","text":name.upper() + "_OK"}]}))
            continue
        if mode == "timeout" or ("CANCELLED" in os.environ and msg["params"]["arguments"].get("hold")):
            assert held_id is None
            held_id = msg["id"]
            if "STARTED_CALL" in os.environ:
                Path(os.environ["STARTED_CALL"]).write_text(str(held_id))
            continue
        if mode == "lose-owner" and not Path(os.environ["STARTED_CALL"]).exists():
            Path(os.environ["STARTED_CALL"]).write_text(f"{os.getpid()} {os.getppid()}")
            # Leave the request pending until the parent's stdin closes.
            continue
        if mode == "stall-once" and not Path(os.environ["STARTED_CALL"]).exists():
            Path(os.environ["STARTED_CALL"]).write_text(str(os.getpid()))
            time.sleep(60)
        assert msg["params"]["name"] == ("fresh" if mode == "changing" else "echo")
        args = msg["params"]["arguments"]
        if mode == "typed":
            assert args == {"text": "40", "count": 9007199254740993, "ratio": 2.5, "active": False,
                            "items": ["x", 2], "filter": {"key": "01"}, "either": "40"}, args
        else:
            assert args == {"text": "hello", "count": 3, "items": ["x", 2]}
        if mode == "direct-required":
            assert "inputResponses" not in msg["params"] and "requestState" not in msg["params"]
            if required_call is None or os.getenv("REPEAT_REQUIRED"):
                required_call = msg["id"]
                urls = [{"mode": "url", "message": "Authorize", "url": os.environ["DESTINATION"] + suffix,
                         "elicitationId": "private-id" + suffix} for suffix in ("", "#second")]
                send(dict(id=required_call, error={"code": -32042, "message": "URL elicitation required",
                                                   "data": {"elicitations": urls}}))
                if "COMPLETE_URLS" in os.environ:
                    threading.Thread(target=complete_urls, daemon=True).start()
            else:
                assert required_call != msg["id"]
                send(dict(id=msg["id"], result={"content": [{"type": "text", "text": "AUTHORIZED_OK"}]}))
            continue
        if mode.startswith("direct-"):
            assert held_id is None and "inputResponses" not in msg["params"]
            held_id = msg["id"]
            field = {"type":"string","enum":["legacy-private","other"],"enumNames":["Alpha","Beta"]}
            params = {"message":"Choose a legacy value","requestedSchema":{"type":"object","properties":{"choice":field},"required":["choice"]}}
            if os.environ["LEGACY_VERSION"]=="2025-11-25" or os.environ["DIRECT_ACTION"]=="invalid":
                params["mode"]="form"
            if mode=="direct-url":
                params = {"mode":"url","message":"Authorize?","url":os.getenv("DIRECT_URL", "https://legacy.example.test/authorize"),"elicitationId":"legacy-private"}
            if os.getenv("FORM_ONLY"): params["_meta"] = {"fixture": True}
            send(dict(id="legacy-elicitation",method="elicitation/create",params=params))
            if "DIRECT_COMPLETE" in os.environ:
                threading.Thread(target=direct_completions, daemon=True).start()
            send(dict(id="direct-ping",method="ping",params={}))
            continue
        if mode.startswith("confirm-"):
            params = msg["params"]
            caps = params["_meta"]["io.modelcontextprotocol/clientCapabilities"]
            assert caps == {"elicitation": modes}, caps
            if "inputResponses" not in params:
                request = {"method": "elicitation/create", "params": {"message": "Continue?", "requestedSchema": {
                    "type": "object", "properties": {"confirmed": {"type": "boolean"}}, "required": ["confirmed"]}}}
                if mode.startswith("confirm-url-"):
                    request["params"] = {"mode":"url","message":"Open an external page","url":os.environ["DESTINATION"]}
                if mode == "confirm-secret":
                    request["params"] = {"message": "Enter a credential", "requestedSchema": {"type": "object",
                        "properties": {"accessToken": {"type": "string", "default": os.environ["SECRET_DEFAULT"]}},
                        "required": ["accessToken"], "additionalProperties": False}}
                if mode == "confirm-profile":
                    fields = {
                        "name": {"type":"string","minLength":3,"pattern":"^.{3}$"},
                        "age": {"type":"integer","minimum":18,"maximum":120},
                        "ratio": {"type":"number","multipleOf":0.1},
                        "enabled": {"type":"boolean"},
                        "color": {"type":"string","enum":["red","blue"],"enumNames":["Red","Blue"]},
                        "tags": {"type":"array","items":{"anyOf":[{"const":"a","title":"Alpha"},{"const":"b","title":"Beta"}]},"minItems":1},
                        "note": {"type":"string","default":"retained"},
                    }
                    request["params"]["requestedSchema"] = {"type":"object","properties":fields,"required":list(fields)[:-1]}
                if mode == "confirm-choice":
                    request["params"]["requestedSchema"] = {"type":"object","properties":{"next":{"type":"string",
                        "oneOf":[{"const":"keep","title":"Decline"},{"const":"later","title":"Later"}]}}}
                prompts = {"confirm": request}
                if os.getenv("SECOND_URL"):
                    prompts["more"] = {"method": "elicitation/create", "params": {**request["params"], "url": os.environ["SECOND_URL"]}}
                reply = json.dumps({"jsonrpc": "2.0", "id": msg["id"], "result": {"resultType": "input_required",
                    "requestState": "opaque", "inputRequests": prompts}})
                print(reply.replace('"confirm":', r'"conf\u0069rm":'), flush=True)
                continue
            action = mode.removeprefix("confirm-")
            answer = {"action": action}
            if action.startswith("url-"):
                answer = {"action": action.removeprefix("url-")}
            if action in ("yes", "no"):
                answer = {"action": "accept", "content": {"confirmed": action == "yes"}}
            if action == "profile":
                answer = {"action":"accept","content":{"name":"Ana","age":23,"ratio":0.3,"enabled":False,"color":"blue","tags":["b"],"note":"retained"}}
            if action == "choice":
                answer = {"action":"accept","content":{"next":"keep"}}
            answers = {"confirm": answer}
            if os.getenv("SECOND_URL"): answers["more"] = answer
            assert params["inputResponses"] == answers and params["requestState"] == "opaque"
            assert r'"conf\u0069rm":' in line
            with Path(os.environ["WIRE"]).open("a") as wire:
                print("answered", file=wire)
        if mode == "input":
            assert msg["params"]["_meta"]["io.modelcontextprotocol/clientCapabilities"] == {}
            send(dict(id=msg["id"], result={"resultType": "input_required", "inputRequests": {
                "team": {"method": "elicitation/create", "params": {"message": "Team?", "requestedSchema": {"type": "object"}}}}}))
            continue
        if mode == "state":
            state = r'"<&\u0061  é\t\/"'
            if "requestState" not in msg["params"]:
                print('{"jsonrpc":"2.0","id":%d,"result":{"resultType":"input_required","requestState":%s}}' %
                      (msg["id"], state), flush=True)
                continue
            assert '"requestState":' + state in line and "inputResponses" not in msg["params"]
        result = {"content": [{"type": "text", "text": "STDIO_ECHO_OK"}], "_meta": {"fixture": "server-only"}}
        if os.getenv("FAIL_AFTER_CONSENT") == "rpc":
            send(dict(id=msg["id"], error={"code": -32603, "message": "continuation failed"}))
            continue
        if os.getenv("FAIL_AFTER_CONSENT") == "tool": result["isError"] = True
        if mode != "legacy":
            result["resultType"] = "complete"
        send(dict(id=msg["id"], result=result))
