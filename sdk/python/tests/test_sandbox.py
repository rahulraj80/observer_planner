"""The SDK sandbox facility: sdk/contract/sandbox-cases.json through the
sandbox client against a stub node (and once online)."""

import base64
import json
import os
from urllib.parse import parse_qsl, urlsplit

import pytest

import superbased_sdk as sb

CASES = os.path.join(os.path.dirname(__file__), "..", "..", "contract", "sandbox-cases.json")


def _load():
    if not os.path.exists(CASES):
        return None
    with open(CASES, encoding="utf-8") as f:
        return json.load(f)


C = _load()
pytestmark = pytest.mark.skipif(C is None, reason="sdk/contract is not present (an sdist)")


def _hdr(req, name):
    return {k.lower(): v for k, v in req["headers"].items()}.get(name.lower())


def _files(fs):
    out = []
    for f in fs or []:
        if "bytes_b64" in f:
            out.append({"path": f["path"], "content": base64.b64decode(f["bytes_b64"])})
        else:
            out.append({"path": f["path"], "content": f["content"]})
    return out


def _box(i):
    return {"id": i.id, "profile": i.profile, "isolation": i.isolation, "network": i.network, "expires_at": i.expires_at, "run_id": i.run_id, "backend": i.backend}


def _run(r):
    return {
        "exit_code": r.exit_code, "outcome": r.outcome, "stdout": r.stdout, "stderr": r.stderr,
        "stdout_truncated": r.stdout_truncated, "stderr_truncated": r.stderr_truncated,
        "granted": r.granted, "used": r.used, "exec_id": r.exec_id, "detail": r.detail,
    }


def _create_kw(a):
    m = {"profile": "profile", "minIsolation": "min_isolation", "network": "network", "ttl": "ttl", "runId": "run_id"}
    return {m[k]: v for k, v in a.items() if k in m}


def _perform(client, call):
    a, o = call.get("args", {}), call.get("options", {})
    try:
        op = call["op"]
        if op == "requestToken":
            r = client.request_app_token(a["name"])
            return {"result": {"app_id": r.app_id, "token": r.token, "status": r.status}}
        if op == "status":
            r = client.status()
            return {"result": {k: r.get(k) for k in ("app_id", "status", "backend", "quota")}}
        if op == "create":
            return {"result": _box(client.create(**_create_kw(a)).info)}
        if op == "writeFiles":
            return {"result": {"written": client.box(call["box"]).write_files(_files(a["files"]))}}
        if op == "readFile":
            r = client.box(call["box"]).read_file(a["path"], a.get("max"))
            return {"result": {"content_b64": base64.b64encode(r.data).decode(), "truncated": r.truncated}}
        if op == "run":
            cmd = a["argv"] if "argv" in a else {"code": a["code"], "runtime": a.get("runtime")}
            if not o.get("stream"):
                return {"result": _run(client.box(call["box"]).run(cmd, limits=o.get("limits")))}
            st = client.box(call["box"]).run(cmd, stream=True, limits=o.get("limits"))
            events = [{"type": ev.type, "data": ev.data} for ev in st]
            return {"events": events, "result": _run(st.result)}
        if op == "stop":
            return {"result": {"deleted": client.box(call["box"]).stop()}}
        if op == "runCode":
            kw = _create_kw(a)
            return {"result": _run(client.run_code(a["code"], runtime=a.get("runtime"), files=_files(a.get("files")) or None, limits=a.get("limits"), **kw))}
    except sb.SandboxError as e:
        return {"error": {"code": e.code, "status": e.status, "message": e.message}}
    raise AssertionError(f"unknown op {call['op']}")


def _answer(stub, c):
    r = c["response"]
    path = c["request"]["path"]
    if "ndjson" in r:
        body = ("\n".join(json.dumps(x) for x in r["ndjson"]) + "\n").encode()
        stub.route(c["request"]["method"], path, status=r["status"], body=body, headers={"Content-Type": "application/x-ndjson"})
    elif isinstance(r["body"], str):
        stub.route(c["request"]["method"], path, status=r["status"], body=r["body"].encode())
    else:
        stub.route(c["request"]["method"], path, status=r["status"], body=r["body"])


@pytest.mark.parametrize("case", (C or {}).get("cases", []), ids=lambda c: c["name"])
def test_sandbox_contract_case(stub, case):
    _answer(stub, case)
    client = sb.SandboxClient(node_url=stub.url, app_token=C["token"])
    got = _perform(client, case["call"])
    req = stub.requests[0]
    want = case["request"]
    assert req["method"] == want["method"]
    u = urlsplit(req["path"])
    assert u.path == want["path"]
    if "query" in want:
        assert dict(parse_qsl(u.query)) == want["query"]
    if "body" in want:
        assert req["body"] == want["body"]
    else:
        assert req["raw"] == b""
    if want.get("no_auth"):
        assert _hdr(req, "Authorization") is None
    else:
        assert _hdr(req, "Authorization") == "Bearer " + C["token"]
    for h in ("Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Dest", "Sec-Fetch-User"):
        assert _hdr(req, h) is None
    if "error" in case["expect"]:
        assert got.get("error") == case["expect"]["error"]
    else:
        assert got.get("result") == case["expect"]["result"]
    if "events" in case["expect"]:
        assert got["events"] == case["expect"]["events"]


def test_sandbox_online_create(stub):
    c = next(x for x in C["cases"] if x["name"] == C["online"]["case"])
    stub.route("POST", C["online"]["path"], status=c["response"]["status"], body=c["response"]["body"])
    client = sb.SandboxClient(target="online", org_url=stub.url, api_key=C["online"]["api_key"])
    got = _perform(client, c["call"])
    assert got["result"] == c["expect"]["result"]
    assert urlsplit(stub.requests[0]["path"]).path == C["online"]["path"]
    assert _hdr(stub.requests[0], "Authorization") == "Bearer " + C["online"]["api_key"]


def test_sandbox_token_from_env_and_refusal_without(stub, monkeypatch):
    monkeypatch.setenv("SUPERBASED_NODE_URL", stub.url)
    monkeypatch.delenv(sb.APP_TOKEN_ENV, raising=False)
    with pytest.raises(sb.SandboxError) as ei:
        sb.sandbox.create()
    assert ei.value.code == "unauthorized"
    assert stub.requests == []
    monkeypatch.setenv(sb.APP_TOKEN_ENV, C["token"])
    stub.route("POST", "/api/sdk/sandbox/boxes", status=201, body={"box": {"id": "sbx-env", "network": "none"}})
    assert sb.sandbox.create().id == "sbx-env"
    assert _hdr(stub.requests[0], "Authorization") == "Bearer " + C["token"]
