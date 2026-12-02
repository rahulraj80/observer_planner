"""Sandboxes for your app (the SDK sandbox facility; the shared cases are
``sdk/contract/sandbox-cases.json``).

Run code your app or its model wrote in a sandbox, not on your machine::

    from superbased_sdk import sandbox

    box = sandbox.create(profile="py-data", network="none", ttl=600)
    box.write_files([{"path": "main.py", "content": "print(6 * 7)"}])
    r = box.run(["python3", "main.py"])                  # the whole result
    for ev in box.run({"code": "print(1)"}, stream=True):  # events as they come
        print(ev.type, ev.data)
    out = box.read_file("out.txt")
    box.stop()
    one = sandbox.run_code("print(42)")                  # a one-shot box

Backend-neutral: a box is an id, a profile a name kept on the backend,
isolation one of ``process``, ``container``, ``userspace_kernel`` or
``hw_vm``, and the network ``none`` (the default) or ``internet``. The
machine's node runs it on the SandHold node it is connected to; the SandHold
key never reaches the app.

Auth: locally, a node-issued app token (``sbat1_...``, scope ``sdk:sandbox``):
ask for one with :func:`request_app_token`, have a person approve it on the
Observer dashboard (Terminals > Sandboxes > Apps), then pass ``app_token`` or
set ``SUPERBASED_APP_TOKEN``. Online (``target="online"``), the organization's
``/v1/sdk/sandbox`` with an SDK key holding ``sdk:sandbox``.

Every refusal raises :class:`SandboxError` with a closed ``code`` and one
plain sentence in ``message``.
"""

from __future__ import annotations

import base64
import json
import os
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass, field
from typing import Any, Dict, Iterator, List, Mapping, Optional, Sequence, Union

SANDBOX_API_VERSION = 1
APP_TOKEN_ENV = "SUPERBASED_APP_TOKEN"
SANDBOX_LOCAL_PREFIX = "/api/sdk/sandbox"
SANDBOX_ONLINE_PREFIX = "/v1/sdk/sandbox"
APP_TOKEN_PATH = "/api/sdk/app-token"
SANDBOX_SCOPE = "sdk:sandbox"
DEFAULT_NODE = "http://127.0.0.1:8081"


class SandboxError(Exception):
    """A refused or failed sandbox call. ``status`` is 0 for a stream's error
    event or a transport failure."""

    def __init__(self, code: str, status: int, message: str) -> None:
        super().__init__(message)
        self.code = code
        self.status = status
        self.message = message


@dataclass(frozen=True)
class BoxInfo:
    id: str
    profile: str = ""
    isolation: str = ""
    network: str = ""
    expires_at: str = ""
    run_id: str = ""
    backend: str = ""


@dataclass
class RunResult:
    exit_code: int = 0
    outcome: str = ""
    stdout: str = ""
    stderr: str = ""
    stdout_truncated: bool = False
    stderr_truncated: bool = False
    granted: Dict[str, int] = field(default_factory=dict)
    used: Dict[str, int] = field(default_factory=dict)
    exec_id: str = ""
    detail: str = ""


@dataclass(frozen=True)
class RunEvent:
    type: str  # "stdout", "stderr" or "exit"
    data: str = ""
    result: Optional[RunResult] = None


@dataclass(frozen=True)
class FileContent:
    data: bytes
    truncated: bool

    def text(self) -> str:
        return self.data.decode("utf-8", "replace")


@dataclass(frozen=True)
class AppTokenRequest:
    app_id: str
    token: str
    status: str


Command = Union[Sequence[str], Mapping[str, str]]


def _str(v: Any) -> str:
    return v if isinstance(v, str) else ""


def _int(v: Any) -> int:
    return v if isinstance(v, int) and not isinstance(v, bool) else 0


def _nums(v: Any) -> Dict[str, int]:
    if not isinstance(v, dict):
        return {}
    return {k: x for k, x in v.items() if isinstance(x, (int, float)) and not isinstance(x, bool)}


def parse_run_result(v: Any) -> RunResult:
    """A run result from its wire shape."""
    r = v if isinstance(v, dict) else {}
    return RunResult(
        exit_code=_int(r.get("exit_code")),
        outcome=_str(r.get("outcome")),
        stdout=_str(r.get("stdout")),
        stderr=_str(r.get("stderr")),
        stdout_truncated=r.get("stdout_truncated") is True,
        stderr_truncated=r.get("stderr_truncated") is True,
        granted=_nums(r.get("granted")),
        used=_nums(r.get("used")),
        exec_id=_str(r.get("exec_id")),
        detail=_str(r.get("detail")),
    )


def _box_info(v: Any) -> BoxInfo:
    b = v if isinstance(v, dict) else {}
    return BoxInfo(
        id=_str(b.get("id")),
        profile=_str(b.get("profile")),
        isolation=_str(b.get("isolation")),
        network=_str(b.get("network")),
        expires_at=_str(b.get("expires_at")),
        run_id=_str(b.get("run_id")),
        backend=_str(b.get("backend")),
    )


def _file_wire(f: Mapping[str, Any]) -> Dict[str, Any]:
    out: Dict[str, Any] = {"path": f["path"]}
    c = f.get("content")
    if isinstance(c, (bytes, bytearray)):
        out["content_b64"] = base64.b64encode(bytes(c)).decode("ascii")
    elif c is not None:
        out["content"] = c
    if f.get("mode") is not None:
        out["mode"] = f["mode"]
    return out


def _limits_wire(limits: Optional[Mapping[str, int]]) -> Optional[Dict[str, int]]:
    if not limits:
        return None
    out = {}
    for py, wire in (("wall_ms", "wall_ms"), ("output_bytes", "output_bytes")):
        if limits.get(py) is not None:
            out[wire] = limits[py]
    return out or None


def _create_wire(profile=None, min_isolation=None, network=None, ttl=None, run_id=None) -> Dict[str, Any]:
    out: Dict[str, Any] = {}
    for k, v in (("profile", profile), ("min_isolation", min_isolation), ("network", network), ("ttl_seconds", ttl), ("run_id", run_id)):
        if v is not None:
            out[k] = v
    return out


def _error(status: int, raw: bytes) -> SandboxError:
    text = raw.decode("utf-8", "replace")
    try:
        b = json.loads(text)
        if isinstance(b, dict) and isinstance(b.get("error"), str):
            return SandboxError(b["error"], status, _str(b.get("message")))
    except ValueError:
        pass
    return SandboxError(f"http_{status}", status, text.strip()[:500])


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *a, **k):  # never follow a redirect
        return None


_opener = urllib.request.build_opener(_NoRedirect)


class SandboxClient:
    """A sandbox client over one target (``local``, the default, or ``online``)."""

    def __init__(
        self,
        *,
        target: str = "local",
        node_url: Optional[str] = None,
        app_token: Optional[str] = None,
        org_url: Optional[str] = None,
        api_key: Optional[str] = None,
        timeout: float = 120.0,
    ) -> None:
        self.target = target
        self.node_url = node_url
        self.app_token = app_token
        self.org_url = org_url
        self.api_key = api_key
        self.timeout = timeout

    def _node(self) -> str:
        return (self.node_url or os.environ.get("SUPERBASED_NODE_URL", "").strip() or DEFAULT_NODE).rstrip("/")

    def _where(self):
        if self.target == "online":
            org = (self.org_url or os.environ.get("SUPERBASED_ORG_URL", "")).strip().rstrip("/")
            key = (self.api_key or os.environ.get("SUPERBASED_API_KEY", "")).strip()
            if not org or not key:
                raise SandboxError("no_target", 0, "Online sandboxes need SUPERBASED_ORG_URL and an SDK key with the sdk:sandbox scope.")
            return org, SANDBOX_ONLINE_PREFIX, key
        token = (self.app_token or os.environ.get(APP_TOKEN_ENV, "")).strip()
        return self._node(), SANDBOX_LOCAL_PREFIX, token

    def _open(self, method: str, url: str, body: Any, auth: Optional[str], timeout: Optional[float]):
        headers = {"Accept": "application/json"}
        if auth is not None:
            if not auth:
                raise SandboxError("unauthorized", 0, f"This call needs an app token: ask for one with request_app_token() and set {APP_TOKEN_ENV} once a person approved it.")
            headers["Authorization"] = f"Bearer {auth}"
        data = None
        if body is not None:
            headers["Content-Type"] = "application/json"
            data = json.dumps(body).encode()
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            return _opener.open(req, timeout=timeout)
        except urllib.error.HTTPError as e:
            raise _error(e.code, e.read() or b"") from None
        except (urllib.error.URLError, OSError) as e:
            raise SandboxError("transport", 0, f"The sandbox call did not get an answer: {e}") from None

    def _json(self, method: str, path: str, body: Any = None, *, auth: bool = True, base: Optional[str] = None, timeout: Optional[float] = -1.0) -> Dict[str, Any]:
        where, _, tok = self._where() if auth or base is None else (base, "", "")
        url = (base or where) + path
        t = self.timeout if timeout == -1.0 else timeout
        with self._open(method, url, body, tok if auth else None, t) as resp:
            raw = resp.read()
            status = resp.status
        if status < 200 or status >= 300:
            raise _error(status, raw)
        try:
            out = json.loads(raw or b"{}")
        except ValueError:
            raise SandboxError("bad_answer", status, "The sandbox answer is not JSON.") from None
        return out if isinstance(out, dict) else {}

    def _p(self, path: str) -> str:
        return self._where()[1] + path

    # -- the API ---------------------------------------------------------------

    def request_app_token(self, name: str) -> AppTokenRequest:
        """Asks the machine for an app token (shown once; a person approves it on the dashboard)."""
        b = self._json("POST", APP_TOKEN_PATH, {"name": name, "scopes": [SANDBOX_SCOPE]}, auth=False, base=self._node())
        return AppTokenRequest(app_id=_str(b.get("app_id")), token=_str(b.get("token")), status=_str(b.get("status")))

    def status(self) -> Dict[str, Any]:
        """Where this app stands: its status, quota and usage."""
        return self._json("GET", self._p("/status"))

    def create(self, *, profile: Optional[str] = None, min_isolation: Optional[str] = None, network: Optional[str] = None, ttl: Optional[int] = None, run_id: Optional[str] = None) -> "Box":
        """Creates a box."""
        b = self._json("POST", self._p("/boxes"), _create_wire(profile, min_isolation, network, ttl, run_id))
        return Box(self, _box_info(b.get("box")))

    def box(self, box_id: str) -> "Box":
        """A handle on a box created earlier."""
        return Box(self, BoxInfo(id=box_id))

    def run_code(
        self,
        code: str,
        *,
        runtime: Optional[str] = None,
        files: Optional[Sequence[Mapping[str, Any]]] = None,
        limits: Optional[Mapping[str, int]] = None,
        profile: Optional[str] = None,
        min_isolation: Optional[str] = None,
        network: Optional[str] = None,
        ttl: Optional[int] = None,
        run_id: Optional[str] = None,
    ) -> RunResult:
        """Runs one piece of code in a one-shot box (created, used and deleted by the node)."""
        body: Dict[str, Any] = {"code": code}
        if runtime is not None:
            body["runtime"] = runtime
        body.update(_create_wire(profile, min_isolation, network, ttl, run_id))
        if files:
            body["files"] = [_file_wire(f) for f in files]
        lim = _limits_wire(limits)
        if lim:
            body["limits"] = lim
        b = self._json("POST", self._p("/run"), body, timeout=None)
        return parse_run_result(b.get("result"))

    # -- box calls -------------------------------------------------------------

    def _box_path(self, box_id: str, rest: str = "") -> str:
        return self._p("/boxes/" + urllib.parse.quote(box_id, safe="") + rest)

    def _exec_body(self, cmd: Command, stream: bool, limits: Optional[Mapping[str, int]]) -> Dict[str, Any]:
        if isinstance(cmd, Mapping):
            body: Dict[str, Any] = {"code": cmd["code"]}
            if cmd.get("runtime") is not None:
                body["runtime"] = cmd["runtime"]
        else:
            body = {"argv": list(cmd)}
        if stream:
            body["stream"] = True
        lim = _limits_wire(limits)
        if lim:
            body["limits"] = lim
        return body

    def _stream(self, box_id: str, cmd: Command, limits: Optional[Mapping[str, int]]) -> "RunStream":
        where, _, tok = self._where()
        resp = self._open("POST", where + self._box_path(box_id, "/exec"), self._exec_body(cmd, True, limits), tok, None)
        return RunStream(resp)


class RunStream:
    """A streamed run: iterate its events; ``result`` is set at the exit."""

    def __init__(self, resp) -> None:
        self._resp = resp
        self.result: Optional[RunResult] = None

    def __iter__(self) -> Iterator[RunEvent]:
        out: List[str] = []
        err: List[str] = []
        try:
            for raw in self._resp:
                line = raw.strip()
                if not line:
                    continue
                ev = json.loads(line)
                t = _str(ev.get("type"))
                if t in ("stdout", "stderr"):
                    (out if t == "stdout" else err).append(_str(ev.get("data")))
                    yield RunEvent(type=t, data=_str(ev.get("data")))
                elif t == "exit":
                    r = parse_run_result(ev.get("result"))
                    r.stdout = r.stdout or "".join(out)
                    r.stderr = r.stderr or "".join(err)
                    self.result = r
                    yield RunEvent(type="exit", data="", result=r)
                    return
                elif t == "error":
                    raise SandboxError(_str(ev.get("error")) or "error", 0, _str(ev.get("message")))
            raise SandboxError("stream_ended", 0, "The run's stream ended before its exit.")
        finally:
            self._resp.close()


class Box:
    """A box: write files, run, read files, stop."""

    def __init__(self, client: SandboxClient, info: BoxInfo) -> None:
        self._c = client
        self.info = info

    @property
    def id(self) -> str:
        return self.info.id

    def write_files(self, files: Sequence[Mapping[str, Any]]) -> int:
        """Writes files (``{"path", "content": str | bytes, "mode"}``) into the box's workspace."""
        b = self._c._json("PUT", self._c._box_path(self.id, "/files"), {"files": [_file_wire(f) for f in files]})
        return _int(b.get("written"))

    def read_file(self, path: str, max: Optional[int] = None) -> FileContent:  # noqa: A002 - the contract's name
        """Reads a file out of the box (at most ``max`` bytes)."""
        q = {"path": path}
        if max is not None:
            q["max"] = str(max)
        b = self._c._json("GET", self._c._box_path(self.id, "/files?" + urllib.parse.urlencode(q)))
        return FileContent(data=base64.b64decode(_str(b.get("content_b64"))), truncated=b.get("truncated") is True)

    def run(self, cmd: Command, *, stream: bool = False, limits: Optional[Mapping[str, int]] = None) -> Union[RunResult, RunStream]:
        """Runs argv or ``{"code", "runtime"}``: the whole result, or with ``stream=True`` an iterable of events."""
        if stream:
            return self._c._stream(self.id, cmd, limits)
        b = self._c._json("POST", self._c._box_path(self.id, "/exec"), self._c._exec_body(cmd, False, limits), timeout=None)
        return parse_run_result(b.get("result"))

    def stop(self) -> bool:
        """Deletes the box."""
        b = self._c._json("DELETE", self._c._box_path(self.id))
        return b.get("deleted") is True


class _Default:
    """The default client: the machine's node, the token from SUPERBASED_APP_TOKEN."""

    def _c(self) -> SandboxClient:
        return SandboxClient()

    def create(self, **kw: Any) -> Box:
        return self._c().create(**kw)

    def run_code(self, code: str, **kw: Any) -> RunResult:
        return self._c().run_code(code, **kw)

    def status(self) -> Dict[str, Any]:
        return self._c().status()

    def box(self, box_id: str) -> Box:
        return self._c().box(box_id)

    def request_app_token(self, name: str) -> AppTokenRequest:
        return self._c().request_app_token(name)

    def with_options(self, **kw: Any) -> SandboxClient:
        return SandboxClient(**kw)


sandbox = _Default()


def request_app_token(name: str, **kw: Any) -> AppTokenRequest:
    """Asks the machine for an app token (see :meth:`SandboxClient.request_app_token`)."""
    return SandboxClient(**kw).request_app_token(name)
