import codecs
import json
import subprocess
import sys
from pathlib import Path
from uuid import UUID

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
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
