"""Client for the Mercury Service API (stdlib only)."""

from __future__ import annotations

import json
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Callable, Dict, Iterator, List, Mapping, Optional

from .errors import MercuryError, error_from_response
from .sse import SSEMessage, iter_sse

__all__ = ["Mercury", "Assistant", "Flows", "EventStream", "ChatStream", "FlowStream"]

_SERVICE = "/api/v1/service"
Event = Dict[str, Any]


class Mercury:
    """Calls a published assistant (``mk-`` key) or flow (``mf-`` key).

    ``base_url`` is the server root, e.g. ``"https://mercury.example.com"``.
    ``timeout`` (seconds) applies to connecting and to every socket read; a
    stream sends a keep-alive comment every 15 seconds.
    """

    def __init__(
        self,
        base_url: str,
        api_key: str,
        *,
        timeout: float = 120.0,
        headers: Optional[Mapping[str, str]] = None,
        opener: Optional[urllib.request.OpenerDirector] = None,
    ) -> None:
        if not base_url:
            raise ValueError("base_url is required")
        if not api_key:
            raise ValueError("api_key is required")
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.timeout = timeout
        self.headers = dict(headers or {})
        self._opener = opener or urllib.request.build_opener()
        self.assistant = Assistant(self)
        self.flows = Flows(self)

    def _open(
        self,
        method: str,
        path: str,
        *,
        query: Optional[Mapping[str, str]] = None,
        body: Optional[Mapping[str, Any]] = None,
        stream: bool = False,
    ) -> Any:
        url = self.base_url + path
        if query:
            url += "?" + urllib.parse.urlencode(query)
        headers = dict(self.headers)
        headers["Authorization"] = f"Bearer {self.api_key}"
        headers["Accept"] = "text/event-stream" if stream else "application/json"
        data = None
        if body is not None:
            headers["Content-Type"] = "application/json"
            data = json.dumps(body).encode("utf-8")
        req = urllib.request.Request(url, data=data, method=method, headers=headers)
        try:
            return self._opener.open(req, timeout=self.timeout)
        except urllib.error.HTTPError as e:
            try:
                raw = e.read()
            except OSError:
                raw = b""
            finally:
                e.close()
            raise error_from_response(e.code, str(e.reason), e.headers, raw) from None
        except (urllib.error.URLError, OSError) as e:
            reason = getattr(e, "reason", e)
            raise MercuryError(0, "network_error", f"request to {url} failed: {reason}") from e

    def _json(self, method: str, path: str, **kw: Any) -> Any:
        resp = self._open(method, path, **kw)
        try:
            raw = resp.read()
        except OSError as e:
            raise MercuryError(0, "network_error", f"reading the answer failed: {e}") from e
        finally:
            resp.close()
        if not raw:
            return None
        return json.loads(raw)


def _compact(d: Mapping[str, Any]) -> Dict[str, Any]:
    return {k: v for k, v in d.items() if v is not None}


def _data(msg: SSEMessage) -> Dict[str, Any]:
    try:
        v = json.loads(msg.data)
    except ValueError:
        raise MercuryError(0, "bad_event", f"the server sent an event that is not JSON: {msg.event}") from None
    return v if isinstance(v, dict) else {}


def _str(v: Any) -> str:
    return v if isinstance(v, str) else ""


class EventStream:
    """An iterator of event dicts, each with a ``"type"`` key.

    Iterate it once, preferably in a ``with`` block. ``close()`` closes the
    connection (the server then stops the work); iteration then ends quietly.
    """

    _terminal: tuple = ()

    def __init__(self, resp: Any, mapper: Callable[[SSEMessage], Optional[Event]]) -> None:
        self._resp = resp
        self._map = mapper
        self._closed = False
        self._used = False
        self._done = False

    def __enter__(self) -> "EventStream":
        return self

    def __exit__(self, *exc: Any) -> None:
        self.close()

    @property
    def closed(self) -> bool:
        return self._closed

    def close(self) -> None:
        """Closes the connection."""
        if self._closed:
            return
        self._closed = True
        try:
            self._resp.close()
        except Exception:  # noqa: BLE001 - closing must not fail
            pass

    def _chunks(self) -> Iterator[bytes]:
        read = getattr(self._resp, "read1", None) or self._resp.read
        while True:
            b = read(65536)
            if not b:
                return
            yield b

    def __iter__(self) -> Iterator[Event]:
        if self._used:
            raise RuntimeError("a stream can be iterated only once")
        self._used = True
        try:
            for msg in iter_sse(self._chunks()):
                ev = self._map(msg)
                if ev is None:
                    continue  # an event this version does not know
                if ev["type"] in self._terminal:
                    self._done = True
                self._observe(ev)
                yield ev
            if not self._done and not self._closed:
                raise MercuryError(0, "stream_interrupted", "the stream ended before the final event")
        except MercuryError:
            if self._closed:
                return
            raise
        except (OSError, ValueError, AttributeError) as e:
            # ValueError/AttributeError: the response was closed under us.
            if self._closed:
                return
            raise MercuryError(0, "stream_interrupted", f"the stream broke: {e}") from e
        finally:
            self.close()

    def _observe(self, ev: Event) -> None:
        pass


class ChatStream(EventStream):
    """A streaming assistant turn.

    Events: ``{"type": "start", "conversation_id", "message_id"}``,
    ``{"type": "delta", "text"}``, ``{"type": "step", "step"}``,
    ``{"type": "end", "result"}`` and ``{"type": "error", "code", "message"}``
    (an ``end`` may still follow an error).
    """

    _terminal = ("end", "error")

    def __init__(self, resp: Any) -> None:
        super().__init__(resp, _chat_event)
        self.conversation_id: Optional[str] = None
        self.message_id: Optional[str] = None

    def _observe(self, ev: Event) -> None:
        if ev["type"] == "start":
            self.conversation_id = ev["conversation_id"]
            self.message_id = ev["message_id"]

    def final(self) -> Dict[str, Any]:
        """Reads the rest and returns the finished turn with the whole answer."""
        text = ""
        result: Optional[Dict[str, Any]] = None
        failure: Optional[Event] = None
        for ev in self:
            t = ev["type"]
            if t == "delta":
                text += ev["text"]
            elif t == "step" and ev["step"].get("kind") == "thought":
                text = ""  # what came before a thought was not the answer
            elif t == "end":
                result = ev["result"]
            elif t == "error":
                failure = ev
        if failure is not None:
            raise MercuryError(0, failure["code"], failure["message"])
        if result is None:
            raise MercuryError(0, "aborted", "the stream was closed")
        result = dict(result)
        result["answer"] = text
        return result


class FlowStream(EventStream):
    """A streaming flow run.

    Events: ``{"type": "start", "run_id", "conversation_id"}``,
    ``{"type": "node", "node"}``, ``{"type": "delta", "text"}``,
    ``{"type": "done", "result"}`` and ``{"type": "error", "code", "message"}``.
    """

    _terminal = ("done", "error")

    def __init__(self, resp: Any, flows: "Flows") -> None:
        super().__init__(resp, _flow_event)
        self._flows = flows
        self.run_id: Optional[str] = None
        self.conversation_id: Optional[str] = None

    def _observe(self, ev: Event) -> None:
        if ev["type"] == "start":
            self.run_id = ev["run_id"]
            self.conversation_id = ev["conversation_id"] or None

    def stop(self) -> None:
        """Asks the server to stop the run; a ``done`` with status "stopped" follows."""
        if not self.run_id:
            raise RuntimeError("the run has not started yet")
        self._flows.stop(self.run_id)

    def final(self) -> Dict[str, Any]:
        """Reads the rest and returns the run's result (see ``Flows.run`` for
        ``status`` values, including "waiting" with ``waits``)."""
        result: Optional[Dict[str, Any]] = None
        failure: Optional[Event] = None
        for ev in self:
            if ev["type"] == "done":
                result = ev["result"]
            elif ev["type"] == "error":
                failure = ev
        if failure is not None:
            raise MercuryError(0, failure["code"], failure["message"])
        if result is None:
            raise MercuryError(0, "aborted", "the stream was closed")
        return result


def _error_event(msg: SSEMessage) -> Event:
    d = _data(msg)
    return {"type": "error", "code": _str(d.get("code")) or "internal", "message": _str(d.get("message"))}


def _chat_event(msg: SSEMessage) -> Optional[Event]:
    e = msg.event
    if e == "start":
        d = _data(msg)
        return {"type": "start", "conversation_id": _str(d.get("conversation_id")), "message_id": _str(d.get("message_id"))}
    if e == "message":
        return {"type": "delta", "text": _str(_data(msg).get("delta"))}
    if e == "step":
        return {"type": "step", "step": _data(msg)}
    if e == "message_end":
        return {"type": "end", "result": _data(msg)}
    if e == "error":
        return _error_event(msg)
    return None


def _flow_event(msg: SSEMessage) -> Optional[Event]:
    e = msg.event
    if e == "start":
        d = _data(msg)
        return {"type": "start", "run_id": _str(d.get("run_id")), "conversation_id": _str(d.get("conversation_id"))}
    if e == "node":
        return {"type": "node", "node": _data(msg)}
    if e == "message":
        return {"type": "delta", "text": _str(_data(msg).get("delta"))}
    if e == "done":
        return {"type": "done", "result": _data(msg)}
    if e == "error":
        return _error_event(msg)
    return None


class Assistant:
    """A published assistant, called with its ``mk-`` key."""

    def __init__(self, client: Mercury) -> None:
        self._c = client

    def info(self) -> Dict[str, Any]:
        """Name, greeting and the variables the assistant expects."""
        return self._c._json("GET", _SERVICE + "/app")

    @staticmethod
    def _body(query: str, user: str, conversation_id: Optional[str], inputs: Optional[Mapping[str, str]], stream: bool) -> Dict[str, Any]:
        return _compact({
            "query": query,
            "user": user,
            "conversation_id": conversation_id,
            "inputs": dict(inputs) if inputs is not None else None,
            "stream": stream,
        })

    def chat(
        self,
        query: str,
        *,
        user: str,
        conversation_id: Optional[str] = None,
        inputs: Optional[Mapping[str, str]] = None,
    ) -> Dict[str, Any]:
        """Asks and waits for the whole answer."""
        return self._c._json("POST", _SERVICE + "/chat", body=self._body(query, user, conversation_id, inputs, False))

    def stream(
        self,
        query: str,
        *,
        user: str,
        conversation_id: Optional[str] = None,
        inputs: Optional[Mapping[str, str]] = None,
    ) -> ChatStream:
        """Asks and streams the answer.

        Errors found before the answer starts are raised here. There is no
        stop call for assistants: ``close()`` the stream to stop generation;
        the partial answer is kept with status "stopped".
        """
        resp = self._c._open("POST", _SERVICE + "/chat", body=self._body(query, user, conversation_id, inputs, True), stream=True)
        return ChatStream(resp)

    def conversations(self, *, user: str) -> List[Dict[str, Any]]:
        """The end user's conversations."""
        return self._c._json("GET", _SERVICE + "/conversations", query={"user": user})["data"]

    def messages(self, conversation_id: str, *, user: str) -> List[Dict[str, Any]]:
        """The messages of one of the end user's conversations."""
        path = f"{_SERVICE}/conversations/{urllib.parse.quote(conversation_id, safe='')}/messages"
        return self._c._json("GET", path, query={"user": user})["data"]

    def delete_conversation(self, conversation_id: str, *, user: str) -> None:
        """Deletes one of the end user's conversations."""
        path = f"{_SERVICE}/conversations/{urllib.parse.quote(conversation_id, safe='')}"
        self._c._json("DELETE", path, query={"user": user})


class Flows:
    """A published flow, called with its ``mf-`` key."""

    def __init__(self, client: Mercury) -> None:
        self._c = client

    @staticmethod
    def _body(inputs: Optional[Mapping[str, Any]], user: Optional[str], query: Optional[str],
              conversation_id: Optional[str], stream: bool) -> Dict[str, Any]:
        return _compact({
            "inputs": dict(inputs) if inputs is not None else None,
            "query": query,
            "conversation_id": conversation_id,
            "user": user,
            "stream": stream,
        })

    def run(
        self,
        inputs: Optional[Mapping[str, Any]] = None,
        *,
        user: Optional[str] = None,
        query: Optional[str] = None,
        conversation_id: Optional[str] = None,
    ) -> Dict[str, Any]:
        """Runs the live version and waits for the result.

        ``status`` is "succeeded", "failed", "stopped" or "waiting". A
        "waiting" run paused at a «wait for a person» step and is not
        finished: ``waits`` lists ``{"id", "node_id", "title", "link",
        "expires_at"}``, where ``link`` is the form the person answers in.
        """
        return self._c._json("POST", _SERVICE + "/flows/run", body=self._body(inputs, user, query, conversation_id, False))

    def stream(
        self,
        inputs: Optional[Mapping[str, Any]] = None,
        *,
        user: Optional[str] = None,
        query: Optional[str] = None,
        conversation_id: Optional[str] = None,
    ) -> FlowStream:
        """Runs the flow and streams its progress. Closing the stream stops the run."""
        resp = self._c._open("POST", _SERVICE + "/flows/run", body=self._body(inputs, user, query, conversation_id, True), stream=True)
        return FlowStream(resp, self)

    def stop(self, run_id: str) -> None:
        """Stops a running run (404 MercuryError if it already finished)."""
        self._c._json("POST", f"{_SERVICE}/flows/runs/{urllib.parse.quote(run_id, safe='')}/stop")
