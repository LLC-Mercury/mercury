"""A Server-Sent Events parser that follows the WHATWG HTML spec."""

from __future__ import annotations

import codecs
from dataclasses import dataclass
from typing import Iterable, Iterator, List, Optional


@dataclass
class SSEMessage:
    """One event. ``event`` is "message" when the server named none."""

    event: str
    data: str
    id: str = ""
    retry: Optional[int] = None


class SSEParser:
    """Turns text chunks into events.

    Chunks may split anywhere, including between "\\r" and "\\n". LF, CRLF and
    lone CR line endings, multi-line data, comments (": ping"), fields without
    a colon and a leading BOM are all handled.
    """

    def __init__(self) -> None:
        self._buf = ""
        self._skip_lf = False
        self._first = True
        self._last_id = ""
        self._reset()

    def _reset(self) -> None:
        self._event = ""
        self._data: List[str] = []
        self._has_data = False
        self._retry: Optional[int] = None

    def push(self, chunk: str) -> List[SSEMessage]:
        """Feeds one chunk; returns the events it completed."""
        out: List[SSEMessage] = []
        if self._first and chunk:
            if chunk[0] == "\ufeff":
                chunk = chunk[1:]
            self._first = False
        text = self._buf + chunk
        start = 0
        if self._skip_lf and text:
            if text[0] == "\n":
                start = 1
            self._skip_lf = False
        i = start
        n = len(text)
        while i < n:
            c = text[i]
            if c != "\n" and c != "\r":
                i += 1
                continue
            self._line(text[start:i], out)
            if c == "\r":
                if i + 1 < n:
                    if text[i + 1] == "\n":
                        i += 1
                else:
                    self._skip_lf = True  # the "\n" may come with the next chunk
            i += 1
            start = i
        self._buf = text[start:]
        return out

    def end(self) -> None:
        """Ends the stream; an event without its blank line is dropped."""
        if self._buf:
            self._line(self._buf, [])
            self._buf = ""
        self._reset()

    def _line(self, line: str, out: List[SSEMessage]) -> None:
        if line == "":
            if self._has_data:
                out.append(SSEMessage(self._event or "message", "\n".join(self._data), self._last_id, self._retry))
            self._reset()
            return
        if line[0] == ":":
            return  # a comment
        field, sep, value = line.partition(":")
        if sep and value.startswith(" "):
            value = value[1:]
        if field == "event":
            self._event = value
        elif field == "data":
            self._data.append(value)
            self._has_data = True
        elif field == "id":
            if "\0" not in value:
                self._last_id = value
        elif field == "retry":
            if value.isdigit() and value.isascii():
                self._retry = int(value)


def iter_sse(chunks: Iterable[bytes]) -> Iterator[SSEMessage]:
    """Parses a byte stream (any chunking) into events."""
    decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
    parser = SSEParser()
    for chunk in chunks:
        for m in parser.push(decoder.decode(chunk)):
            yield m
    for m in parser.push(decoder.decode(b"", final=True)):
        yield m
    parser.end()
