/** One Server-Sent Event as defined by the WHATWG HTML spec. */
export interface SSEMessage {
  /** The `event:` field; "message" when the server sent none. */
  event: string;
  /** All `data:` lines of the event, joined with "\n". */
  data: string;
  /** The last `id:` seen on the stream so far ("" when none). */
  id: string;
  /** The `retry:` field in milliseconds, when this event carried one. */
  retry?: number;
}

/**
 * SSEParser turns a stream of text chunks into events. Chunks may split
 * anywhere: in the middle of a line, a field name, or between "\r" and "\n".
 * It accepts LF, CRLF and lone CR line endings, multi-line data, comments
 * (lines starting with ":"), fields without a colon, and a leading BOM.
 */
export class SSEParser {
  private buf = "";
  private skipLF = false;
  private first = true;
  private eventType = "";
  private data: string[] = [];
  private hasData = false;
  private lastId = "";
  private retry: number | undefined;

  /** Feeds one chunk and returns the events completed by it. */
  push(chunk: string): SSEMessage[] {
    const out: SSEMessage[] = [];
    if (this.first && chunk.length > 0) {
      if (chunk.charCodeAt(0) === 0xfeff) chunk = chunk.slice(1);
      this.first = false;
    }
    const text = this.buf + chunk;
    let start = 0;
    if (this.skipLF && text.length > 0) {
      if (text[0] === "\n") start = 1;
      this.skipLF = false;
    }
    for (let i = start; i < text.length; i++) {
      const c = text[i];
      if (c !== "\n" && c !== "\r") continue;
      this.line(text.slice(start, i), out);
      if (c === "\r") {
        if (i + 1 < text.length) {
          if (text[i + 1] === "\n") i++;
        } else {
          this.skipLF = true; // "\n" may arrive with the next chunk
        }
      }
      start = i + 1;
    }
    this.buf = text.slice(start);
    return out;
  }

  /**
   * Ends the stream. Per the spec an event that was not followed by a blank
   * line is dropped; the incomplete line is processed for its id only.
   */
  end(): void {
    if (this.buf.length > 0) {
      this.line(this.buf, []);
      this.buf = "";
    }
    this.reset();
  }

  private reset(): void {
    this.eventType = "";
    this.data = [];
    this.hasData = false;
    this.retry = undefined;
  }

  private line(line: string, out: SSEMessage[]): void {
    if (line === "") {
      if (this.hasData) {
        const msg: SSEMessage = { event: this.eventType || "message", data: this.data.join("\n"), id: this.lastId };
        if (this.retry !== undefined) msg.retry = this.retry;
        out.push(msg);
      }
      this.reset();
      return;
    }
    if (line[0] === ":") return; // comment, e.g. ": ping"
    const colon = line.indexOf(":");
    let field = line;
    let value = "";
    if (colon >= 0) {
      field = line.slice(0, colon);
      value = line.slice(colon + 1);
      if (value[0] === " ") value = value.slice(1);
    }
    switch (field) {
      case "event":
        this.eventType = value;
        break;
      case "data":
        this.data.push(value);
        this.hasData = true;
        break;
      case "id":
        if (!value.includes("\0")) this.lastId = value;
        break;
      case "retry":
        if (/^\d+$/.test(value)) this.retry = Number(value);
        break;
      default:
        break; // unknown fields are ignored
    }
  }
}

/** Reads a fetch body as SSE events. */
export async function* readSSE(body: ReadableStream<Uint8Array>): AsyncGenerator<SSEMessage> {
  const reader = body.getReader();
  const decoder = new TextDecoder("utf-8");
  const parser = new SSEParser();
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      for (const m of parser.push(decoder.decode(value, { stream: true }))) yield m;
    }
    for (const m of parser.push(decoder.decode())) yield m;
    parser.end();
  } finally {
    try {
      await reader.cancel();
    } catch {
      // already closed
    }
    reader.releaseLock();
  }
}
