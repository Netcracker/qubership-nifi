import codecs
import errno
import json
import os
import stat
import subprocess
import sys
import tempfile
from pathlib import Path
from uuid import UUID

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import migrate as migration
from json_format import reformat
from migrate import migrate

SOURCE = "org.apache.nifi.processors.standard.HandleHttpRequest"
TARGET = "org.qubership.nifi.processors.http.HandleRoutedHttpRequest"
ROUTER = "DefaultStandardHttpRouterService"


def snapshot(route="/orders(/.*)?"):
    processor = {
        "type": SOURCE, "name": "Receive orders", "identifier": "request",
        "bundle": {"version": "1.28.1"},
        "properties": {"Listening Port": "9000", "Allowed Paths": route, "HTTP Context Map": "map",
                       "Allow GET": "false", "Additional HTTP Methods": "PATCH"},
        "propertyDescriptors": {"Listening Port": {"name": "Listening Port"}},
    }
    return {"flowContents": {"processGroups": [{"processors": [processor]}]}}


def request(data):
    return data["flowContents"]["processGroups"][0]["processors"][0]


@pytest.mark.parametrize("method", ["POST", "PUT", "DELETE", "HEAD", "OPTIONS"])
@pytest.mark.parametrize("value", ["true", "false"])
def test_allowed_method_keeps_its_value(tmp_path, method, value):
    data = snapshot()
    request(data)["properties"][f"Allow {method}"] = value
    path = tmp_path / "orders.json"
    path.write_text(json.dumps(data))
    assert migrate(path, apply=True) == 0
    assert request(json.loads(path.read_bytes()))["properties"][f"allow-{method.lower()}"] == value


@pytest.mark.parametrize("queue", ["Container Queue Size", "container-queue-size"])
def test_nested_request_shares_root_router_and_keeps_response_mapping(tmp_path, queue, capsys):
    data = snapshot()
    properties = request(data)["properties"]
    properties[queue] = "#{capacity}"
    properties["Multipart Request Max Size"] = "5 MB"
    properties["Multipart Read Buffer Size"] = "128 KB"
    properties["Parameters to Attributes"] = "orderId,region"
    properties["SSL Context Service"] = "tls"
    group = data["flowContents"]["processGroups"][0]
    response = {"type": "org.apache.nifi.processors.standard.HandleHttpResponse",
                "properties": {"HTTP Context Map": "map"}}
    group["processors"].append(response)
    group["connections"] = [{"source": {"id": "request"}}]
    file = tmp_path / "flow.json"
    original = json.dumps(data, indent="\t").replace("\n", "\r\n") + "\r\n"
    file.write_bytes(original.encode("utf-8-sig"))

    assert migrate(tmp_path) == 0
    preview = capsys.readouterr().out
    assert "'Listening Port': '9000'" in preview
    assert "'SSL Context Service': 'tls'" in preview
    assert file.read_bytes() == original.encode("utf-8-sig")
    assert migrate(tmp_path, apply=True) == 0
    result = file.read_bytes()
    assert result.startswith(codecs.BOM_UTF8 + b'{\r\n\t"flowContents": {\r\n')
    assert result.endswith(b"}\r\n")
    migrated = json.loads(result)
    p = request(migrated)
    assert p["type"] == TARGET
    assert p["bundle"] == {"group": "org.qubership.nifi", "artifact": "qubership-nifi-http-router-processors-nar",
                           "version": "2.10.0"}
    assert (p["identifier"], p["name"]) == ("request", "Receive orders")
    ref = p["properties"]["http-router-service"]
    assert migrated["externalControllerServices"] == {ref: {"identifier": ref, "name": ROUTER}}
    assert p["properties"] == {
        "http-router-service": ref, "request-path": "/orders(/.*)?", "http-context-map": "map",
        "allow-get": "false", "additional-http-methods": "PATCH", "container-queue-size": "#{capacity}",
        "request-queue-timeout": "30 sec",
        "multipart-request-max-size": "5 MB", "multipart-read-buffer-size": "128 KB",
        "parameters-to-attributes": "orderId,region",
    }
    assert p["propertyDescriptors"].keys() == p["properties"].keys()
    assert {k for k, v in p["propertyDescriptors"].items() if v["identifiesControllerService"]} == {
        "http-router-service", "http-context-map"}
    updated = migrated["flowContents"]["processGroups"][0]
    assert updated["processors"][1] == response
    assert updated["connections"] == group["connections"]
    assert migrate(tmp_path, apply=True) == 0
    assert file.read_bytes() == result


@pytest.mark.parametrize("change,reason", [
    pytest.param({"Allowed Paths": None}, "ask for a route", id="null-route"),
    pytest.param({"Allowed Paths": ""}, "ask for a route", id="empty-route"),
    pytest.param({"Allowed Paths": " "}, "ask for a route", id="whitespace-route"),
    pytest.param({"HTTP Context Map": ""}, "missing HTTP Context Map", id="blank-context-map"),
    pytest.param({"New Property": "value"}, "unmapped properties", id="unknown-property"),
])
def test_unresolved_request_is_unchanged_while_eligible_peer_migrates(tmp_path, change, reason, capsys):
    data = snapshot()
    request(data)["properties"].update(change)
    file = tmp_path / "skip.json"
    original = json.dumps(data)
    file.write_text(original)
    other = tmp_path / "other.json"
    other.write_text(json.dumps(snapshot("/other"), separators=(",", ":")))
    assert migrate(tmp_path, apply=True) == 2
    assert reason in capsys.readouterr().out
    assert file.read_text() == original
    assert request(json.loads(other.read_text()))["type"] == TARGET
    assert "\n" not in other.read_text()


@pytest.mark.parametrize("live_id", [None, "6b823278-539c-499c-a0d3-2a426a8e5008"])
def test_existing_external_reference_is_reused(tmp_path, live_id):
    data = snapshot()
    data["externalControllerServices"] = {"existing": {"identifier": "existing", "name": ROUTER},
                                          "other": {"identifier": "other", "name": "Other"}}
    path = tmp_path / "export.json"
    path.write_text(json.dumps(data))
    assert migrate(path, apply=True, router_id=live_id) == 0
    result = json.loads(path.read_bytes())
    assert request(result)["properties"]["http-router-service"] == "existing"
    assert result["externalControllerServices"] == data["externalControllerServices"]


@pytest.mark.parametrize("existing", [True, False])
def test_identical_routes_in_different_files_remain_unchanged(tmp_path, existing):
    original_route = tmp_path / "original.json"
    competing = tmp_path / "competing.json"
    data = snapshot()
    original_route.write_text(json.dumps(data))
    if existing:
        assert migrate(original_route, apply=True) == 0
    request(data)["properties"]["Allow GET"] = "true"
    competing.write_text(json.dumps(data))
    originals = original_route.read_bytes(), competing.read_bytes()
    assert migrate(tmp_path, apply=True) == 2
    assert (original_route.read_bytes(), competing.read_bytes()) == originals


@pytest.mark.parametrize("apply", [False, True], ids=["preview", "apply"])
@pytest.mark.parametrize("unrelated", [False, True], ids=["routed-only", "with-legacy"])
def test_duplicate_existing_routes_report_each_owner_without_skips(tmp_path, capsys, apply, unrelated):
    originals = {}
    router = "6b823278-539c-499c-a0d3-2a426a8e5008"
    for name in ("a", "b"):
        path = tmp_path / f"{name}.json"
        data = snapshot("/orders")
        request(data)["identifier"] = name
        path.write_text(json.dumps(data))
        assert migrate(path, apply=True, router_id=router) == 0
        originals[path] = path.read_bytes()
    capsys.readouterr()
    other = tmp_path / "other.json"
    if unrelated:
        other.write_text(json.dumps(snapshot("/other")))

    assert migrate(tmp_path, apply=apply, router_id=router) == 0
    lines = capsys.readouterr().out.splitlines()
    for path, original in originals.items():
        assert lines.count(f"EXISTING {path} / Receive orders ({path.stem}) - duplicate route '/orders'") == 1
        assert path.read_bytes() == original
    count = int(unrelated)
    verb = "Migrated" if apply else "Would migrate"
    assert lines[-1] == f"{verb} {count} processors in {count} files, skipped 0"
    if unrelated:
        assert request(json.loads(other.read_bytes()))["type"] == (TARGET if apply else SOURCE)


@pytest.mark.parametrize("live_id", [None, "6b823278-539c-499c-a0d3-2a426a8e5008"])
def test_new_references_share_one_router_id_across_exports(tmp_path, live_id):
    files = [tmp_path / "orders.json", tmp_path / "items.json"]
    for path in files:
        path.write_text(json.dumps(snapshot("/" + path.stem)))
    assert migrate(tmp_path, apply=True, router_id=live_id) == 0
    results = [json.loads(path.read_bytes()) for path in files]
    refs = [request(data)["properties"]["http-router-service"] for data in results]
    assert refs[0] == refs[1]
    if live_id:
        assert refs[0] == live_id
    else:
        assert UUID(refs[0]).version == 4
    for data in results:
        assert data["externalControllerServices"] == {refs[0]: {"name": ROUTER, "identifier": refs[0]}}


@pytest.mark.parametrize("route", [pytest.param(None, id="absent-key"), pytest.param(" ", id="repeated-whitespace")])
def test_each_missing_route_requests_a_path_by_id(tmp_path, route, capsys):
    for name in ("orders", "items"):
        data = snapshot(route)
        request(data)["identifier"] = name
        if route is None:
            del request(data)["properties"]["Allowed Paths"]
        (tmp_path / f"{name}.json").write_text(json.dumps(data))
    assert migrate(tmp_path, apply=True) == 2
    output = capsys.readouterr().out.splitlines()
    for name in ("orders", "items"):
        messages = [line for line in output if f"({name}) - " in line]
        assert len(messages) == 1
        assert "ask for a route" in messages[0]
        assert request(json.loads((tmp_path / f"{name}.json").read_bytes()))["type"] == SOURCE


@pytest.mark.parametrize("conflict,reason", [
    ("duplicate-name", "multiple external references"),
    ("external-id", "conflicting external reference"),
    ("inconsistent-id", "conflicting external reference"),
    ("local-name", "local controller service conflicts"),
    ("local-id", "local controller service conflicts"),
    ("queue-alias", "conflicting values for container-queue-size"),
])
def test_conflict_preserves_export_and_reports_reason(tmp_path, conflict, reason, capsys):
    data = snapshot()
    live_id = "6b823278-539c-499c-a0d3-2a426a8e5008"
    external = data["externalControllerServices"] = {}
    if conflict == "duplicate-name":
        external.update({key: {"identifier": key, "name": ROUTER} for key in ("router-a", "router-b")})
    elif conflict == "external-id":
        external[live_id] = {"identifier": live_id, "name": "Other"}
    elif conflict == "inconsistent-id":
        external["router"] = {"identifier": "different", "name": ROUTER}
    elif conflict.startswith("local-"):
        data["flowContents"]["controllerServices"] = [{
            "identifier": live_id if conflict == "local-id" else "other",
            "name": ROUTER if conflict == "local-name" else "Other",
        }]
    else:
        request(data)["properties"].update({"Container Queue Size": "100", "container-queue-size": "50"})
    path = tmp_path / "orders.json"
    original = json.dumps(data).encode()
    path.write_bytes(original)
    assert migrate(path, apply=True, router_id=live_id) == 2
    assert reason in capsys.readouterr().out
    assert path.read_bytes() == original


@pytest.mark.parametrize("nested", [False, True], ids=["direct", "nested"])
@pytest.mark.parametrize("count", [16, 32])
@pytest.mark.parametrize("conflict", [False, True], ids=["available", "conflict"])
def test_router_validation_scales_with_groups(tmp_path, monkeypatch, capsys, nested, count, conflict):
    children = [snapshot(f"/api/{i}")["flowContents"]["processGroups"][0] for i in range(count)]
    for i, child in enumerate(children):
        child["processors"][0]["identifier"] = str(i)
    root = {"processGroups": [{"processGroups": children}] if nested else children}
    if conflict:
        children[-1]["controllerServices"] = [{"identifier": "local", "name": ROUTER}]
    path = tmp_path / "export.json"
    original = json.dumps({"flowContents": root}).encode()
    path.write_bytes(original)
    visits = 0
    groups = migration.groups

    def count_visits(group):
        nonlocal visits
        visits += 1
        yield from groups(group)

    monkeypatch.setattr(migration, "groups", count_visits)
    assert migrate(path, apply=True) == (2 if conflict else 0)
    assert visits <= 3 * (count + 1 + int(nested))
    lines = capsys.readouterr().out.splitlines()
    if conflict:
        assert path.read_bytes() == original
        for i in range(count):
            assert f"SKIP {path} / Receive orders ({i}) - local controller service conflicts with {ROUTER}" in lines
    else:
        assert lines[-1] == f"Migrated {count} processors in 1 files, skipped 0"


def test_cli_uses_live_router_id_for_processor_and_external_reference(tmp_path):
    script = Path(__file__).resolve().parents[1] / "scripts" / "migrate.py"
    path = tmp_path / "orders.json"
    path.write_text(json.dumps(snapshot()))
    live = "6b823278-539c-499c-a0d3-2a426a8e5008"
    subprocess.run([sys.executable, str(script), str(path), "--router-id", live, "--apply"], check=True, timeout=15)
    result = json.loads(path.read_bytes())
    assert request(result)["properties"]["http-router-service"] == live
    assert result["externalControllerServices"] == {live: {"identifier": live, "name": ROUTER}}


@pytest.mark.parametrize("invalid_id", [pytest.param(True, id="usage-error"), pytest.param(False, id="skipped")])
def test_cli_summary_distinguishes_skipped_processors_from_argument_errors(tmp_path, invalid_id):
    script = Path(__file__).resolve().parents[1] / "scripts" / "migrate.py"
    path = tmp_path / "orders.json"
    original = json.dumps(snapshot("")).encode()
    path.write_bytes(original)
    args = [sys.executable, str(script), str(path), "--apply"]
    if invalid_id:
        args.extend(["--router-id", "invalid"])
    result = subprocess.run(args, check=False, capture_output=True, text=True, timeout=15)
    assert result.returncode == 2
    assert path.read_bytes() == original
    if invalid_id:
        assert "--router-id" in result.stderr
        assert result.stdout == ""
    else:
        assert "ask for a route" in result.stdout
        assert "Migrated 0 processors in 0 files, skipped 1" in result.stdout


@pytest.mark.parametrize("content,expected", [
    ('{"a":1, "b": 2, "c": 3}', '{"a": 1, "b": 2, "c": 3}'),
    ('{"a":1,"b":2, "c":3, "d":4}', '{"a":1, "b":2, "c":3, "d":4}'),
], ids=["colon", "comma"])
def test_compact_json_uses_most_frequent_separator(content, expected):
    assert reformat(content) == expected


@pytest.mark.parametrize("separator,expected", [(" :", ":"), (" : ", ": ")], ids=["before", "both-sides"])
def test_colon_warning_matches_preserved_spacing(tmp_path, capsys, separator, expected):
    path = tmp_path / "orders.json"
    path.write_text(json.dumps(snapshot(), separators=(",", separator)))
    assert migrate(path, apply=True) == 0
    assert "removing spaces before colons" in capsys.readouterr().out
    assert path.read_text().startswith('{"flowContents"' + expected + '{')


@pytest.mark.parametrize("scope,properties,expected", [
    pytest.param("local", {"Request Expiration": "45 sec"}, "45 sec", id="same-group"),
    pytest.param("parent", {"Request Expiration": "2 min"}, "2 min", id="ancestor-group"),
    pytest.param("local", {"Request Expiration": "#{expiration}"}, "#{expiration}", id="parameter"),
    pytest.param("parent", {}, "1 min", id="omitted-expiration"),
    pytest.param("local", {"Request Expiration": None}, "1 min", id="null-expiration"),
    pytest.param("external", {}, "30 sec", id="external-map"),
])
def test_queue_timeout_follows_referenced_context_map(tmp_path, scope, properties, expected):
    data = snapshot()
    root = data["flowContents"]
    group = root["processGroups"][0]
    root["controllerServices"] = [{"identifier": "unrelated", "name": "HTTP Context Map",
                                   "properties": {"Request Expiration": "10 min"}}]
    if scope == "external":
        data["externalControllerServices"] = {"map": {"identifier": "map", "name": "Shared map"}}
    else:
        owner = group if scope == "local" else root
        owner.setdefault("controllerServices", []).append({
            "identifier": "map", "type": "org.apache.nifi.http.StandardHttpContextMap", "properties": properties,
        })
    path = tmp_path / "orders.json"
    path.write_text(json.dumps(data))

    assert migrate(path, apply=True) == 0
    result = json.loads(path.read_bytes())
    assert request(result)["properties"]["request-queue-timeout"] == expected
    assert result["flowContents"]["controllerServices"] == root["controllerServices"]
    assert result["flowContents"]["processGroups"][0].get("controllerServices") == group.get("controllerServices")


@pytest.mark.parametrize("failed_export", ["items", "orders"])
@pytest.mark.parametrize("written", [0, 17], ids=["empty", "partial"])
def test_failed_write_preserves_export_and_allows_retry(tmp_path, monkeypatch, failed_export, written):
    paths = [tmp_path / "items.json", tmp_path / "orders.json"]
    for path in paths:
        path.write_text(json.dumps(snapshot("/" + path.stem)))
    originals = {p: p.read_bytes() for p in paths}
    create = tempfile.NamedTemporaryFile
    pending = iter(paths)

    def interrupt_write(*args, **kwargs):
        staged = create(*args, **kwargs)
        if next(pending).stem == failed_export:
            write = staged.write

            def fail(data):
                write(data[:written])
                raise OSError(errno.ENOSPC, "No space left on device")

            staged.write = fail
        return staged

    with monkeypatch.context() as patch:
        patch.setattr(tempfile, "NamedTemporaryFile", interrupt_write)
        with pytest.raises(OSError) as failure:
            migrate(tmp_path, apply=True)
    assert failure.value.errno == errno.ENOSPC
    assert set(tmp_path.iterdir()) == set(paths)
    completed = {}
    for path in paths:
        content = path.read_bytes()
        processor = request(json.loads(content))
        if path.stem < failed_export:
            assert processor["type"] == TARGET
            completed[path] = content
        else:
            assert content == originals[path]
    assert migrate(tmp_path, apply=True) == 0
    for path in paths:
        assert request(json.loads(path.read_bytes()))["type"] == TARGET
    assert {p: p.read_bytes() for p in completed} == completed


def test_replacement_keeps_export_permissions(tmp_path):
    path = tmp_path / "orders.json"
    path.write_text(json.dumps(snapshot()))
    path.chmod(0o640)
    mode = stat.S_IMODE(path.stat().st_mode)
    assert migrate(path, apply=True) == 0
    assert stat.S_IMODE(path.stat().st_mode) == mode


def test_read_only_export_is_preserved_and_staged_file_removed(tmp_path, monkeypatch):
    path = tmp_path / "orders.json"
    original = json.dumps(snapshot()).encode()
    path.write_bytes(original)
    access = os.access

    def deny_write(target, mode):
        if target == path and mode == os.W_OK:
            return False
        return access(target, mode)

    monkeypatch.setattr(os, "access", deny_write)
    with pytest.raises(PermissionError) as failure:
        migrate(path, apply=True)
    assert str(path) in str(failure.value)
    assert path.read_bytes() == original
    assert list(tmp_path.iterdir()) == [path]


def test_failed_replacement_cleans_up_staged_export(tmp_path, monkeypatch):
    path = tmp_path / "orders.json"
    original = json.dumps(snapshot()).encode()
    path.write_bytes(original)

    def block_replace(staged, destination):
        assert staged.parent == destination.parent
        assert request(json.loads(staged.read_bytes()))["type"] == TARGET
        raise PermissionError(errno.EACCES, "Access denied", str(destination))

    monkeypatch.setattr(Path, "replace", block_replace)
    with pytest.raises(PermissionError) as failure:
        migrate(path, apply=True)
    assert failure.value.filename == str(path)
    assert path.read_bytes() == original
    assert list(tmp_path.iterdir()) == [path]


def test_edit_after_scan_survives_apply(tmp_path, monkeypatch):
    path = tmp_path / "orders.json"
    path.write_text(json.dumps(snapshot()))
    newer = json.dumps(snapshot("/new-route")).encode()
    create = tempfile.NamedTemporaryFile

    def edit_during_write(*args, **kwargs):
        staged = create(*args, **kwargs)
        path.write_bytes(newer)
        return staged

    monkeypatch.setattr(tempfile, "NamedTemporaryFile", edit_during_write)
    with pytest.raises(ValueError, match="orders.json changed during the migration"):
        migrate(path, apply=True)
    assert path.read_bytes() == newer
    assert list(tmp_path.iterdir()) == [path]


@pytest.mark.parametrize("apply", [False, True], ids=["preview", "apply"])
@pytest.mark.parametrize("subdir,code", [("restricted", errno.EACCES), ("nested/blocked", errno.EIO)])
def test_incomplete_route_scan_stops_before_writes(tmp_path, monkeypatch, apply, subdir, code):
    blocked = tmp_path / subdir
    blocked.mkdir(parents=True)
    original = json.dumps(snapshot()).encode()
    exports = [tmp_path / "orders.json", blocked / "duplicate.json"]
    for path in exports:
        path.write_bytes(original)
    scan = os.scandir

    def fail_listing(path):
        if Path(path) == blocked:
            raise OSError(code, os.strerror(code), str(blocked))
        return scan(path)

    monkeypatch.setattr(os, "scandir", fail_listing)
    with pytest.raises(OSError) as failure:
        migrate(tmp_path, apply=apply)
    assert failure.value.errno == code
    assert failure.value.filename == str(blocked)
    for path in exports:
        assert path.read_bytes() == original


@pytest.mark.parametrize("content,detail", [
    pytest.param(b"{\n", "line 2 column 1", id="malformed-json"),
    pytest.param(bytes([255]), "byte 0xff", id="invalid-utf8"),
])
@pytest.mark.parametrize("apply", [False, True], ids=["preview", "apply"])
def test_cli_reports_broken_export_before_writing_any_files(tmp_path, content, detail, apply):
    script = Path(__file__).resolve().parents[1] / "scripts" / "migrate.py"
    eligible = tmp_path / "items.json"
    original = json.dumps(snapshot()).encode()
    eligible.write_bytes(original)
    broken = tmp_path / "nested" / "broken.json"
    broken.parent.mkdir()
    broken.write_bytes(content)
    args = [sys.executable, str(script), str(tmp_path)]
    if apply:
        args.append("--apply")
    result = subprocess.run(args, check=False, capture_output=True, text=True, timeout=15)
    assert result.returncode == 1
    assert str(broken) in result.stderr
    assert detail in result.stderr
    assert eligible.read_bytes() == original
    assert broken.read_bytes() == content


@pytest.mark.parametrize("key,value", [
    ("multipart-request-max-size", "5 MB"),
    ("multipart-read-buffer-size", "128 KB"),
    ("parameters-to-attributes", "orderId,region"),
])
def test_legacy_property_keeps_its_value(tmp_path, key, value):
    data = snapshot()
    request(data)["properties"][key] = value
    path = tmp_path / "orders.json"
    path.write_text(json.dumps(data))
    assert migrate(path, apply=True) == 0
    assert request(json.loads(path.read_bytes()))["properties"][key] == value


@pytest.mark.parametrize("split", [False, True], ids=["one-export", "separate-exports"])
@pytest.mark.parametrize("count", [16, 32])
def test_duplicate_report_names_each_participant_once(tmp_path, capsys, split, count):
    existing = snapshot("/health")
    request(existing)["identifier"] = "registered"
    path = tmp_path / "registered.json"
    path.write_text(json.dumps(existing))
    assert migrate(path, apply=True) == 0
    capsys.readouterr()

    candidates = [dict(request(snapshot("/health")), identifier=f"candidate-{i}") for i in range(count)]
    if split:
        for processor in candidates:
            path = tmp_path / (processor["identifier"] + ".json")
            path.write_text(json.dumps({"flowContents": {"processors": [processor]}}))
    else:
        (tmp_path / "candidates.json").write_text(json.dumps({"flowContents": {"processors": candidates}}))

    assert migrate(tmp_path) == 2
    output = capsys.readouterr().out
    assert output.count("(registered)") == 1
    for processor in candidates:
        assert output.count(f"({processor['identifier']})") == 1
    assert output.count("SKIP ") == count
    assert "duplicate route '/health'" in output
    assert output.splitlines()[-1] == f"Would migrate 0 processors in 0 files, skipped {count}"
