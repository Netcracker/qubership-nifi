"""Preview or apply shared HTTP router migrations to exported NiFi snapshots."""

import argparse
import codecs
import fnmatch
import json
import os
import shutil
import sys
import tempfile
from collections import Counter, defaultdict
from pathlib import Path
from uuid import UUID, uuid4

from json_format import detect_format, dumps

SOURCE = "org.apache.nifi.processors.standard.HandleHttpRequest"
TARGET = "org.qubership.nifi.processors.http.HandleRoutedHttpRequest"
ROUTER_TYPE = "org.qubership.nifi.service.http.StandardHttpRouterService"
ROUTER = "DefaultStandardHttpRouterService"
DISPLAY = {
    "http-router-service": "HTTP Router Service",
    "request-path": "Request Path",
    "http-context-map": "HTTP Context Map",
    "container-queue-size": "Container Queue Size",
    "request-queue-timeout": "Request Queue Timeout",
    "allow-get": "Allow GET",
    "allow-post": "Allow POST",
    "allow-put": "Allow PUT",
    "allow-delete": "Allow DELETE",
    "allow-head": "Allow HEAD",
    "allow-options": "Allow OPTIONS",
    "additional-http-methods": "Additional HTTP Methods",
    "parameters-to-attributes": "Parameters to Attributes",
    "multipart-request-max-size": "Multipart Request Max Size",
    "multipart-read-buffer-size": "Multipart Read Buffer Size",
}
MAPPING = {label: key for key, label in DISPLAY.items()
           if key not in ("http-router-service", "request-path", "request-queue-timeout")}
MAPPING["Allowed Paths"] = "request-path"
# Earlier exports use API names instead of display names for these four properties.
for key in ("container-queue-size", "multipart-request-max-size",
            "multipart-read-buffer-size", "parameters-to-attributes"):
    MAPPING[key] = key

LISTENER = {"Listening Port", "Hostname", "SSL Context Service", "HTTP Protocols",
            "Maximum Threads", "Request Header Maximum Size", "Client Authentication",
            "Default URL Character Set"}


def groups(group):
    yield group
    for child in group.get("processGroups", []):
        yield from groups(child)


def router_reference(snapshot, router_id):
    external = snapshot.get("externalControllerServices", {})
    matches = [key for key, value in external.items() if value.get("name") == ROUTER]
    if len(matches) > 1:
        raise ValueError(f"multiple external references named {ROUTER}")
    ref = matches[0] if matches else router_id
    if ref in external:
        entry = external[ref]
        if entry.get("identifier") != ref or entry.get("name") != ROUTER:
            raise ValueError(f"conflicting external reference {ref}")
    for group in groups(snapshot["flowContents"]):
        for service in group.get("controllerServices", []):
            if service.get("name") == ROUTER or service.get("identifier") == ref:
                raise ValueError(f"local controller service conflicts with {ROUTER}")
    return ref


def queue_timeout(context_map):
    if context_map is None:
        return "30 sec"
    properties = context_map.get("properties") or {}
    # StandardHttpContextMap exports can omit the default Request Expiration.
    return properties.get("Request Expiration") or "1 min"


def convert(processor, ref, services):
    old = processor["properties"]
    if not (old.get("HTTP Context Map") or "").strip():
        raise ValueError("missing HTTP Context Map")
    unknown = old.keys() - MAPPING.keys() - LISTENER
    if unknown:
        raise ValueError(f"unmapped properties {sorted(unknown)}")
    props = {"http-router-service": ref}
    for name, value in old.items():
        if name in MAPPING:
            key = MAPPING[name]
            if key in props and props[key] != value:
                raise ValueError(f"conflicting values for {key}")
            props[key] = value
    props["request-queue-timeout"] = queue_timeout(services.get(props["http-context-map"]))
    processor["type"] = TARGET
    processor["bundle"] = {"group": "org.qubership.nifi", "artifact": "qubership-nifi-http-router-processors-nar",
                           "version": "2.10.0"}
    if processor.get("name") == "HandleHttpRequest":
        processor["name"] = "HandleRoutedHttpRequest"
    processor["properties"] = props
    processor["propertyDescriptors"] = {
        key: {"name": key, "displayName": DISPLAY[key],
              "identifiesControllerService": key in ("http-context-map", "http-router-service"),
              "sensitive": False, "dynamic": False}
        for key in props
    }


def export_paths(root):
    if root.is_file():
        yield root
        return

    def fail_scan(error):
        raise error

    # A skipped subtree could contain a processor that already owns a route.
    for folder, _, names in os.walk(root, onerror=fail_scan):
        for name in fnmatch.filter(names, "*.json"):
            yield Path(folder) / name


def snapshots(root):
    for path in sorted(export_paths(root)):
        if path.is_symlink():
            continue
        raw = path.read_bytes()
        try:
            data = json.loads(raw.decode("utf-8-sig"))
        except (UnicodeDecodeError, json.JSONDecodeError) as error:
            raise ValueError(f"Invalid JSON in {path} - {error}") from error
        if isinstance(data, dict) and isinstance(data.get("flowContents"), dict):
            yield path, raw, data


def render(raw, data):
    content = raw.decode("utf-8-sig")
    fmt = detect_format(content)
    for warning in fmt.warnings:
        print(warning)
    result = dumps(data, fmt)
    if "\r\n" in content:
        result = result.replace("\n", "\r\n")
    return result.encode("utf-8-sig" if raw.startswith(codecs.BOM_UTF8) else "utf-8")


def replace_export(path, original, output):
    staged = None
    try:
        with tempfile.NamedTemporaryFile(dir=path.parent, suffix=".tmp", delete=False) as temporary:
            staged = Path(temporary.name)
            temporary.write(output)
        if not os.access(path, os.W_OK):
            raise PermissionError(f"Cannot write to {path}")
        shutil.copymode(path, staged)
        if path.read_bytes() != original:
            raise ValueError(f"{path} changed during the migration")
        staged.replace(path)
    finally:
        if staged is not None:
            staged.unlink(missing_ok=True)


def migrate(root, apply=False, router_id=None):
    # Share one new external reference across the snapshots in this run.
    router_id = str(router_id or uuid4())
    route_counts = Counter()
    existing_routes = defaultdict(list)
    candidates = defaultdict(list)
    originals = {}
    for path, raw, data in snapshots(root):
        for group in groups(data["flowContents"]):
            for p in group.get("processors", []):
                kind = p.get("type")
                if kind not in (SOURCE, TARGET):
                    continue
                label = f"{path} / {p.get('name')} ({p['identifier']})"
                props = p.get("properties") or {}
                if kind == TARGET:
                    service = data.get("externalControllerServices", {}).get(props.get("http-router-service"), {})
                    if service.get("name") != ROUTER:
                        continue
                    route = props.get("request-path")
                else:
                    route = props.get("Allowed Paths")
                    candidates[path].append((p, label, route))
                    originals[path] = raw, data
                if route and route.strip():
                    route_counts[route] += 1
                    if kind == TARGET:
                        existing_routes[route].append(label)

    for route, owners in existing_routes.items():
        if route_counts[route] > 1:
            for owner in owners:
                print(f"EXISTING {owner} - duplicate route {route!r}")

    changes = {}
    changed = skipped = 0
    for path, entries in candidates.items():
        raw, data = originals[path]
        services = {
            service["identifier"]: service
            for group in groups(data["flowContents"])
            for service in group.get("controllerServices", [])
        }
        router_error = None
        try:
            ref = router_reference(data, router_id)
        except ValueError as error:
            router_error = str(error)
        modified = False
        for processor, label, route in entries:
            old = processor.get("properties") or {}
            try:
                if not route or not route.strip():
                    raise ValueError("missing Allowed Paths, ask for a route")
                if route_counts[route] > 1:
                    raise ValueError(f"duplicate route {route!r}")
                if router_error is not None:
                    raise ValueError(router_error)
                convert(processor, ref, services)
            except ValueError as error:
                print(f"SKIP {label} - {error}")
                skipped += 1
                continue
            data.setdefault("externalControllerServices", {}).setdefault(ref, {"identifier": ref, "name": ROUTER})
            listener = {k: v for k, v in old.items() if k in LISTENER and v is not None}
            print(f"{label} -> {route!r} via {ROUTER}, review removed settings {listener}")
            modified = True
            changed += 1
        if modified:
            changes[path] = render(raw, data)
    if apply:
        for path, output in changes.items():
            replace_export(path, originals[path][0], output)
    print(f"{'Migrated' if apply else 'Would migrate'} {changed} processors in {len(changes)} files, skipped {skipped}")
    return 2 if skipped else 0


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path, help="Export directory or snapshot JSON file")
    parser.add_argument("--router-id", type=UUID, help="Live root router UUID for new external references")
    parser.add_argument("--apply", action="store_true", help="Write eligible changes in place")
    args = parser.parse_args()
    if not args.root.exists():
        parser.error("Export path does not exist")
    try:
        sys.exit(migrate(args.root, args.apply, args.router_id))
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        sys.exit(f"Migration failed - {error}")
