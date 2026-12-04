"""Compare Go build provenance without treating a moved file as a new build.

Callers must independently verify the executable SHA-256. Only the display
path before ': ' on the first line may differ. Version, modules, dependencies,
flags, tags, architecture and all other output bytes remain strict.
"""
from pathlib import Path


def compare_build_info(actual, recorded, binary):
    binary = Path(binary).resolve()
    prefix = str(binary) + ": "
    if not actual.startswith(prefix):
        raise ValueError("unexpected current executable header")
    header = recorded.partition("\n")[0]
    old_path, separator, version = header.rpartition(": ")
    if not separator or not version or Path(old_path).name != binary.name:
        raise ValueError("recorded build info names another executable")
    old_prefix = old_path + ": "
    if actual[len(prefix):] != recorded[len(old_prefix):]:
        raise ValueError("non-path binary build information changed")
    return {
        "binary": binary.name,
        "original_path": old_path,
        "current_path": str(binary),
        "display_path_changed": old_path != str(binary),
        "non_path_payload_equal": True,
    }
