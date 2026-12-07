"""Check the native ABI and reject retired KCP and QUIC APIs in headers and exports."""
import ctypes
from pathlib import Path
import re
import sys

RETIRED_EXPORTS = {
    "roost_set_kcp_tuning", "roost_get_kcp_stats",
    "roost_transport_create_with_kcp_tuning", "roost_transport_get_kcp_stats",
    "roost_has_quic", "roost_connect_quic", "roost_migrate_quic",
    "roost_transport_create_quic", "roost_transport_migrate_quic",
}
RETIRED_NAMES = RETIRED_EXPORTS | {
    "roost_kcp_tuning", "roost_kcp_stats", "set_kcp_tuning", "kcp_stats",
    "disable_repair", "max_repair_copies", "kcp_ack_batch", "dual_ack_every", "dual_ack_max_delay_ms",
    "connect_quic", "quic_server_name", "quic_ca_pem",
}
# Main ABI 2 built by default: client.h, lockstep.h and transport.h.
# views.h requires the optional ROOST_WITH_PROTOBUF build.
ORDINARY_EXPORTS = {
    "roost_abi_version",
    "roost_active_link",
    "roost_cancel",
    "roost_clock_probe",
    "roost_connect",
    "roost_connect_dual",
    "roost_create",
    "roost_default_options",
    "roost_destroy",
    "roost_disconnect",
    "roost_lockstep_catchup",
    "roost_lockstep_create",
    "roost_lockstep_destroy",
    "roost_lockstep_error",
    "roost_lockstep_hash",
    "roost_lockstep_next",
    "roost_lockstep_receive",
    "roost_lockstep_submit",
    "roost_notify",
    "roost_poll",
    "roost_request",
    "roost_request_with_timeout",
    "roost_transport_active_link",
    "roost_transport_close",
    "roost_transport_create",
    "roost_transport_destroy",
    "roost_transport_error",
    "roost_transport_poll",
    "roost_transport_read",
    "roost_transport_wake",
    "roost_transport_write",
    "roost_network_changed",
    "roost_transport_network_changed",
}

def check_headers(root):
    if not (root / "roost/client.h").is_file():
        raise SystemExit("missing public header tree")
    for path in sorted(root.rglob("*")):
        if path.suffix in {".h", ".hpp"}:
            code = re.sub(r"/\*.*?\*/|//[^\n]*", "", path.read_text(encoding="utf8"), flags=re.S)
            unexpected = RETIRED_NAMES.intersection(re.findall(r"\b\w+\b", code))
            if unexpected:
                raise SystemExit(f"{path}: retired public names {sorted(unexpected)}")

def check_exports(path):
    library = ctypes.CDLL(str(path.resolve()))
    missing = sorted(name for name in ORDINARY_EXPORTS if not hasattr(library, name))
    leaked = sorted(name for name in RETIRED_EXPORTS if hasattr(library, name))
    if missing or leaked:
        raise SystemExit(f"missing ordinary exports: {missing}; retired exports still present: {leaked}")

if __name__ == "__main__":
    action, path = sys.argv[1:]
    {"headers": check_headers, "exports": check_exports}[action](Path(path))
