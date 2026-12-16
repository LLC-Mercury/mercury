/** @jsxImportSource preact */
import type { ComponentChild } from "preact";

// Markdown-lite for chat answers: paragraphs, headings (as bold lines), bullet
// and numbered lists, fenced and inline code, bold, italic and http(s) links.
// It builds elements, never HTML, so nothing an answer says can inject markup.

const inline = /(`[^`\n]+`)|(\*\*[^*\n]+\*\*)|(\*[^*\s][^*\n]*\*)|(\[[^\]\n]+\]\((https?:\/\/[^\s)]+)\))/g;

function spans(text: string): ComponentChild[] {
  const out: ComponentChild[] = [];
  let last = 0;
  for (const m of text.matchAll(inline)) {
    if (m.index > last) out.push(text.slice(last, m.index));
    const [all] = m;
    if (m[1]) out.push(<code>{all.slice(1, -1)}</code>);
    else if (m[2]) out.push(<strong>{all.slice(2, -2)}</strong>);
    else if (m[3]) out.push(<em>{all.slice(1, -1)}</em>);
    else {
      const label = all.slice(1, all.indexOf("]("));
      out.push(
        <a href={m[5]} target="_blank" rel="noopener noreferrer">
          {label}
        </a>,
      );
    }
    last = m.index + all.length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

function lines(text: string): ComponentChild[] {
  const out: ComponentChild[] = [];
  text.split("\n").forEach((l, i) => {
    if (i) out.push(<br />);
    out.push(...spans(l));
  });
  return out;
}

export function Markdown({ text }: { text: string }) {
  const out: ComponentChild[] = [];
  const src = text.replace(/\r\n?/g, "\n").split("\n");
  let para: string[] = [];
  const flush = () => {
    if (para.length) out.push(<p>{lines(para.join("\n"))}</p>);
    para = [];
  };
  for (let i = 0; i < src.length; i++) {
    const line = src[i];
    if (/^\s*```/.test(line)) {
      flush();
      const code: string[] = [];
      for (i++; i < src.length && !/^\s*```/.test(src[i]); i++) code.push(src[i]);
      out.push(
        <pre>
          <code>{code.join("\n")}</code>
        </pre>,
      );
      continue;
    }
    const list = /^\s*(?:([-*•])|(\d+)[.)])\s+(.*)$/.exec(line);
    if (list) {
      flush();
      const ordered = !list[1];
      const items: string[] = [list[3]];
      while (i + 1 < src.length) {
        const next = /^\s*(?:([-*•])|(\d+)[.)])\s+(.*)$/.exec(src[i + 1]);
        if (!next || !next[1] !== ordered) break;
        items.push(next[3]);
        i++;
      }
      const li = items.map((x) => <li>{spans(x)}</li>);
      out.push(ordered ? <ol>{li}</ol> : <ul>{li}</ul>);
      continue;
    }
    const head = /^#{1,6}\s+(.*)$/.exec(line);
    if (head) {
      flush();
      out.push(
        <p>
          <strong>{spans(head[1])}</strong>
        </p>,
      );
      continue;
    }
    if (!line.trim()) flush();
    else para.push(line);
  }
  flush();
  return <>{out}</>;
}
