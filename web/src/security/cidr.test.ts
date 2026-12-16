import assert from "node:assert/strict";
import { test } from "node:test";
import { entryProblem, parsePasted } from "./cidr.ts";

test("accepts addresses and ranges, IPv4 and IPv6", () => {
  for (const ok of [
    "203.0.113.7",
    "10.0.0.0/8",
    "0.0.0.0/0",
    "192.168.1.0/24",
    "2001:db8::/32",
    "2001:DB8::1",
    "::1",
    "::",
    "::ffff:203.0.113.9",
    "::ffff:10.0.0.0/104",
    "2001:db8:0:0:0:0:0:1",
    "fe80::1/128",
    " 10.1.2.3/24 ",
  ]) {
    assert.equal(entryProblem(ok), null, ok);
  }
});

test("names what is wrong", () => {
  const bad: Record<string, string> = {
    "": "empty",
    "   ": "empty",
    abc: "format",
    "10.0.0.256": "format",
    "10.0.0": "format",
    "01.2.3.4": "format",
    "10.0.0.0/33": "prefix",
    "10.0.0.0/": "prefix",
    "10.0.0.0/ab": "prefix",
    "2001:db8::/129": "prefix",
    "1.2.3.4/8/9": "format",
    "1.2.3.4 5.6.7.8": "spaces",
    "1.2.3.4,5.6.7.8": "spaces",
    "1:2:3:4:5:6:7": "format",
    "1:2:3:4:5:6:7:8:9": "format",
    "1::2::3": "format",
    ":::": "format",
    "2001:db8::g": "format",
    "12345::1": "format",
    "fe80::1%eth0": "format",
  };
  for (const [input, want] of Object.entries(bad)) assert.equal(entryProblem(input), want, JSON.stringify(input));
});

test("splits pasted lists and keeps notes", () => {
  assert.deepEqual(parsePasted("10.0.0.0/8 # office\n203.0.113.1, 203.0.113.2\n\n  2001:db8::/32  "), [
    { cidr: "10.0.0.0/8", note: "office" },
    { cidr: "203.0.113.1", note: "" },
    { cidr: "203.0.113.2", note: "" },
    { cidr: "2001:db8::/32", note: "" },
  ]);
});
