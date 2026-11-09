#!/usr/bin/env python3
"""Rewrite "bplist:<hex>" values in fpstate-probe.sh's table dumps as a
one-line summary (prompts/080 W4). Plain property lists print as JSON;
NSKeyedArchiver blobs (NSError in *_throttle.last_error) print the strings
among their archived objects."""
import json, plistlib, re, sys

def summarize(h):
    try:
        v = plistlib.loads(bytes.fromhex(h))
    except Exception as e:
        return f"bplist(undecodable: {e})"
    if isinstance(v, dict) and v.get("$archiver") == "NSKeyedArchiver":
        objs = [o for o in v.get("$objects", []) if isinstance(o, (str, int)) and o != "$null"]
        return "archived" + json.dumps(objs)
    return json.dumps(v, default=lambda o: o.hex() if isinstance(o, bytes) else str(o), sort_keys=True)

for path in sys.argv[1:]:
    with open(path, encoding="utf-8", errors="replace") as f:
        s = f.read()
    s = re.sub(r"bplist:([0-9A-F]+)", lambda m: summarize(m.group(1)), s)
    with open(path, "w") as f:
        f.write(s)
