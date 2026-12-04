#!/usr/bin/env python3
"""Historical C1 entry point; current source no longer implements the cache.

The small I/O helpers remain for reading and archiving old component evidence.
Re-running a C1 measurement requires its sealed source, consumer and tools; an
otherwise inert Go build tag is not proof that the cache implementation ran.
"""
import hashlib
import json


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def load(path):
    return json.loads(path.read_text())


def dump(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def require(value, message):
    if not value:
        raise ValueError(message)


def main():
    raise SystemExit(
        "C1 parse cache is retired from current source. "
        "Use the sealed source and tools described in owner_cache/README.md."
    )


if __name__ == "__main__":
    main()
