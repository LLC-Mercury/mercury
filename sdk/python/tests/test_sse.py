import unittest

from mercury_sdk import SSEParser, iter_sse

SAMPLE = (
    ": ping\n\n"
    'event: start\ndata: {"a":1}\n\n'
    "event: message\ndata: line one\ndata: line two\n\n"
    "data:no-space\n\n"
    "event: end\ndata\n\n"
)

EXPECTED = [
    ("start", '{"a":1}'),
    ("message", "line one\nline two"),
    ("message", "no-space"),
    ("end", ""),
]


def parse_all(chunks):
    p = SSEParser()
    out = []
    for c in chunks:
        out.extend(p.push(c))
    p.end()
    return [(m.event, m.data) for m in out]


class SSEParserTest(unittest.TestCase):
    def variants(self):
        return [SAMPLE, SAMPLE.replace("\n", "\r\n"), SAMPLE.replace("\n", "\r")]

    def test_line_endings(self):
        for s in self.variants():
            self.assertEqual(parse_all([s]), EXPECTED)

    def test_every_chunk_boundary(self):
        for s in self.variants():
            for i in range(len(s) + 1):
                self.assertEqual(parse_all([s[:i], s[i:]]), EXPECTED, f"split at {i}")
            self.assertEqual(parse_all(list(s)), EXPECTED)

    def test_bom_comments_unknown_fields_id_retry(self):
        p = SSEParser()
        got = p.push("\ufeffid: 7\nretry: 1500\nfoo: bar\n: comment\nevent: x\ndata: 1\n\n")
        self.assertEqual(len(got), 1)
        m = got[0]
        self.assertEqual((m.event, m.data, m.id, m.retry), ("x", "1", "7", 1500))

    def test_unterminated_event_is_dropped(self):
        self.assertEqual(parse_all(["event: a\ndata: 1\n\nevent: b\ndata: 2\n"]), [("a", "1")])

    def test_event_without_data_is_not_dispatched(self):
        self.assertEqual(parse_all(["event: lonely\n\n"]), [])

    def test_utf8_split_across_byte_chunks(self):
        raw = 'event: message\ndata: {"delta":"Привет 👋"}\n\n'.encode("utf-8")
        out = list(iter_sse(raw[i : i + 1] for i in range(len(raw))))
        self.assertEqual(len(out), 1)
        self.assertEqual(out[0].data, '{"delta":"Привет 👋"}')


if __name__ == "__main__":
    unittest.main()
