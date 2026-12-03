#!/usr/bin/env python3
"""Recompute the versioned sister-presence TSV FNV-1a digest."""

from pathlib import Path
import sys


OFFSET = 14695981039346656037
PRIME = 1099511628211
MASK = (1 << 64) - 1


def digest(path: Path) -> int:
    value = OFFSET
    for line in path.read_bytes().split(b"\n"):
        if line.endswith(b"\r"):
            line = line[:-1]
        if not line:
            continue
        for field in line.split(b"\t"):
            for byte in field + b"\0":
                value = ((value ^ byte) * PRIME) & MASK
    return value


def main() -> int:
    paths = [Path(arg) for arg in sys.argv[1:]]
    if not paths:
        print("usage: python tools/presence_digest.py <catalog.tsv> [matching-copy.tsv ...]", file=sys.stderr)
        return 2
    first = paths[0].read_bytes()
    for path in paths[1:]:
        if path.read_bytes() != first:
            print(f"catalog copies differ: {paths[0]} and {path}", file=sys.stderr)
            return 1
    print(f"{digest(paths[0]):016x}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
